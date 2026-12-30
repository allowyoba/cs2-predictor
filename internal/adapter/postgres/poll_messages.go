package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type PollMessageRepository struct{ pool *pgxpool.Pool }

func NewPollMessageRepository(pool *pgxpool.Pool) *PollMessageRepository {
	return &PollMessageRepository{pool: pool}
}
func (r *PollMessageRepository) PollSaved(ctx context.Context, p prediction.Poll) error {
	if p.TelegramMessageID == nil {
		return nil
	}
	if p.Status == prediction.PollClosed || p.Status == prediction.PollCancelled {
		if err := r.clearPollSchedule(ctx, p); err != nil {
			return err
		}
	}
	switch p.Status {
	case prediction.PollOpen:
		return r.enqueue(ctx, p, common.PollMessagePin, "telegram.poll-pin", `EXISTS(SELECT 1 FROM notification_preference n WHERE n.scope='chat' AND n.subject_id=p.chat_id AND n.kind='pin_polls' AND n.enabled)`)
	case prediction.PollCancelled:
		return r.enqueue(ctx, p, common.PollMessageUnpin, "telegram.poll-unpin", `true`)
	case prediction.PollClosed:
		return r.enqueue(ctx, p, common.PollMessageStream, "telegram.poll-stream", `p.stream_url IS NULL AND EXISTS(SELECT 1 FROM notification_preference n WHERE n.scope='chat' AND n.subject_id=p.chat_id AND n.kind='streams' AND n.enabled)`)
	default:
		return nil
	}
}
func (r *PollMessageRepository) enqueue(ctx context.Context, p prediction.Poll, kind, eventType, eligibility string) error {
	var claimed common.PollID
	err := executor(ctx, r.pool).QueryRow(ctx, `INSERT INTO poll_message_delivery(poll_id,kind)
 SELECT p.id,$2 FROM match_poll p JOIN telegram_chat c ON c.id=p.chat_id
 WHERE p.id=$1 AND c.active AND p.telegram_message_id IS NOT NULL AND `+eligibility+`
 ON CONFLICT(poll_id,kind) DO NOTHING RETURNING poll_id`, p.ID.Value, kind).Scan(&claimed.Value)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	payload, err := json.Marshal(common.PollMessageNotification{ChatID: p.ChatID.Value, PollID: p.ID.Value.String()})
	if err != nil {
		return err
	}
	_, err = NewOutbox(r.pool).Enqueue(ctx, "MATCH_POLL", p.ID.Value.String(), eventType, string(payload))
	return err
}
func (r *PollMessageRepository) PollMessage(ctx context.Context, id common.PollID, kind string, at time.Time) (*common.PollMessage, error) {
	if kind == common.PollMessageSchedule {
		return r.pollSchedule(ctx, id, at)
	}
	if kind == common.PollMessageGIF {
		return nil, nil
	}
	return r.pollReply(ctx, id, kind, at)
}

func (r *PollMessageRepository) pollReply(ctx context.Context, id common.PollID, kind string, at time.Time) (*common.PollMessage, error) {
	var m common.PollMessage
	m.PollID = id
	var status prediction.PollStatus
	var streamLanguage string
	var streamsRaw []byte
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT p.match_id,p.chat_id,p.telegram_message_id,p.topic_id,c.locale,c.timezone,a.name,b.name,d.message_id,p.status,em.scheduled_at,em.status,COALESCE(c.stream_language,''),
 (SELECT jsonb_agg(jsonb_build_object('url',s.url,'language',s.language,'main',s.main,'official',s.official)) FROM match_stream s WHERE s.match_id=em.id)
 FROM poll_message_delivery d JOIN match_poll p ON p.id=d.poll_id JOIN telegram_chat c ON c.id=p.chat_id
 JOIN esport_match em ON em.id=p.match_id
 JOIN match_team t1 ON t1.match_id=em.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=em.id AND t2.position=2
 JOIN team a ON a.id=t1.team_id JOIN team b ON b.id=t2.team_id
 WHERE p.id=$1 AND p.telegram_message_id IS NOT NULL AND d.kind=$2 AND c.active
 AND (d.queued_at>=$3::timestamptz-interval '30 minutes' OR d.kind IN ('PIN','UNPIN') OR (d.kind='STREAM_LINK' AND em.scheduled_at>=$3::timestamptz-interval '30 minutes'))
 AND (d.kind='UNPIN' OR (em.status NOT IN ('CANCELLED','FORFEIT') AND p.status<>'CANCELLED'))
 AND (d.kind<>'GIF_CARD' OR (p.status='OPEN' AND p.closes_at>$3 AND em.status='NOT_STARTED'))`, id.Value, kind, at).Scan(&m.MatchID.Value, &m.ChatID.Value, &m.ReplyID, &m.TopicID, &m.Locale, &m.Timezone, &m.First, &m.Second, &m.MessageID, &status, &m.ScheduledAt, &m.MatchStatus, &streamLanguage, &streamsRaw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if m.MessageID != nil {
		return &m, nil
	}
	switches := NewChatRepository(r.pool)
	prefs, err := switches.NotifySettings(ctx, common.ScopeChat, m.ChatID.Value)
	if err != nil {
		return nil, err
	}
	if kind == common.PollMessageUnpin {
		return &m, nil
	}
	if kind == common.PollMessagePin {
		if status != prediction.PollOpen || !prefs[string(common.ChatPinPolls)] {
			return nil, nil
		}
		return &m, nil
	}
	if kind == common.PollMessageStream {
		return pollStreamMessage(m, status, prefs, streamsRaw, streamLanguage, at)
	}
	if status != prediction.PollClosed || !prefs[string(common.ChatAIParticipant)] {
		return nil, nil
	}
	m.Forecast, err = NewScoringRepository(r.pool).AIForecast(ctx, id)
	if err != nil {
		return nil, err
	}
	if m.Forecast == nil {
		return nil, nil
	}
	return &m, nil
}
func (r *PollMessageRepository) MarkPollMessageDelivered(ctx context.Context, message common.PollMessage, kind string, messageID int64) error {
	if kind == common.PollMessageSchedule {
		// A second move or closure may have arrived while Telegram was editing.
		_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE poll_message_delivery SET message_id=$3
			WHERE poll_id=$1 AND kind=$2 AND queued_at=$4 AND message_id IS NULL`,
			message.PollID.Value, kind, messageID, message.QueuedAt)
		return err
	}
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE poll_message_delivery SET message_id=$3 WHERE poll_id=$1 AND kind=$2 AND message_id IS NULL`, message.PollID.Value, kind, messageID)
		if err != nil {
			return err
		}
		if kind == common.PollMessageStream {
			return NewPredictionRepository(r.pool).MarkPollStreamAnnounced(ctx, message.PollID, message.StreamURL)
		}
		return nil
	})
}

func pollStreamMessage(m common.PollMessage, status prediction.PollStatus, prefs map[string]bool, raw []byte, language string, at time.Time) (*common.PollMessage, error) {
	if status != prediction.PollClosed || !prefs[string(common.ChatNotifyStreams)] || (m.MatchStatus != string(competition.MatchRunning) && m.MatchStatus != string(competition.MatchNotStarted)) {
		return nil, nil
	}
	if m.MatchStatus != string(competition.MatchRunning) {
		if m.ScheduledAt == nil {
			return nil, nil
		}
		if at.Before(*m.ScheduledAt) {
			return nil, common.Deferred(*m.ScheduledAt, "match broadcast waits for kickoff")
		}
		if m.MatchStatus == string(competition.MatchPostponed) {
			return nil, nil
		}
	}
	var streams []competition.Stream
	if err := json.Unmarshal(raw, &streams); err != nil {
		return nil, nil
	}
	settings := chat.Settings{Locale: m.Locale, StreamLanguage: common.LocaleFrom(language)}
	stream, ok := (competition.Match{Streams: streams}).StreamFor(settings.StreamLocale())
	if !ok {
		return nil, nil
	}
	m.StreamURL = stream.URL
	m.StreamLanguage = stream.Language
	m.StreamLocale = settings.StreamLocale()
	return &m, nil
}

func (r *PollMessageRepository) QueueUnpin(ctx context.Context, chatID int64, messageID *int64) error {
	if messageID == nil {
		return nil
	}
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		var id common.PollID
		err := executor(ctx, r.pool).QueryRow(ctx, `SELECT id FROM match_poll WHERE chat_id=$1 AND telegram_message_id=$2`, chatID, *messageID).Scan(&id.Value)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		p := prediction.Poll{ID: id, ChatID: common.ChatID{Value: chatID}, TelegramMessageID: messageID}
		return r.enqueue(ctx, p, common.PollMessageUnpin, "telegram.poll-unpin", `true`)
	})
}
