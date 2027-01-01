package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

// RosterRepository implements competition.RosterRepository against player,
// player_identity and team_roster.
type RosterRepository struct {
	pool *pgxpool.Pool
}

func NewRosterRepository(pool *pgxpool.Pool) *RosterRepository {
	return &RosterRepository{pool: pool}
}

var _ competition.RosterRepository = (*RosterRepository)(nil)

const playerSelect = `SELECT p.id, g.code, p.nickname, p.full_name, p.nationality, p.image_url
                        FROM player p JOIN game g ON g.id = p.game_id`

// SavePlayer resolves the source's own key to a canonical player, inserting
// one the first time and updating the details after.
//
// Keyed on (game, source, external_id) rather than on the nickname: a player who
// changes nickname is the same person, and every subscription pointed at them
// has to survive that. The reverse — two people sharing a nickname — is why
// the nickname was never allowed to be the key in the first place.
func (r *RosterRepository) SavePlayer(ctx context.Context, game competition.GameCode, source, externalID string,
	player competition.Player) (competition.Player, error) {
	ex := executor(ctx, r.pool)
	var id common.PlayerID
	key := playerSearchKey(player)
	// Return the identity even when the update skips an unchanged profile.
	err := ex.QueryRow(ctx,
		`WITH existing AS (
		  SELECT player_id FROM player_identity WHERE source=$1 AND external_id=$2 AND game_id=(SELECT id FROM game WHERE code=$8)
		), changed AS (
		  UPDATE player p SET nickname=$3, full_name=$4, nationality=$5, image_url=$6,
		    search_key=$7, updated_at=now()
		  FROM existing e WHERE p.id=e.player_id
		    AND (p.nickname,p.full_name,p.nationality,p.image_url,p.search_key)
		    IS DISTINCT FROM ($3::text,$4::text,$5::text,$6::text,$7::text)
		)
		SELECT player_id FROM existing`,
		source, externalID, player.Nickname, player.FullName, player.Nationality, player.ImageURL, key, string(game)).Scan(&id.Value)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		id = common.NewPlayerID()
		// A competing claim must roll back the new profile as well as its identity.
		_, err = ex.Exec(ctx, `WITH created AS (
 INSERT INTO player(id,game_id,nickname,full_name,nationality,image_url,search_key)
 VALUES ($1,(SELECT id FROM game WHERE code=$2),$3,$4,$5,$6,$7) RETURNING id,nickname,game_id
 )
 INSERT INTO player_identity(player_id,source,external_id,external_name,confidence,game_id)
 SELECT id,$8,$9,nickname,'exact_id',game_id FROM created`,
			id.Value, string(game), player.Nickname, player.FullName, player.Nationality, player.ImageURL, key, source, externalID)
		if err != nil {
			return competition.Player{}, err
		}
	case err != nil:
		return competition.Player{}, err
	}
	player.ID, player.Game = id, game
	return player, nil
}

// SavePlayerIdentity records a second feed's name for a player already on
// record — HLTV's nickname next to PandaScore's id. Separate from SavePlayer
// because this feed contributes no player of its own: it only ever recognises
// one the match provider already reported.
// A feed's key must name one person for "follow this nickname" to mean
// anything, so a key already held by somebody else is refused (claimed=false)
// rather than reassigned. That happens with genuine namesakes on two
// different teams, and handing the nickname to whichever roster synced last
// would silently move every subscription behind it to a stranger.
func (r *RosterRepository) SavePlayerIdentity(ctx context.Context, id common.PlayerID, source, externalID,
	externalName, confidence string) (claimed bool, err error) {
	ex := executor(ctx, r.pool)
	var owner common.PlayerID
	err = ex.QueryRow(ctx, `SELECT player_id FROM player_identity
 WHERE source=$1 AND external_id=$2 AND game_id=(SELECT game_id FROM player WHERE id=$3)`,
		source, externalID, id.Value).Scan(&owner.Value)
	switch {
	case err != nil && !errors.Is(err, pgx.ErrNoRows):
		return false, err
	case err == nil && owner != id:
		return false, nil
	}
	if _, err := ex.Exec(ctx,
		`INSERT INTO player_identity(player_id, source, external_id, external_name, confidence, matched_at, game_id)
		 VALUES ($1, $2, $3, $4, $5, now(),(SELECT game_id FROM player WHERE id=$1))
		 ON CONFLICT (player_id, source) DO UPDATE SET
		   external_id = excluded.external_id, external_name = excluded.external_name,
		   confidence = excluded.confidence, matched_at = now()`,
		id.Value, source, externalID, externalName, confidence); err != nil {
		return false, err
	}
	return true, nil
}

// ReplaceRoster makes members the team's whole roster. Replace-the-set, for
// the reason SaveRanking replaces team_ranking_player: somebody who left is
// not on it any more, and a row nothing overwrote isn't the same as a row
// that is true.
func (r *RosterRepository) ReplaceRoster(ctx context.Context, teamID common.TeamID, members []competition.RosterMember) error {
	return r.replaceRoster(ctx, teamID, members, "PANDASCORE")
}

func (r *RosterRepository) replaceRoster(ctx context.Context, teamID common.TeamID, members []competition.RosterMember, source string) error {
	_, err := r.applyRoster(ctx, teamID, members, source, false)
	return err
}

// ObserveProviderRoster waits for a second observation before removing players from a shortened feed.
func (r *RosterRepository) ObserveProviderRoster(ctx context.Context, teamID common.TeamID, members []competition.RosterMember) (bool, error) {
	if len(members) == 0 {
		return false, nil
	}
	return r.applyRoster(ctx, teamID, members, "PANDASCORE", true)
}

func (r *RosterRepository) applyRoster(ctx context.Context, teamID common.TeamID, members []competition.RosterMember, source string, confirmReduction bool) (bool, error) {
	applied := false
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)

		last := map[common.PlayerID]int{}
		for i, member := range members {
			last[member.Player.ID] = i
		}
		ids := make([]uuid.UUID, 0, len(last))
		positions := make([]int32, 0, len(last))
		roles := make([]string, 0, len(last))
		for i, member := range members {
			if last[member.Player.ID] != i {
				continue
			}
			ids = append(ids, member.Player.ID.Value)
			positions = append(positions, int32(i+1))
			roles = append(roles, member.Role)
		}
		var valid bool
		if err := ex.QueryRow(ctx, `SELECT NOT EXISTS(SELECT 1 FROM player p WHERE p.id=ANY($2::uuid[]) AND p.game_id<>t.game_id)
 FROM team t WHERE t.id=$1 FOR UPDATE OF t`, teamID.Value, ids).Scan(&valid); err != nil {
			return err
		}
		if !valid {
			return errors.New("roster contains a player from another game")
		}
		if confirmReduction {
			if len(ids) != len(members) {
				return errors.New("duplicate canonical roster member")
			}
			ready, err := r.confirmReduction(ctx, teamID, ids)
			if err != nil || !ready {
				return err
			}
		}
		if _, err := ex.Exec(ctx, `DELETE FROM team_roster WHERE team_id=$1 AND NOT(player_id=ANY($2::uuid[]))`, teamID.Value, ids); err != nil {
			return err
		}
		if _, err := ex.Exec(ctx, `INSERT INTO team_roster(team_id,player_id,position,role,seen_at)
 SELECT $1,id,position,role,now() FROM unnest($2::uuid[],$3::integer[],$4::text[]) AS p(id,position,role)
 ON CONFLICT(team_id,player_id) DO UPDATE SET position=excluded.position,role=excluded.role,seen_at=excluded.seen_at`, teamID.Value, ids, positions, roles); err != nil {
			return err
		}
		// Compare sets under the team lock. A reordered feed is not a substitution.
		_, err := ex.Exec(ctx, `WITH cleared AS (DELETE FROM pending_roster_member WHERE team_id=$1), previous AS (
 SELECT id FROM roster_revision WHERE team_id=$1 ORDER BY observed_at DESC,id DESC LIMIT 1
 ), revision AS (
 INSERT INTO roster_revision(team_id,source)
 SELECT $1,$3 WHERE NOT EXISTS (SELECT FROM previous) OR
 ARRAY(SELECT player_id FROM roster_revision_member WHERE revision_id=(SELECT id FROM previous) ORDER BY player_id)
 <> ARRAY(SELECT id FROM unnest($2::uuid[]) AS u(id) ORDER BY id)
 RETURNING id
 )
 INSERT INTO roster_revision_member(revision_id,player_id)
 SELECT r.id,u.id FROM revision r CROSS JOIN unnest($2::uuid[]) AS u(id)`, teamID.Value, ids, source)
		applied = err == nil
		return err
	})
	return applied && err == nil, err
}

// Called after acquiring the team lock, so the read sees the preceding writer's commit.
func (r *RosterRepository) confirmReduction(ctx context.Context, team common.TeamID, ids []uuid.UUID) (bool, error) {
	ex := executor(ctx, r.pool)
	var shorter, same, mature bool
	err := ex.QueryRow(ctx, `WITH pending AS (
 SELECT player_id,observed_at FROM pending_roster_member WHERE team_id=$1
 AND observed_at BETWEEN statement_timestamp()-interval '24 hours' AND statement_timestamp()
 )
 SELECT (SELECT count(*) FROM team_roster WHERE team_id=$1)>cardinality($2::uuid[]),
 ARRAY(SELECT player_id FROM pending ORDER BY player_id)=ARRAY(SELECT id FROM unnest($2::uuid[]) AS u(id) ORDER BY id),
 COALESCE((SELECT max(observed_at) FROM pending)<=statement_timestamp()-interval '1 minute',false)`, team.Value, ids).Scan(&shorter, &same, &mature)
	if err != nil {
		return false, err
	}
	if !shorter || same {
		return !shorter || mature, nil
	}
	if _, err = ex.Exec(ctx, `DELETE FROM pending_roster_member WHERE team_id=$1`, team.Value); err != nil {
		return false, err
	}
	_, err = ex.Exec(ctx, `INSERT INTO pending_roster_member(team_id,player_id) SELECT $1,id FROM unnest($2::uuid[]) AS u(id)`, team.Value, ids)
	return false, err
}

func (r *RosterRepository) Roster(ctx context.Context, teamID common.TeamID) ([]competition.RosterMember, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT p.id, g.code, p.nickname, p.full_name, p.nationality, p.image_url, tr.position, tr.role
		   FROM team_roster tr
		   JOIN player p ON p.id = tr.player_id
		   JOIN game g ON g.id = p.game_id
		  WHERE tr.team_id = $1
		  ORDER BY tr.position, p.nickname`, teamID.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []competition.RosterMember
	for rows.Next() {
		var m competition.RosterMember
		var code string
		if err := rows.Scan(&m.Player.ID.Value, &code, &m.Player.Nickname, &m.Player.FullName,
			&m.Player.Nationality, &m.Player.ImageURL, &m.Position, &m.Role); err != nil {
			return nil, err
		}
		m.Player.Game = competition.GameCode(code)
		out = append(out, m)
	}
	return out, rows.Err()
}

func (r *RosterRepository) FindPlayer(ctx context.Context, id common.PlayerID) (*competition.Player, error) {
	row := executor(ctx, r.pool).QueryRow(ctx, playerSelect+` WHERE p.id = $1`, id.Value)
	player, err := scanPlayer(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &player, nil
}

// SearchPlayers matches a case-insensitive substring of the nickname, the
// same shape SearchTeams uses over team names, and the same "no games
// enabled, no results" rule.
func (r *RosterRepository) SearchPlayers(ctx context.Context, query string, limit int,
	games []competition.GameCode) ([]competition.Player, error) {
	if len(games) == 0 {
		return nil, nil
	}
	if limit < 1 {
		limit = 1
	} else if limit > 1000 {
		limit = 1000
	}
	codes := make([]string, len(games))
	for i, g := range games {
		codes[i] = string(g)
	}
	// Same fold as the team search: a nickname written "r0pz" has to be
	// found by "ропз", and the real name is searchable too, because half the
	// time people know the person and not the handle.
	folded := competition.FoldForSearch(query)
	rows, err := executor(ctx, r.pool).Query(ctx, playerSelect+`
		 WHERE (p.search_key LIKE ('%' || $1 || '%') ESCAPE '\'
		        OR p.nickname ILIKE ('%' || $4 || '%') ESCAPE '\')
		   AND g.code = ANY($3)
		 ORDER BY length(p.nickname), p.nickname LIMIT $2`,
		escapeLikePattern(folded), searchFetchLimit(limit), codes, escapeLikePattern(query))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []competition.Player
	for rows.Next() {
		player, err := scanPlayer(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, player)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	rankSearchResults(out, folded, func(p competition.Player) string { return p.Nickname })
	return trimTo(out, limit), nil
}

// playerSearchKey covers both the handle and the real name: "ЗиуОо" should
// find ZywOo, and so should "Mathieu Herbaut".
func playerSearchKey(player competition.Player) string {
	key := competition.SearchKeyBlob(player.Nickname)
	if player.FullName == "" {
		return key
	}
	return key + competition.SearchKeyBlob(player.FullName)
}

func (r *RosterRepository) TeamsOfPlayer(ctx context.Context, id common.PlayerID) ([]common.TeamID, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT team_id FROM team_roster WHERE player_id = $1`, id.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.TeamID
	for rows.Next() {
		var teamID common.TeamID
		if err := rows.Scan(&teamID.Value); err != nil {
			return nil, err
		}
		out = append(out, teamID)
	}
	return out, rows.Err()
}

// PlayerIdentities lists the feeds already resolved for a player, so a match
// pass can tell a player HLTV has been paired with from one it hasn't.
func (r *RosterRepository) PlayerIdentities(ctx context.Context, source string, ids []common.PlayerID) (map[common.PlayerID]string, error) {
	if len(ids) == 0 {
		return map[common.PlayerID]string{}, nil
	}
	raw := make([][16]byte, len(ids))
	for i, id := range ids {
		raw[i] = id.Value
	}
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT player_id, external_id FROM player_identity WHERE source = $1 AND player_id = ANY($2::uuid[])`,
		source, raw)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[common.PlayerID]string{}
	for rows.Next() {
		var id common.PlayerID
		var externalID string
		if err := rows.Scan(&id.Value, &externalID); err != nil {
			return nil, err
		}
		out[id] = externalID
	}
	return out, rows.Err()
}

func scanPlayer(row interface{ Scan(dest ...any) error }) (competition.Player, error) {
	var player competition.Player
	var code string
	if err := row.Scan(&player.ID.Value, &code, &player.Nickname, &player.FullName,
		&player.Nationality, &player.ImageURL); err != nil {
		return competition.Player{}, err
	}
	player.Game = competition.GameCode(code)
	return player, nil
}

// BackfillSearchKeys fills the folded key for rows that still have none —
// teams first, then players, so one call makes progress on whichever still
// needs it. See app.SearchKeyBackfill for why this isn't a SQL expression.
func (r *RosterRepository) BackfillSearchKeys(ctx context.Context, limit int) (int, error) {
	if limit <= 0 {
		return 0, nil
	}
	filled, err := r.backfillTeams(ctx, limit)
	if err != nil || filled >= limit {
		return filled, err
	}
	players, err := r.backfillPlayers(ctx, limit-filled)
	return filled + players, err
}

func (r *RosterRepository) backfillTeams(ctx context.Context, limit int) (int, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT id, name FROM team WHERE search_key = '' LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	type row struct {
		id   [16]byte
		name string
	}
	var pending []row
	for rows.Next() {
		var t row
		if err := rows.Scan(&t.id, &t.name); err != nil {
			rows.Close()
			return 0, err
		}
		pending = append(pending, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, t := range pending {
		// COALESCE to a single space for a nameless row: leaving it empty
		// would make this pass pick it up again on every run, forever.
		key := competition.SearchKeyBlob(t.name)
		if key == "" {
			key = " "
		}
		if _, err := executor(ctx, r.pool).Exec(ctx,
			`UPDATE team SET search_key = $2 WHERE id = $1`, t.id, key); err != nil {
			return 0, err
		}
	}
	return len(pending), nil
}

func (r *RosterRepository) backfillPlayers(ctx context.Context, limit int) (int, error) {
	rows, err := executor(ctx, r.pool).Query(ctx,
		`SELECT id, nickname, full_name FROM player WHERE search_key = '' LIMIT $1`, limit)
	if err != nil {
		return 0, err
	}
	type row struct {
		id       [16]byte
		nickname string
		fullName string
	}
	var pending []row
	for rows.Next() {
		var p row
		if err := rows.Scan(&p.id, &p.nickname, &p.fullName); err != nil {
			rows.Close()
			return 0, err
		}
		pending = append(pending, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	for _, p := range pending {
		key := playerSearchKey(competition.Player{Nickname: p.nickname, FullName: p.fullName})
		if key == "" {
			key = " "
		}
		if _, err := executor(ctx, r.pool).Exec(ctx,
			`UPDATE player SET search_key = $2 WHERE id = $1`, p.id, key); err != nil {
			return 0, err
		}
	}
	return len(pending), nil
}

// DeclaredRosterBefore returns nil before the first observation. An observed
// empty roster is distinct from missing evidence of a lineup.
func (r *RosterRepository) DeclaredRosterBefore(ctx context.Context, teamID common.TeamID, cutoff time.Time) (*competition.RosterRevision, error) {
	var result competition.RosterRevision
	var ids []uuid.UUID
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT observed_at,source,
 ARRAY(SELECT player_id FROM roster_revision_member WHERE revision_id=r.id ORDER BY player_id)
 FROM roster_revision r WHERE team_id=$1 AND observed_at<$2 ORDER BY observed_at DESC,id DESC LIMIT 1`, teamID.Value, cutoff).Scan(&result.ObservedAt, &result.Source, &ids)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		result.Players = append(result.Players, common.PlayerID{Value: id})
	}
	return &result, nil
}
