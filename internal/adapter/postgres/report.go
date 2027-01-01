package postgres

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// ScheduledReportRepository is the persistent idempotency store for monthly
// and annual automatic Telegram digests. Claim is intentionally transaction-
// aware via executor(ctx, pool), so the marker and the outbox enqueue can be
// committed atomically by app.DigestScheduler.
type ScheduledReportRepository struct {
	pool *pgxpool.Pool
}

func NewScheduledReportRepository(pool *pgxpool.Pool) *ScheduledReportRepository {
	return &ScheduledReportRepository{pool: pool}
}

// Claimed is a cheap, read-only pre-check used to skip expensive report
// computation once a period is already claimed — see ScheduledReportStore's
// doc comment in internal/app/digest.go for why this doesn't need to be
// transactional the way Claim does.
func (r *ScheduledReportRepository) Claimed(ctx context.Context, chatID common.ChatID, reportType, periodKey string) (bool, error) {
	var exists bool
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT EXISTS(SELECT 1 FROM scheduled_report WHERE chat_id = $1 AND report_type = $2 AND period_key = $3)`,
		chatID.Value, reportType, periodKey).Scan(&exists)
	return exists, err
}

func (r *ScheduledReportRepository) Claim(ctx context.Context, chatID common.ChatID, reportType, periodKey string) (bool, error) {
	return claimOnce(ctx, executor(ctx, r.pool), `
        INSERT INTO scheduled_report(chat_id, report_type, period_key, created_at)
        VALUES ($1, $2, $3, now())
        ON CONFLICT (chat_id, report_type, period_key) DO NOTHING`,
		chatID.Value, reportType, periodKey)
}

type reportAudience struct {
	repo  *ScheduledReportRepository
	kinds []string
}

// Only for opt-in reports. The sender still checks the individual preference.
func (r *ScheduledReportRepository) Audience(kinds ...common.ChatNotificationKind) chat.ActiveChatLister {
	a := reportAudience{repo: r}
	for _, kind := range kinds {
		a.kinds = append(a.kinds, string(kind))
	}
	return a
}

func (r *ScheduledReportRepository) DigestChats(ctx context.Context) ([]chat.Settings, error) {
	return r.Audience(common.ChatNotifyDigests).ListActive(ctx)
}

func (a reportAudience) ListActive(ctx context.Context) ([]chat.Settings, error) {
	rows, err := executor(ctx, a.repo.pool).Query(ctx, `
 SELECT c.id,c.timezone,c.default_topic_id
 FROM telegram_chat c WHERE c.active AND EXISTS (
 SELECT FROM notification_preference n WHERE n.subject_id=c.id AND n.scope='chat'
 AND n.kind=ANY($1::text[]) AND n.enabled)
 ORDER BY c.id`, a.kinds)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []chat.Settings
	for rows.Next() {
		destination := chat.Settings{Active: true}
		if err := rows.Scan(&destination.ChatID.Value, &destination.Timezone, &destination.DefaultTopicID); err != nil {
			return nil, err
		}
		out = append(out, destination)
	}
	return out, rows.Err()
}

func (r *ScheduledReportRepository) ScheduleDigest(ctx context.Context, j common.DigestJob) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `
  INSERT INTO scheduled_report(chat_id,report_type,period_key,created_at,digest_from,digest_until,digest_topic,digest_revision)
  VALUES($1,$2,$3,now(),$4,$5,$6,1) ON CONFLICT DO NOTHING`, j.ChatID.Value, j.Kind, j.Key, j.From, j.Until, j.TopicID)
	return err
}

// Hold one extra day for in-flight matches. Later settlements wake the same report.
func (r *ScheduledReportRepository) PendingDigests(ctx context.Context, now time.Time) ([]common.DigestJob, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `
 SELECT r.chat_id,r.report_type,r.period_key,r.digest_topic,r.digest_revision,r.digest_from,r.digest_until
 FROM scheduled_report r JOIN telegram_chat c ON c.id=r.chat_id
 JOIN notification_preference n ON n.scope='chat' AND n.subject_id=r.chat_id AND n.kind='digests' AND n.enabled
 WHERE c.active AND r.digest_revision>r.queued_revision AND r.digest_until<=$1
 AND (r.queued_revision>0 OR $1>=r.digest_until+interval '44 hours' OR NOT EXISTS(
  SELECT 1 FROM match_poll p JOIN esport_match m ON m.id=p.match_id
  LEFT JOIN match_settlement s ON s.poll_id=p.id
  WHERE p.chat_id=r.chat_id AND p.status<>'CANCELLED'
   AND COALESCE(m.actual_started_at,m.scheduled_at)>=r.digest_from
   AND COALESCE(m.actual_started_at,m.scheduled_at)<r.digest_until
   AND (m.status='RUNNING' OR (m.status='FINISHED' AND (s.poll_id IS NULL OR s.needs_vote_recount)))
 ))
 ORDER BY r.digest_until,r.chat_id LIMIT 100`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []common.DigestJob
	for rows.Next() {
		var j common.DigestJob
		if err := rows.Scan(&j.ChatID.Value, &j.Kind, &j.Key, &j.TopicID, &j.Revision, &j.From, &j.Until); err != nil {
			return nil, err
		}
		out = append(out, j)
	}
	return out, rows.Err()
}

func (r *ScheduledReportRepository) ClaimDigest(ctx context.Context, job common.DigestJob) (bool, error) {
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE scheduled_report SET queued_revision=$4
  WHERE chat_id=$1 AND report_type=$2 AND period_key=$3 AND digest_revision=$4 AND queued_revision<$4`,
		job.ChatID.Value, job.Kind, job.Key, job.Revision)
	return tag.RowsAffected() == 1, err
}

// DigestCurrent rechecks both the revision and the opt-in at delivery.
func (r *ChatRepository) DigestCurrent(ctx context.Context, id int64, kind, key string, revision int64) (bool, error) {
	var allowed bool
	err := executor(ctx, r.pool).QueryRow(ctx, `
 SELECT EXISTS(SELECT 1 FROM scheduled_report r JOIN telegram_chat c ON c.id=r.chat_id
  JOIN notification_preference n ON n.scope='chat' AND n.subject_id=r.chat_id AND n.kind='digests' AND n.enabled
  WHERE c.active AND r.chat_id=$1 AND r.report_type=$2 AND r.period_key=$3 AND r.digest_revision=$4 AND r.queued_revision=$4)`,
		id, kind, key, revision).Scan(&allowed)
	return allowed, err
}
