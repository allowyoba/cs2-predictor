package postgres

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

const pendingPollDeadlines = `
	WITH deadlines AS (
		SELECT match_id, min(closes_at) AS deadline
		FROM match_poll
		WHERE status='OPEN' AND bot_managed_deadline AND telegram_message_id IS NOT NULL
			AND closes_at>$1 AND closes_at<=$2
		GROUP BY match_id
	)
	SELECT m.id, m.event_id, m.external_id, g.code AS game, d.deadline
	FROM deadlines d
	JOIN esport_match m ON m.id=d.match_id
	JOIN data_provider p ON p.id=m.provider_id
	JOIN tournament_event e ON e.id=m.event_id
	JOIN game g ON g.id=e.game_id
	WHERE p.code='PANDASCORE' AND m.status IN ('NOT_STARTED','POSTPONED')
		AND NOT EXISTS (SELECT 1 FROM deadline_response r WHERE r.match_id=m.id
 AND r.revision=m.deadline_revision AND r.match_version=m.version AND r.deadline=d.deadline)
 AND (m.poll_checked_deadline IS DISTINCT FROM d.deadline OR m.poll_deadline_retry_after<=$1)
		AND (m.poll_schedule_observed_at IS NULL OR m.poll_schedule_observed_at<=$1-interval '5 seconds')`

func (r *CompetitionRepository) PollDeadlineCheckPending(ctx context.Context, now, horizon time.Time) (bool, error) {
	var pending bool
	err := executor(ctx, r.pool).QueryRow(ctx, "SELECT EXISTS("+pendingPollDeadlines+")", now, horizon).Scan(&pending)
	return pending, err
}

func (r *CompetitionRepository) NotePollScheduleObserved(ctx context.Context, id common.MatchID, observedAfter time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, "UPDATE esport_match SET poll_schedule_observed_at=$2 WHERE id=$1", id.Value, observedAfter)
	return err
}

func (r *CompetitionRepository) ClaimPollDeadlineChecks(ctx context.Context, now, horizon time.Time, limit int) ([]competition.MatchDeadlineCheck, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
		WITH candidates AS (`+pendingPollDeadlines+`
			ORDER BY d.deadline, m.id LIMIT $3
			FOR UPDATE OF m SKIP LOCKED
		)
		UPDATE esport_match m SET deadline_revision=m.deadline_revision+1, poll_checked_deadline=c.deadline,
			poll_deadline_retry_after=CASE WHEN m.poll_checked_deadline IS DISTINCT FROM c.deadline
				THEN $1::timestamptz + interval '5 seconds' END
		FROM candidates c WHERE m.id=c.id
		RETURNING m.id, c.event_id, c.external_id, c.game, c.deadline,m.version,m.deadline_revision`, now, horizon, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var checks []competition.MatchDeadlineCheck
	for rows.Next() {
		var check competition.MatchDeadlineCheck
		if err := rows.Scan(&check.MatchID.Value, &check.EventID.Value, &check.ExternalID, &check.Game, &check.Deadline, &check.Version, &check.Revision); err != nil {
			return nil, err
		}
		checks = append(checks, check)
	}
	return checks, rows.Err()
}

func (r *CompetitionRepository) CompletePollDeadlineCheck(ctx context.Context, id common.MatchID, deadline time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
		UPDATE esport_match SET poll_deadline_retry_after=NULL
		WHERE id=$1 AND poll_checked_deadline=$2 AND poll_deadline_retry_after IS NOT NULL`, id.Value, deadline)
	return err
}

func (r *CompetitionRepository) PollDeadlineCurrent(ctx context.Context, check competition.MatchDeadlineCheck, observed time.Time) (bool, error) {
	var current bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM esport_match m JOIN match_poll p ON p.match_id=m.id
 WHERE m.id=$1 AND m.event_id=$2 AND m.version=$3 AND m.poll_checked_deadline=$4 AND m.deadline_revision=$6
 AND ($7::int=0 OR EXISTS (SELECT 1 FROM deadline_response r WHERE r.match_id=m.id AND r.revision=$6 AND r.attempts=$7 AND r.deadline=$4 AND r.match_version=$3 AND r.available_at>clock_timestamp() AND r.deadline>clock_timestamp()))
 AND (m.poll_schedule_observed_at IS NULL OR m.poll_schedule_observed_at<=$5)
 AND m.status IN ('NOT_STARTED','POSTPONED') AND p.status='OPEN' AND p.bot_managed_deadline
 AND p.telegram_message_id IS NOT NULL AND p.closes_at=$4 FOR UPDATE OF m,p)`, check.MatchID.Value, check.EventID.Value, check.Version, check.Deadline, observed, check.Revision, check.Attempt).Scan(&current)
	return current, err
}

func (r *CompetitionRepository) PollDeadlineNear(ctx context.Context, now, horizon time.Time) (bool, error) {
	var near bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT EXISTS(
 SELECT 1 FROM match_poll WHERE status='OPEN' AND bot_managed_deadline AND telegram_message_id IS NOT NULL
 AND closes_at>$1 AND closes_at<=$2)`, now, horizon).Scan(&near)
	return near, err
}

func (r *CompetitionRepository) QueueDeadlineResponse(ctx context.Context, response competition.DeadlineResponse) error {
	c := response.Check
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO deadline_response(match_id,revision,match_version,deadline,observed_at,payload)
 SELECT id,deadline_revision,version,poll_checked_deadline,$5,$6 FROM esport_match
 WHERE id=$1 AND deadline_revision=$2 AND version=$3 AND poll_checked_deadline=$4 AND poll_checked_deadline>now()
 ON CONFLICT(match_id) DO UPDATE SET revision=excluded.revision, match_version=excluded.match_version,
 deadline=excluded.deadline,observed_at=excluded.observed_at,payload=excluded.payload,attempts=0,available_at=now()
 WHERE deadline_response.revision<excluded.revision`, c.MatchID.Value, c.Revision, c.Version, c.Deadline, response.ObservedAt, response.Payload)
	return err
}

// Expired responses never reopen a closed poll. A crash leaves a short lease.
func (r *CompetitionRepository) ClaimDeadlineResponses(ctx context.Context, limit int) ([]competition.DeadlineResponse, error) {
	rows, err := r.pool.Query(ctx, `WITH expired AS (
 DELETE FROM deadline_response WHERE deadline<=now()
 ), ready AS (
 SELECT match_id FROM deadline_response WHERE deadline>now() AND available_at<=now() AND attempts<3
 ORDER BY deadline,match_id LIMIT $1 FOR UPDATE SKIP LOCKED
 ), claimed AS (
 UPDATE deadline_response r SET attempts=attempts+1,available_at=now()+interval '2 seconds'
 FROM ready WHERE r.match_id=ready.match_id RETURNING r.*
 )
 SELECT r.match_id,m.event_id,r.revision,r.match_version,r.deadline,r.observed_at,r.payload,r.attempts
 FROM claimed r JOIN esport_match m ON m.id=r.match_id ORDER BY r.deadline,r.match_id`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []competition.DeadlineResponse
	for rows.Next() {
		var item competition.DeadlineResponse
		c := &item.Check
		if err := rows.Scan(&c.MatchID.Value, &c.EventID.Value, &c.Revision, &c.Version, &c.Deadline, &item.ObservedAt, &item.Payload, &c.Attempt); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (r *CompetitionRepository) AckDeadlineResponse(ctx context.Context, check competition.MatchDeadlineCheck) error {
	tag, err := executor(ctx, r.pool).Exec(ctx, `DELETE FROM deadline_response
 WHERE match_id=$1 AND revision=$2 AND attempts=$3 AND attempts>0 AND match_version=$4 AND deadline=$5
 AND available_at>clock_timestamp() AND deadline>clock_timestamp()`, check.MatchID.Value, check.Revision, check.Attempt, check.Version, check.Deadline)
	if err == nil && tag.RowsAffected() != 1 {
		return errors.New("deadline response lease lost")
	}
	return err
}
