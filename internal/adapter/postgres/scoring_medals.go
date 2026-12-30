package postgres

import (
	"context"
	"errors"
	"fmt"
	"github.com/jackc/pgx/v5"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func (r *ScoringRepository) MedalCounts(ctx context.Context, chatID common.ChatID) (map[common.UserID]scoring.MedalCount, error) {
	return r.periodMedals(ctx, "em.chat_id", []any{chatID.Value}, "")
}

// Medal dates follow the award, while game/team filters use the event's matches.
func (r *ScoringRepository) periodMedals(ctx context.Context, scope string, args []any, clause string) (map[common.UserID]scoring.MedalCount, error) {
	filter := ""
	if clause != "" {
		clause = strings.ReplaceAll(clause, "COALESCE(m.actual_started_at, m.scheduled_at)", "em.awarded_at")
		filter = ` AND EXISTS (
			SELECT 1 FROM esport_match m
			JOIN match_poll p ON p.match_id = m.id
			WHERE m.event_id = em.event_id AND p.chat_id = em.chat_id` + clause + `)`
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `
		SELECT em.user_id,
		       COUNT(*) FILTER (WHERE em.place = 1),
		       COUNT(*) FILTER (WHERE em.place = 2),
		       COUNT(*) FILTER (WHERE em.place = 3)
		FROM event_medal em
		JOIN telegram_chat c ON c.id = em.chat_id
		WHERE `+scope+` = $1`+filter+` GROUP BY em.user_id`, args...)

	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[common.UserID]scoring.MedalCount{}
	for rows.Next() {
		var userVal int64
		var mc scoring.MedalCount
		if err := rows.Scan(&userVal, &mc.Gold, &mc.Silver, &mc.Bronze); err != nil {
			return nil, err
		}
		out[common.UserID{Value: userVal}] = mc
	}
	return out, rows.Err()
}

func (r *ScoringRepository) AwardMedals(ctx context.Context, chatID common.ChatID, eventID common.EventID, standings []scoring.UserStanding, at time.Time) error {
	users := make([]int64, 0, len(standings))
	places := make([]int16, 0, len(standings))
	for _, s := range standings {
		if s.Rank >= 1 && s.Rank <= 3 {
			users = append(users, s.UserID.Value)
			places = append(places, int16(s.Rank))
		}
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `
		WITH desired AS (SELECT * FROM unnest($4::bigint[], $5::smallint[]) AS d(user_id, place)),
		removed AS (
			DELETE FROM event_medal e WHERE e.chat_id=$1 AND e.event_id=$2
				AND NOT EXISTS (SELECT 1 FROM desired d WHERE d.user_id=e.user_id)
		)
		INSERT INTO event_medal(chat_id, event_id, user_id, place, awarded_at)
		SELECT $1, $2, d.user_id, d.place, COALESCE((
			SELECT completed_at FROM event_chat_completion WHERE chat_id=$1 AND event_id=$2
		), $3) FROM desired d
		ON CONFLICT (chat_id, event_id, user_id) DO UPDATE SET place=excluded.place
			WHERE event_medal.place IS DISTINCT FROM excluded.place`, chatID.Value, eventID.Value, at, users, places)
	return err
}

func (r *ScoringRepository) EventCompletion(ctx context.Context, chatID common.ChatID, eventID common.EventID) (scoring.EventCompletion, bool, error) {
	var result scoring.EventCompletion
	err := executor(ctx, r.pool).QueryRow(ctx,
		`SELECT result_hash, COALESCE(stats_hash, '') FROM event_chat_completion WHERE chat_id = $1 AND event_id = $2`, chatID.Value, eventID.Value).
		Scan(&result.ResultHash, &result.StatsHash)
	if errors.Is(err, pgx.ErrNoRows) {
		return scoring.EventCompletion{}, false, nil
	}
	return result, err == nil, err
}

func (r *ScoringRepository) MarkEventCompleted(ctx context.Context, chatID common.ChatID, eventID common.EventID, result scoring.EventCompletion, at time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx,
		`INSERT INTO event_chat_completion(chat_id, event_id, result_hash, stats_hash, completed_at, exact_tiebreak)
		 VALUES ($1, $2, $3, $4, $5, (SELECT exact_tiebreak FROM telegram_chat WHERE id=$1))
		 ON CONFLICT (chat_id, event_id) DO UPDATE SET result_hash=excluded.result_hash, stats_hash=excluded.stats_hash`,
		chatID.Value, eventID.Value, result.ResultHash, result.StatsHash, at)
	return err
}

// LockEventCompletion acquires a transaction-scoped Postgres advisory lock
// (pg_advisory_xact_lock) keyed by (chatID, eventID), auto-released at
// COMMIT/ROLLBACK — see the interface doc comment for why this exists. The
// two int64 inputs are combined into one lock key via hashtextextended
// (chatID alone isn't a safe key: two different events completing in the
// same chat around the same time must not serialize against each other,
// only two attempts at completing the *same* (chat, event) should).
func (r *ScoringRepository) LockEventCompletion(ctx context.Context, chatID common.ChatID, eventID common.EventID) error {
	// The key is formatted in Go, as a single text arg, rather than
	// concatenated in SQL from two params of different types — pgx infers
	// each placeholder's wire type from how it's used in the query, and a
	// bigint arg cast to ::text inline like "$1::text || ..." doesn't
	// resolve to a type pgx already has an int64-to-text encode plan for.
	// Keep the rule read by the final leaderboard stable until it is archived.
	if _, err := executor(ctx, r.pool).Exec(ctx, "SELECT id FROM telegram_chat WHERE id=$1 FOR SHARE", chatID.Value); err != nil {
		return err
	}
	key := fmt.Sprintf("%d:%s", chatID.Value, eventID.Value)
	_, err := executor(ctx, r.pool).Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, key)
	return err
}
