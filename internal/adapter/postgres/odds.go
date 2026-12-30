package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5/pgxpool"
	"time"
)

type OddsRepository struct {
	pool      *pgxpool.Pool
	Bookmaker string
	preview   bool
}

func NewOddsRepository(pool *pgxpool.Pool) *OddsRepository { return &OddsRepository{pool: pool} }

// Market previews have their own cache and never enter competitive scoring.
func NewMarketPreviews(pool *pgxpool.Pool, bookmaker string) *OddsRepository {
	return &OddsRepository{pool: pool, Bookmaker: bookmaker, preview: true}
}

func (r *OddsRepository) OddsEnabled(ctx context.Context, chat common.ChatID) (bool, error) {
	var enabled bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT COALESCE((SELECT enabled FROM chat_odds_setting WHERE chat_id=$1),false)`, chat.Value).Scan(&enabled)
	return enabled, err
}
func (r *OddsRepository) SetOddsEnabled(ctx context.Context, chat common.ChatID, enabled bool) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO chat_odds_setting(chat_id,enabled) VALUES($1,$2) ON CONFLICT(chat_id) DO UPDATE SET enabled=excluded.enabled`, chat.Value, enabled)
	return err
}
func (r *OddsRepository) FreezeOddsMode(ctx context.Context, chat common.ChatID, event common.EventID) (bool, error) {
	var enabled bool
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		if _, err := ex.Exec(ctx, `INSERT INTO event_odds_mode(chat_id,event_id,enabled)
 SELECT $1,$2,COALESCE((SELECT enabled FROM chat_odds_setting WHERE chat_id=$1),false)
 AND NOT EXISTS(SELECT 1 FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.chat_id=$1 AND m.event_id=$2)
 ON CONFLICT DO NOTHING`, chat.Value, event.Value); err != nil {
			return err
		}
		return ex.QueryRow(ctx, `SELECT enabled FROM event_odds_mode WHERE chat_id=$1 AND event_id=$2`, chat.Value, event.Value).Scan(&enabled)
	})
	return enabled, err
}
func (r *OddsRepository) CachedResponse(ctx context.Context, key string, at time.Time) ([]byte, error) {
	body, _, err := r.CachedResponseWithExpiry(ctx, key, at)
	return body, err
}

func (r *OddsRepository) CachedResponseWithExpiry(ctx context.Context, key string, at time.Time) ([]byte, time.Time, error) {
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT response,expires_at FROM provider_http_cache WHERE cache_key=$1 AND expires_at>$2`, key, at)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	var b []byte
	var expires time.Time
	if rows.Next() {
		err = rows.Scan(&b, &expires)
	}
	if err != nil {
		return nil, time.Time{}, err
	}
	return b, expires, rows.Err()
}
func (r *OddsRepository) CacheResponse(ctx context.Context, key string, b []byte, expires time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO provider_http_cache VALUES($1,$2,$3) ON CONFLICT(cache_key) DO UPDATE SET response=excluded.response,expires_at=excluded.expires_at`, key, b, expires)
	return err
}
func (r *OddsRepository) ReserveRequest(ctx context.Context, provider string, at time.Time, monthly, daily int) (bool, error) {
	reserved := false
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		if _, err := ex.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, provider); err != nil {
			return err
		}
		day := at.UTC().Format("2006-01-02")
		var monthCount, dayCount int
		var blocked bool
		if err := ex.QueryRow(ctx, `SELECT COALESCE(sum(attempts),0),COALESCE(sum(attempts) FILTER(WHERE day=$2::date),0), EXISTS(SELECT 1 FROM provider_retry_state WHERE provider=$1 AND retry_after>$3) FROM provider_request_budget WHERE provider=$1 AND day>=date_trunc('month',$2::date)::date AND day<(date_trunc('month',$2::date)+interval '1 month')::date`, provider, day, at).Scan(&monthCount, &dayCount, &blocked); err != nil {
			return err
		}
		if blocked || monthCount >= monthly || dayCount >= daily {
			return nil
		}
		_, err := ex.Exec(ctx, `INSERT INTO provider_request_budget VALUES($1,$2::date,1) ON CONFLICT(provider,day) DO UPDATE SET attempts=provider_request_budget.attempts+1`, provider, day)
		reserved = err == nil
		return err
	})
	return reserved, err
}

func (r *OddsRepository) OddsLeaderboard(ctx context.Context, chat common.ChatID, event common.EventID) ([]scoring.UserStanding, error) {
	return r.OddsLeaderboardPeriod(ctx, chat, scoring.ForEvent(event))
}
func (r *OddsRepository) OddsLeaderboardPeriod(ctx context.Context, chat common.ChatID, period scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	zone, err := NewScoringRepository(r.pool).chatTimezone(ctx, chat)
	if err != nil {
		return nil, err
	}
	clause, extra := periodClause(period, zone)
	args := append([]any{chat.Value}, extra...)
	rows, err := executor(ctx, r.pool).Query(ctx, pricedVotes+` AND p.chat_id=$1`+clause+`)
 SELECT user_id,display_name,sum(CASE WHEN exact THEN price_cents::bigint*10 ELSE 0 END)-count(*)*1000,count(*) FILTER(WHERE exact),count(*) FROM priced GROUP BY user_id,display_name ORDER BY 3 DESC,user_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []scoring.UserStanding
	for rows.Next() {
		var st scoring.UserStanding
		if err := rows.Scan(&st.UserID.Value, &st.DisplayName, &st.Points, &st.ExactPredictions, &st.Predictions); err != nil {
			return nil, err
		}
		st.CorrectPredictions = st.ExactPredictions
		st.Rank = 1
		if len(out) > 0 {
			prev := out[len(out)-1]
			st.Rank = prev.Rank
			if prev.Points != st.Points {
				st.Rank++
			}
		}
		out = append(out, st)
	}
	return out, rows.Err()
}

// Scores are unique per poll. Validate the entire set before charging any player.
const completeSeriesOptions = `(SELECT count(*)=CASE m.series_kind
 WHEN 'BEST_OF' THEN 2*(m.series_size/2+1) WHEN 'FIXED_MAPS' THEN m.series_size+1 WHEN 'FIRST_TO' THEN 2*m.series_size END
 AND bool_and(CASE m.series_kind
 WHEN 'BEST_OF' THEN greatest(po.first_score,po.second_score)=m.series_size/2+1 AND po.first_score<>po.second_score
 WHEN 'FIRST_TO' THEN greatest(po.first_score,po.second_score)=m.series_size AND po.first_score<>po.second_score
 WHEN 'FIXED_MAPS' THEN po.first_score=m.series_size-po.second_score
 ELSE false END)
 FROM poll_option po WHERE po.poll_id=p.id)`

const completePricedOptions = completeSeriesOptions + ` AND NOT EXISTS(SELECT 1 FROM poll_option po WHERE po.poll_id=p.id AND NOT EXISTS(SELECT 1 FROM poll_option_odds pr WHERE pr.poll_id=p.id AND pr.option_index=po.option_index))`

const pricedVotes = `WITH votes AS (
 SELECT v.poll_id,v.user_id,v.option_index,v.voted_at,false separate FROM prediction_vote v LEFT JOIN poll_odds_policy op ON op.poll_id=v.poll_id WHERE op.mode IS NULL OR op.mode IN ('WAIT','LATE') OR (op.mode='INSTANT' AND op.state='READY')
 UNION ALL
 SELECT v.poll_id,v.user_id,choice.option_index,choice.voted_at,true
 FROM odds_prediction_vote v JOIN poll_odds_policy op ON op.poll_id=v.poll_id
 JOIN match_poll poll ON poll.id=v.poll_id JOIN esport_match fixture ON fixture.id=poll.match_id
 CROSS JOIN LATERAL (
   SELECT option_index,voted_at FROM (
    SELECT v.option_index,v.voted_at
    UNION ALL SELECT h.option_index,h.voted_at FROM odds_vote_revision h WHERE h.poll_id=v.poll_id AND h.user_id=v.user_id
   ) choices WHERE voted_at<LEAST(poll.closes_at,fixture.actual_started_at)
   ORDER BY voted_at DESC LIMIT 1
 ) choice
 WHERE op.mode='SEPARATE' AND op.state='READY'
 ), priced AS (
 SELECT p.id poll_id,p.chat_id,COALESCE(m.actual_started_at,m.scheduled_at) played_at,v.user_id,COALESCE(NULLIF(u.nickname,''),u.display_name,'') display_name,r.price_cents,
 CASE WHEN t1.team_id=p.first_team_id THEN o.first_score||':'||o.second_score ELSE o.second_score||':'||o.first_score END pick,
 CASE WHEN NOT v.separate THEN a.kind='EXACT_SCORE' ELSE o.first_score=CASE WHEN t1.team_id=p.first_team_id THEN m.first_score ELSE m.second_score END AND o.second_score=CASE WHEN t1.team_id=p.first_team_id THEN m.second_score ELSE m.first_score END END exact
 FROM match_poll p JOIN esport_match m ON m.id=p.match_id JOIN match_settlement ms ON ms.poll_id=p.id AND NOT ms.needs_vote_recount
 JOIN votes v ON v.poll_id=p.id JOIN poll_option o ON o.poll_id=v.poll_id AND o.option_index=v.option_index
 JOIN poll_odds_snapshot os ON os.poll_id=p.id JOIN poll_option_odds r ON r.poll_id=p.id AND r.option_index=v.option_index
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1
 LEFT JOIN score_award a ON a.poll_id=v.poll_id AND a.user_id=v.user_id
 LEFT JOIN telegram_user u ON u.id=v.user_id
 JOIN telegram_chat c ON c.id=p.chat_id
 WHERE m.status='FINISHED' AND p.status<>'CANCELLED' AND os.format_kind=m.series_kind AND os.format_size=m.series_size
 AND m.first_score IS NOT NULL AND m.second_score IS NOT NULL
 AND (NOT v.separate OR (os.observed_at<=v.voted_at AND ` + completeSeriesOptions + `))
 AND (NOT EXISTS(SELECT 1 FROM poll_odds_policy pol WHERE pol.poll_id=p.id AND pol.mode='INSTANT')
 OR (os.bookmaker LIKE 'internal:%' AND os.fixture_id=m.id::text AND os.trained_before<=os.observed_at AND os.observed_at<=p.published_at
 AND p.telegram_message_id>0 AND p.telegram_poll_id<>'' AND p.status='CLOSED'
 AND p.published_at<LEAST(p.closes_at,m.actual_started_at) AND v.voted_at<LEAST(p.closes_at,m.actual_started_at)
 AND ` + completePricedOptions + `))
 AND EXISTS(SELECT 1 FROM match_team mt WHERE mt.match_id=m.id AND mt.team_id=p.first_team_id)
 AND EXISTS(SELECT 1 FROM match_team mt WHERE mt.match_id=m.id AND mt.team_id=p.second_team_id)`
