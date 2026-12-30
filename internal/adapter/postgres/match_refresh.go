package postgres

import (
	"context"
	"time"

	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

// Extra batches yield well before the hard 800 regular and 100 deadline reservations.
const liveRefreshCutoff = 600

// A partial provider result is stored with both scores NULL.
const missingFinalScore = "m.status='FINISHED' AND m.first_score IS NULL"

const unsettledPollForMatch = `EXISTS(SELECT 1 FROM match_poll p WHERE p.match_id=m.id AND p.status IN ('OPEN','CLOSED')
 AND p.telegram_message_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM match_settlement ms WHERE ms.poll_id=p.id))`

func (r *CompetitionRepository) LiveRefreshEvents(ctx context.Context, ids []common.EventID, now time.Time) ([]common.EventID, bool, error) {
	if len(ids) == 0 {
		return nil, true, nil
	}
	values := make([]uuid.UUID, len(ids))
	for i, id := range ids {
		values[i] = id.Value
	}
	var capacity bool
	var selected []uuid.UUID
	err := executor(ctx, r.pool).QueryRow(ctx, `
 WITH budget AS (
 SELECT NOT EXISTS(SELECT 1 FROM pandascore_request
   WHERE requested_at>now()-interval '1 hour' AND NOT deadline_check
   GROUP BY token_hash HAVING count(*) >= $5)
   AND NOT EXISTS(SELECT 1 FROM pandascore_cooldown WHERE until_at>now() AND token_hash NOT LIKE 'resource:%') AS available
 )
 SELECT available, ARRAY(
   SELECT DISTINCT m.event_id FROM esport_match m
   WHERE available AND m.event_id=ANY($1)
   AND (m.status='RUNNING' AND COALESCE(m.actual_started_at,m.scheduled_at,m.updated_at)>=$2
     OR m.status IN ('NOT_STARTED','POSTPONED') AND m.scheduled_at BETWEEN $2 AND $3
       AND (m.scheduled_at>=$4 OR m.actual_started_at IS NOT NULL)
     OR `+missingFinalScore+` AND COALESCE(m.finished_at,m.updated_at) BETWEEN $6 AND $7)
   AND `+unsettledPollForMatch+`
 ) FROM budget`, values, now.Add(-12*time.Hour), now.Add(5*time.Minute), now.Add(-6*time.Hour),
		liveRefreshCutoff, now.Add(-15*time.Minute), now).Scan(&capacity, &selected)
	if err != nil {
		return nil, false, err
	}
	out := make([]common.EventID, len(selected))
	for i, id := range selected {
		out[i].Value = id
	}
	return out, capacity, nil
}
