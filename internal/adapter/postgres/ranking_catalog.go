package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"
)

func (r *EnrichmentRepository) ImportRankedTeam(ctx context.Context, source enrichment.Source, identity enrichment.TeamIdentity) (common.TeamID, error) {
	games := enrichment.RankedGames(source)
	if len(games) != 1 {
		return common.TeamID{}, fmt.Errorf("ranking source must cover exactly one game")
	}
	key := enrichment.NormalizeTeamName(identity.Name)
	id := common.TeamID{Value: common.NameUUID("ranking-team:" + string(games[0]) + ":" + key)}
	catalog := NewCompetitionRepository(r.pool)
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		game, err := catalog.gameID(ctx, games[0])
		if err != nil {
			return err
		}
		provider, err := catalog.providerID(ctx, "RANKING_CATALOG")
		if err != nil {
			return err
		}
		return catalog.saveTeam(ctx, game, provider, competition.Team{ID: id, Name: identity.Name, ExternalID: string(games[0]) + ":" + key})
	})
	return id, err
}

// Adopt a ranking-only catalogue entry when the match provider first reports it.
func (r *CompetitionRepository) canonicalTeam(ctx context.Context, gameID, providerID int16, t competition.Team) (competition.Team, error) {
	ex := executor(ctx, r.pool)
	rows, err := ex.Query(ctx, `SELECT id,game_id FROM team WHERE (provider_id=$1 AND external_id=$2 AND game_id=$3)
 OR (id=$4 AND game_id<>$3) ORDER BY (game_id=$3) LIMIT 1`, providerID, t.ExternalID, gameID, t.ID.Value)
	if err != nil {
		return t, err
	}
	if rows.Next() {
		var ownerGame int16
		err = rows.Scan(&t.ID.Value, &ownerGame)
		rows.Close()
		if err == nil && ownerGame != gameID {
			return t, errors.New("team belongs to another game")
		}
		return t, err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}
	rows, err = ex.Query(ctx, `SELECT t.id FROM team t JOIN data_provider p ON p.id=t.provider_id
 WHERE t.game_id=$1 AND lower(btrim(t.name))=$2 AND p.code='RANKING_CATALOG' FOR UPDATE OF t`, gameID, strings.ToLower(strings.TrimSpace(t.Name)))
	if err != nil {
		return t, err
	}
	var ids []common.TeamID
	for rows.Next() {
		var id common.TeamID
		if err := rows.Scan(&id.Value); err != nil {
			rows.Close()
			return t, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}
	if len(ids) == 1 {
		t.ID = ids[0]
		_, err = ex.Exec(ctx, `UPDATE team SET provider_id=$2,external_id=$3 WHERE id=$1`, t.ID.Value, providerID, t.ExternalID)
	}
	return t, err
}

func (r *RosterRepository) ImportRankingRoster(ctx context.Context, source enrichment.Source, ranking enrichment.TeamRanking) error {
	if source != enrichment.SourceHLTV && source != enrichment.SourceValveVRS {
		return nil
	}
	if len(ranking.Roster) == 0 {
		return nil
	}
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		var provider string
		if err := ex.QueryRow(ctx, `SELECT p.code FROM team t JOIN data_provider p ON p.id=t.provider_id WHERE t.id=$1 FOR UPDATE OF t`, ranking.TeamID.Value).Scan(&provider); err != nil {
			return err
		}
		// Match-provider rosters must stay independent of the ranking being verified.
		if provider != "RANKING_CATALOG" {
			return nil
		}
		var fresh bool
		if err := ex.QueryRow(ctx, `INSERT INTO ranking_roster_state(team_id,published_at) VALUES($1,$2)
 ON CONFLICT(team_id) DO UPDATE SET published_at=excluded.published_at WHERE ranking_roster_state.published_at<excluded.published_at RETURNING true`, ranking.TeamID.Value, ranking.PublishedAt).Scan(&fresh); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return nil
			}
			return err
		}
		old, err := r.Roster(ctx, ranking.TeamID)
		if err != nil {
			return err
		}
		candidates := make([]enrichment.RosterCandidate, 0, len(old))
		for _, m := range old {
			candidates = append(candidates, enrichment.RosterCandidate{PlayerID: m.Player.ID, Nickname: m.Player.Nickname})
		}
		pairs, _ := enrichment.MatchRoster(candidates, ranking.Roster)
		byName := map[string]common.PlayerID{}
		for _, pair := range pairs {
			byName[pair.ExternalName] = pair.PlayerID
		}
		var members []competition.RosterMember
		for i, nick := range ranking.Roster {
			id, ok := byName[nick]
			if !ok {
				player, err := r.SavePlayer(ctx, competition.GameCS2, "HLTV_ROSTER", ranking.TeamID.Value.String()+":"+enrichment.NormalizeNickname(nick), competition.Player{Nickname: nick})
				if err != nil {
					return err
				}
				id = player.ID
			}
			members = append(members, competition.RosterMember{Player: competition.Player{ID: id, Game: competition.GameCS2, Nickname: nick}, Position: i + 1})
		}
		return r.replaceRoster(ctx, ranking.TeamID, members, string(source))
	})
}

func (r *EnrichmentRepository) ImportRankingRoster(ctx context.Context, source enrichment.Source, ranking enrichment.TeamRanking) error {
	return NewRosterRepository(r.pool).ImportRankingRoster(ctx, source, ranking)
}

func (r *EnrichmentRepository) CandidateRosters(ctx context.Context, ids []common.TeamID) (map[common.TeamID][]string, error) {
	keys := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		keys[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT r.team_id,p.nickname FROM team_roster r
 JOIN player p ON p.id=r.player_id
 WHERE r.team_id=ANY($1) AND EXISTS(SELECT 1 FROM player_identity i WHERE i.player_id=p.id AND i.source='PANDASCORE')`, keys)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[common.TeamID][]string{}
	for rows.Next() {
		var id common.TeamID
		var nickname string
		if err := rows.Scan(&id.Value, &nickname); err != nil {
			return nil, err
		}
		out[id] = append(out[id], nickname)
	}
	return out, rows.Err()
}

func (r *EnrichmentRepository) FindVerifiedTeam(ctx context.Context, source enrichment.Source, externalID string, identity enrichment.TeamIdentity, publishedAt time.Time) (*common.TeamID, error) {
	var id common.TeamID
	var confidence string
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT team_id,confidence FROM team_external_identity WHERE provider=$1 AND external_id=$2`, string(source), externalID).Scan(&id.Value, &confidence)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if confidence != string(enrichment.ConfidenceRoster) {
		return &id, nil
	}
	valid := true
	err = RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		if err := ex.QueryRow(ctx, `SELECT team_id,confidence FROM team_external_identity WHERE provider=$1 AND external_id=$2 FOR UPDATE`, string(source), externalID).Scan(&id.Value, &confidence); err != nil {
			return err
		}
		if confidence != string(enrichment.ConfidenceRoster) {
			return nil
		}
		var newer bool
		if err := ex.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM team_ranking WHERE team_id=$1 AND source=$2 AND published_at>$3)`, id.Value, string(source), publishedAt).Scan(&newer); err != nil {
			return err
		}
		if newer {
			return nil
		}
		rosters, err := r.CandidateRosters(ctx, []common.TeamID{id})
		if err != nil {
			return err
		}
		// Missing rosters provide no evidence that an established mapping changed.
		if len(rosters[id]) < 3 || len(identity.Roster) < 3 {
			return nil
		}
		_, _, valid = enrichment.MatchTeam([]enrichment.TeamCandidate{{TeamID: id, Roster: rosters[id]}}, identity)
		if valid {
			return nil
		}
		return r.revokeRosterIdentity(ctx, id, source, externalID, identity.Name)
	})
	if err != nil || !valid {
		return nil, err
	}
	return &id, nil
}

func (r *EnrichmentRepository) revokeRosterIdentity(ctx context.Context, id common.TeamID, source enrichment.Source, externalID, externalName string) error {
	ex := executor(ctx, r.pool)
	if _, err := ex.Exec(ctx, `DELETE FROM team_external_identity WHERE provider=$1 AND external_id=$2`, string(source), externalID); err != nil {
		return err
	}
	if _, err := ex.Exec(ctx, `DELETE FROM team_alias a WHERE team_id=$1 AND normalized_alias=$2
 AND NOT EXISTS(SELECT 1 FROM team_external_identity i WHERE i.team_id=a.team_id AND lower(trim(i.external_name))=a.normalized_alias)`, id.Value, enrichment.NormalizeTeamName(externalName)); err != nil {
		return err
	}
	_, err := ex.Exec(ctx, `DELETE FROM team_ranking WHERE team_id=$1 AND source=$2
 AND NOT EXISTS(SELECT 1 FROM team_external_identity WHERE team_id=$1 AND provider=$2)`, id.Value, string(source))
	return err
}
