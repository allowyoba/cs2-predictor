package postgres

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/platform/common"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strings"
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
	rows, err := ex.Query(ctx, `SELECT id FROM team WHERE provider_id=$1 AND external_id=$2`, providerID, t.ExternalID)
	if err != nil {
		return t, err
	}
	if rows.Next() {
		err = rows.Scan(&t.ID.Value)
		rows.Close()
		return t, err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return t, err
	}
	rows, err = ex.Query(ctx, `SELECT t.id FROM team t JOIN data_provider p ON p.id=t.provider_id
 WHERE t.game_id=$1 AND lower(t.name)=$2 AND p.code='RANKING_CATALOG' FOR UPDATE OF t`, gameID, strings.ToLower(t.Name))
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
		if _, err := ex.Exec(ctx, `SELECT id FROM team WHERE id=$1 FOR UPDATE`, ranking.TeamID.Value); err != nil {
			return err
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
		return r.ReplaceRoster(ctx, ranking.TeamID, members)
	})
}

func (r *EnrichmentRepository) ImportRankingRoster(ctx context.Context, source enrichment.Source, ranking enrichment.TeamRanking) error {
	return NewRosterRepository(r.pool).ImportRankingRoster(ctx, source, ranking)
}
