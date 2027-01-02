package postgres

import (
	"context"
	"errors"
	"maps"
	"time"

	"github.com/jackc/pgx/v5"

	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func (r *PredictionRepository) PendingPublications(ctx context.Context) ([]common.PollID, error) {
	rows, err := r.pool.Query(ctx, `SELECT a.poll_id FROM match_poll_attempt a JOIN match_poll p ON p.id=a.poll_id
 WHERE a.publication IS NOT NULL AND p.status='OPEN' AND p.telegram_poll_id IS NULL AND p.telegram_message_id IS NULL
 AND p.closes_at>clock_timestamp() ORDER BY p.closes_at,p.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []common.PollID
	for rows.Next() {
		var id common.PollID
		if err := rows.Scan(&id.Value); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func matchesDraft(p prediction.Poll, pub prediction.Publication) bool {
	if p.ChatID != pub.ChatID || p.MatchID != pub.MatchID || p.FirstTeamID != pub.First || p.SecondTeamID != pub.Second ||
		p.OddsMode != pub.Mode || !pub.Points.Valid() || !p.ClosesAt.Equal(pub.ClosesAt) || len(p.Options) != len(pub.Options) {
		return false
	}
	return matchesOptions(p, pub) && matchesPrices(p, pub)
}

func matchesOptions(p prediction.Poll, pub prediction.Publication) bool {
	scores := pub.Format.PossibleScores()
	if len(scores) == 0 || len(scores) != len(pub.Options) {
		return false
	}
	seen := map[string]bool{}
	for i, opt := range pub.Options {
		if opt.Index != p.Options[i].Index || opt.Score != p.Options[i].Score || opt.Score != scores[i] || opt.PersistentID == "" || seen[opt.PersistentID] || p.Options[i].PersistentID != "" {
			return false
		}
		seen[opt.PersistentID] = true
	}
	return true
}

func matchesPrices(p prediction.Poll, pub prediction.Publication) bool {
	if pub.Mode == prediction.OddsInstant {
		return p.Odds == nil && (pub.Odds == nil || pub.Odds.Matches(pub.Format))
	}
	if pub.Odds == nil || p.Odds == nil {
		return pub.Odds == nil && p.Odds == nil
	}
	return pub.Odds.Matches(pub.Format) && p.Odds.Matches(pub.Format) && p.Odds.Bookmaker == pub.Odds.Bookmaker &&
		p.Odds.FixtureID == pub.Odds.FixtureID && maps.Equal(p.Odds.Prices, pub.Odds.Prices)
}

// Candidate discovery cannot hold locks across the individual recovery transactions.
func (r *PredictionRepository) WithPendingPublication(ctx context.Context, id common.PollID, apply func(context.Context, prediction.Poll) error) error {
	return r.withLockedPoll(ctx, id.Value, `p.id=$1 AND p.status='OPEN' AND p.telegram_poll_id IS NULL
 AND p.telegram_message_id IS NULL AND p.closes_at>clock_timestamp()`, "FOR UPDATE OF p SKIP LOCKED", apply)
}

// Called under WithPendingPublication. Never query a provider or send a replacement.
func (r *PredictionRepository) RestorePublication(ctx context.Context, p prediction.Poll) (*prediction.Poll, error) {
	if !InTransaction(ctx) {
		return nil, errors.New("missing recovery transaction")
	}
	db := executor(ctx, r.pool)
	var pub prediction.Publication
	var token, telegramID string
	var messageID int64
	var at time.Time
	err := db.QueryRow(ctx, `SELECT token::text,telegram_poll_id,telegram_message_id,acknowledged_at,publication
 FROM match_poll_attempt WHERE poll_id=$1 AND publication IS NOT NULL FOR UPDATE SKIP LOCKED`, p.ID.Value).Scan(&token, &telegramID, &messageID, &at, &pub)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !at.Before(p.ClosesAt) || !matchesDraft(p, pub) {
		return nil, nil
	}
	tag, err := db.Exec(ctx, `UPDATE match_poll p SET published_at=$2,points_mode=$3
 FROM esport_match m,telegram_chat c WHERE p.id=$1 AND p.status='OPEN' AND p.published_at IS NULL
 AND p.telegram_poll_id IS NULL AND p.telegram_message_id IS NULL AND c.id=p.chat_id AND c.active
 AND p.match_id=m.id AND m.status='NOT_STARTED' AND m.actual_started_at IS NULL
 AND p.closes_at=m.scheduled_at AND p.closes_at>clock_timestamp()
 AND m.series_kind=$4 AND m.series_size=$5
 AND EXISTS(SELECT FROM match_team WHERE match_id=m.id AND position=1 AND team_id=p.first_team_id)
 AND EXISTS(SELECT FROM match_team WHERE match_id=m.id AND position=2 AND team_id=p.second_team_id)`, p.ID.Value, at, pub.Points, pub.Format.Kind, pub.Format.Size)
	if err != nil || tag.RowsAffected() != 1 {
		return nil, err
	}
	p.Options, p.TopicID, p.PointsMode, p.BotManagedDeadline = pub.Options, pub.TopicID, pub.Points, true
	if pub.Mode == prediction.OddsInstant && pub.Odds != nil {
		p.Odds = pub.Odds
		odds := NewOddsRepository(r.pool)
		odds.Bookmaker = p.Odds.Bookmaker
		if err := odds.FreezeInstant(ctx, p); err != nil {
			return nil, err
		}
	}
	p.TelegramPollID, p.TelegramMessageID = &telegramID, &messageID
	saved, err := r.SavePoll(ctx, p)
	if err != nil {
		return nil, err
	}
	return &saved, r.FinishMatchPoll(ctx, p.ID, token, true)
}
