package postgres

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// SettlementRepository implements scoring.SettlementRepository against
// match_settlement.
type SettlementRepository struct {
	pool *pgxpool.Pool
}

func NewSettlementRepository(pool *pgxpool.Pool) *SettlementRepository {
	return &SettlementRepository{pool: pool}
}

const pollMatchesResultTeams = `(p.first_team_id IS NULL OR p.second_team_id IS NULL OR EXISTS (
	SELECT 1 FROM match_team a JOIN match_team b ON b.match_id=a.match_id AND b.position=2
	WHERE a.match_id=p.match_id AND a.position=1 AND CASE
		WHEN (a.team_id=p.first_team_id AND b.team_id=p.second_team_id)
		  OR (a.team_id=p.second_team_id AND b.team_id=p.first_team_id) THEN true
		ELSE verified_result_team_order(a.team_id,b.team_id,p.first_team_id,p.second_team_id)<>0
	END
))`

func (r *SettlementRepository) AlignVerifiedTeamAliases(ctx context.Context, match competition.Match, first, second common.TeamID) (competition.Match, bool, error) {
	if match.FirstTeam == nil || match.SecondTeam == nil {
		return match, false, nil
	}
	var order int
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT COALESCE(verified_result_team_order($1,$2,$3,$4),0)`,
		match.FirstTeam.ID.Value, match.SecondTeam.ID.Value, first.Value, second.Value).Scan(&order)
	if err != nil {
		return match, false, err
	}
	switch order {
	case 1:
		return match, true, nil
	case -1:
		aligned, ok := match.InTeamOrder(match.SecondTeam.ID, match.FirstTeam.ID)
		return aligned, ok, nil
	default:
		return match, false, nil
	}
}

func (r *SettlementRepository) RebindVerifiedTeamAliases(ctx context.Context, poll prediction.Poll, match competition.Match) error {
	tag, err := executor(ctx, r.pool).Exec(ctx, `
		UPDATE match_poll SET first_team_id=$4, second_team_id=$5, updated_at=now()
		WHERE id=$1 AND first_team_id=$2 AND second_team_id=$3
		  AND verified_result_team_order($4,$5,$2,$3)=1`,
		poll.ID.Value, poll.FirstTeamID.Value, poll.SecondTeamID.Value, match.FirstTeam.ID.Value, match.SecondTeam.ID.Value)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("poll teams changed during verified alias settlement")
	}
	return nil
}

func (r *SettlementRepository) ClosedPollSettlementCurrent(ctx context.Context, poll prediction.Poll, result scoring.SettlementResult) (bool, error) {
	var current bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1 FROM match_poll p JOIN match_settlement s ON s.poll_id=p.id
			WHERE p.id=$1 AND p.match_id=$2 AND p.status='CLOSED'
			  AND p.first_team_id=$3 AND p.second_team_id=$4
			  AND p.closes_at=$5 AND p.bot_managed_deadline=$6
			  AND s.result_hash=$7 AND s.exact_points=$8 AND NOT s.needs_vote_recount
			  AND NOT EXISTS (SELECT 1 FROM early_telegram_vote v WHERE v.telegram_poll_id=p.telegram_poll_id)
		)`, poll.ID.Value, poll.MatchID.Value, poll.FirstTeamID.Value, poll.SecondTeamID.Value,
		poll.ClosesAt, poll.BotManagedDeadline, result.Hash, result.ExactPoints).Scan(&current)
	return current, err
}

func (r *SettlementRepository) Result(ctx context.Context, pollID common.PollID) (scoring.SettlementResult, bool, error) {
	var result scoring.SettlementResult
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT result_hash, exact_points, needs_vote_recount FROM match_settlement WHERE poll_id = $1`, pollID.Value).
		Scan(&result.Hash, &result.ExactPoints, &result.NeedsVoteRecount)
	if errors.Is(err, pgx.ErrNoRows) {
		return scoring.SettlementResult{}, false, nil
	}
	return result, err == nil, err
}

func (r *SettlementRepository) MarkSettled(ctx context.Context, pollID common.PollID, result scoring.SettlementResult, at time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO match_settlement(poll_id, result_hash, exact_points, settled_at) VALUES ($1, $2, $3, $4)
		 ON CONFLICT (poll_id) DO UPDATE SET result_hash = excluded.result_hash, exact_points = excluded.exact_points,
		    needs_vote_recount = false, settled_at = excluded.settled_at, revision = match_settlement.revision +
		    (match_settlement.needs_vote_recount OR
		     (match_settlement.result_hash, match_settlement.exact_points) <>
		     (excluded.result_hash, excluded.exact_points))::integer`,
		pollID.Value, result.Hash, result.ExactPoints, at)
	return err
}

func (r *SettlementRepository) LockPollSettlement(ctx context.Context, poll common.PollID) error {
	_, err := executor(ctx, r.pool).Exec(ctx, "SELECT id FROM match_poll WHERE id=$1 FOR UPDATE", poll.Value)
	return err
}

func (r *ScoringRepository) PollAwardPoints(ctx context.Context, poll common.PollID) (map[common.UserID]int, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, "SELECT user_id,points FROM score_award WHERE poll_id=$1", poll.Value)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	points := make(map[common.UserID]int)
	for rows.Next() {
		var user common.UserID
		var value int
		if err := rows.Scan(&user.Value, &value); err != nil {
			return nil, err
		}
		points[user] = value
	}
	return points, rows.Err()
}
func (r *ScoringRepository) ReplaceAwards(ctx context.Context, pollID common.PollID, awards []scoring.Award) error {
	ex := executor(ctx, r.pool)
	if len(awards) == 0 {
		_, err := ex.Exec(ctx, `DELETE FROM score_award WHERE poll_id=$1`, pollID.Value)
		return err
	}
	users, points := make([]int64, len(awards)), make([]int, len(awards))
	kinds, times := make([]string, len(awards)), make([]time.Time, len(awards))
	for i, a := range awards {
		if a.PollID != pollID {
			return errors.New("award belongs to another poll")
		}
		users[i], points[i], kinds[i], times[i] = a.UserID.Value, a.Points, string(a.Kind), a.AwardedAt
	}
	// A correction can add, change and revoke awards in the same statement.
	_, err := ex.Exec(ctx, `
	 WITH incoming AS (
	  SELECT * FROM unnest($2::bigint[], $3::integer[], $4::text[], $5::timestamptz[])
	    AS awards(user_id,points,kind,awarded_at)
	 ), revoked AS (
	  DELETE FROM score_award a WHERE a.poll_id=$1
	   AND NOT EXISTS (SELECT 1 FROM incoming i WHERE i.user_id=a.user_id)
	 )
	 INSERT INTO score_award AS a(poll_id,user_id,points,kind,awarded_at)
	 SELECT $1,user_id,points,kind,awarded_at FROM incoming
	 ON CONFLICT (poll_id,user_id) DO UPDATE
	 SET points=excluded.points,kind=excluded.kind,awarded_at=excluded.awarded_at
	 WHERE (a.points,a.kind,a.awarded_at) IS DISTINCT FROM
	       (excluded.points,excluded.kind,excluded.awarded_at)`, pollID.Value, users, points, kinds, times)
	return err
}

// chatTimezone resolves a chat's IANA zone, falling back to
// chat.DefaultTimezone ("Europe/Moscow") if the chat is missing or its
// stored zone string doesn't parse. A missing row is expected (the chat may
// not have been seen by this repository yet) and silently takes the
// fallback; any other error — a lost connection, a broken query — is
// propagated instead of being indistinguishable from "chat not found",
// since callers have a logger and this package deliberately doesn't.
