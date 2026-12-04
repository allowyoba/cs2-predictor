package postgres

import (
	"context"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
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
		UPDATE esport_match m SET poll_checked_deadline=c.deadline,
			poll_deadline_retry_after=CASE WHEN m.poll_checked_deadline IS DISTINCT FROM c.deadline
				THEN $1::timestamptz + interval '5 seconds' END
		FROM candidates c WHERE m.id=c.id
		RETURNING m.id, c.event_id, c.external_id, c.game, c.deadline`, now, horizon, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var checks []competition.MatchDeadlineCheck
	for rows.Next() {
		var check competition.MatchDeadlineCheck
		if err := rows.Scan(&check.MatchID.Value, &check.EventID.Value, &check.ExternalID, &check.Game, &check.Deadline); err != nil {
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
