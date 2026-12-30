package postgres

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"errors"
	"github.com/jackc/pgx/v5"
	"time"
)

func (r *OddsRepository) OddsPolicy(ctx context.Context, id common.ChatID) (prediction.OddsPolicy, error) {
	p := prediction.DefaultOddsPolicy()
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT enabled,publication_mode,rankings,primary_ranking FROM chat_odds_setting WHERE chat_id=$1`, id.Value).Scan(&p.Enabled, &p.Mode, &p.Rankings, &p.Primary)
	if errors.Is(err, pgx.ErrNoRows) {
		err = nil
	}
	return p, err
}
func (r *OddsRepository) SetOddsPolicy(ctx context.Context, id common.ChatID, p prediction.OddsPolicy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO chat_odds_setting(chat_id,enabled,publication_mode,rankings,primary_ranking) VALUES($1,$2,$3,$4,$5) ON CONFLICT(chat_id) DO UPDATE SET enabled=excluded.enabled,publication_mode=excluded.publication_mode,rankings=excluded.rankings,primary_ranking=excluded.primary_ranking`, id.Value, p.Enabled, p.Mode, p.Rankings, p.Primary)
	return err
}
func (r *ChatRepository) OddsPolicy(ctx context.Context, id common.ChatID) (prediction.OddsPolicy, error) {
	return NewOddsRepository(r.pool).OddsPolicy(ctx, id)
}
func (r *ChatRepository) SetOddsPolicy(ctx context.Context, id common.ChatID, p prediction.OddsPolicy) error {
	return NewOddsRepository(r.pool).SetOddsPolicy(ctx, id, p)
}
func (r *OddsRepository) QuoteForMatch(ctx context.Context, m competition.Match) (*prediction.OddsSnapshot, error) {
	return r.quoteForMatch(ctx, m, false)
}
func (r *OddsRepository) QuoteForLock(ctx context.Context, m competition.Match) (*prediction.OddsSnapshot, error) {
	return r.quoteForMatch(ctx, m, true)
}
func (r *OddsRepository) searchTable() string {
	if r.preview {
		return "market_odds_search"
	}
	return "match_odds_search"
}

func (r *OddsRepository) quoteForMatch(ctx context.Context, m competition.Match, locked bool) (*prediction.OddsSnapshot, error) {
	if !m.ParticipantsKnown() || m.ScheduledAt == nil {
		return nil, nil
	}
	var raw []byte
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT quote FROM `+r.searchTable()+` WHERE match_id=$1 AND first_team_id=$2 AND second_team_id=$3 AND series_kind=$4 AND series_size=$5 AND scheduled_at=$6 AND checked_at>now()-interval '24 hours' AND (NOT $7 OR (search_window=4 AND checked_at>=scheduled_at-interval '1 hour')) AND ($8='' OR bookmaker=$8)`, m.ID.Value, m.FirstTeam.ID.Value, m.SecondTeam.ID.Value, m.Format.Kind, m.Format.Size, m.ScheduledAt, locked, r.Bookmaker).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(raw) == 0 {
		return nil, nil
	}
	var q prediction.OddsSnapshot
	err = json.Unmarshal(raw, &q)
	if err != nil {
		return nil, err
	}
	if r.preview && !freshMarket(&q, time.Now()) {
		return nil, nil
	}
	if !q.Matches(m.Format) || (locked && (q.ObservedAt.Before(m.ScheduledAt.Add(-time.Hour)) || !q.ObservedAt.Before(*m.ScheduledAt))) {
		return nil, nil
	}
	return &q, nil
}
func (r *OddsRepository) OddsWork(ctx context.Context, now time.Time) ([]prediction.OddsWork, error) {
	if r.preview {
		return r.marketWork(ctx, now)
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `WITH candidates AS (
 SELECT m.id,m.scheduled_at,m.series_kind,m.series_size,t1.team_id first_team,t2.team_id second_team,
 EXISTS(SELECT 1 FROM match_poll p JOIN poll_odds_policy op ON op.poll_id=p.id WHERE p.match_id=m.id AND op.mode='LATE' AND op.state='WAITING') late,
 CASE WHEN m.scheduled_at>$1::timestamptz+interval '6 hours' THEN 1 WHEN m.scheduled_at>$1::timestamptz+interval '3 hours' THEN 2 WHEN m.scheduled_at>$1::timestamptz+interval '1 hour' THEN 3 ELSE 4 END search_window
 FROM esport_match m JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 WHERE m.status='NOT_STARTED' AND (m.actual_started_at IS NULL OR m.actual_started_at>$1) AND m.scheduled_at>$1::timestamptz+interval '1 minute' AND m.scheduled_at<=$1::timestamptz+interval '24 hours'
 AND (EXISTS(SELECT 1 FROM match_poll p JOIN poll_odds_policy op ON op.poll_id=p.id JOIN telegram_chat c ON c.id=p.chat_id WHERE p.match_id=m.id AND p.status='OPEN' AND op.state='WAITING' AND c.active)
 OR EXISTS(SELECT 1 FROM event_subscription s JOIN chat_odds_setting os ON os.chat_id=s.chat_id JOIN telegram_chat c ON c.id=s.chat_id LEFT JOIN event_odds_mode eom ON eom.chat_id=s.chat_id AND eom.event_id=s.event_id WHERE `+withinPollScope+` AND s.event_id=m.event_id AND s.active AND c.active AND COALESCE(eom.enabled,os.enabled) AND NOT EXISTS(SELECT 1 FROM match_poll p WHERE p.match_id=m.id AND p.chat_id=s.chat_id))
 OR ($2 NOT LIKE $3 AND m.scheduled_at>$1::timestamptz+interval '15 minutes' AND m.scheduled_at<=$1::timestamptz+interval '35 minutes'
     AND EXISTS(SELECT 1 FROM match_poll p JOIN poll_odds_policy op ON op.poll_id=p.id
       JOIN telegram_chat c ON c.id=p.chat_id
       WHERE p.match_id=m.id AND p.status='OPEN' AND op.state='READY' AND c.active))
 OR EXISTS(SELECT 1 FROM target_follow_match fm JOIN target_subscription ts ON ts.id=fm.subscription_id JOIN chat_odds_setting os ON os.chat_id=ts.chat_id JOIN telegram_chat c ON c.id=ts.chat_id LEFT JOIN event_odds_mode eom ON eom.chat_id=ts.chat_id AND eom.event_id=m.event_id WHERE `+withinPollScope+` AND fm.match_id=m.id AND `+currentRecordedFollow+` AND COALESCE(eom.enabled,os.enabled) AND c.active AND NOT EXISTS(SELECT 1 FROM match_poll p WHERE p.match_id=m.id AND p.chat_id=ts.chat_id)))
 ) SELECT c.id,c.search_window,c.late FROM candidates c LEFT JOIN match_odds_search s ON s.match_id=c.id
 WHERE s.match_id IS NULL OR ($2<>'' AND s.bookmaker<>$2) OR s.first_team_id<>c.first_team OR s.second_team_id<>c.second_team OR s.series_kind<>c.series_kind OR s.series_size<>c.series_size OR s.scheduled_at<>c.scheduled_at
 OR (s.search_window<c.search_window AND (s.quote IS NULL OR (c.search_window=4 AND
      (c.late OR c.scheduled_at<=$1::timestamptz+interval '35 minutes')))) ORDER BY c.scheduled_at LIMIT 64`, now, r.Bookmaker, prediction.InternalOddsSourcePrefix+"%")
	if err != nil {
		return nil, err
	}
	return scanOddsWork(rows)
}

func scanOddsWork(rows pgx.Rows) ([]prediction.OddsWork, error) {
	defer rows.Close()
	out := []prediction.OddsWork{}
	for rows.Next() {
		var w prediction.OddsWork
		if err := rows.Scan(&w.MatchID.Value, &w.Window, &w.Late); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}
func (r *OddsRepository) RecordOddsSearch(ctx context.Context, m competition.Match, window int, q *prediction.OddsSnapshot, now time.Time) error {
	var raw []byte
	var err error
	if q != nil {
		raw, err = json.Marshal(q)
		if err != nil {
			return err
		}
	}
	return RunInTx(ctx, r.pool, func(txCtx context.Context) error {
		ex := executor(txCtx, r.pool)
		_, err := ex.Exec(txCtx, `INSERT INTO `+r.searchTable()+` AS recent(match_id,first_team_id,second_team_id,series_kind,series_size,scheduled_at,search_window,quote,checked_at,bookmaker) VALUES($1,$2,$3,$4,$5,$6,$7,$8,$9,$10) ON CONFLICT(match_id) DO UPDATE SET first_team_id=excluded.first_team_id,second_team_id=excluded.second_team_id,series_kind=excluded.series_kind,series_size=excluded.series_size,scheduled_at=excluded.scheduled_at,search_window=excluded.search_window,quote=CASE WHEN excluded.quote IS NULL AND excluded.search_window=4
 AND recent.first_team_id=excluded.first_team_id AND recent.second_team_id=excluded.second_team_id
 AND recent.series_kind=excluded.series_kind AND recent.series_size=excluded.series_size
 AND recent.scheduled_at=excluded.scheduled_at AND recent.bookmaker=excluded.bookmaker
 THEN recent.quote ELSE excluded.quote END,checked_at=excluded.checked_at,bookmaker=excluded.bookmaker`, m.ID.Value, m.FirstTeam.ID.Value, m.SecondTeam.ID.Value, m.Format.Kind, m.Format.Size, m.ScheduledAt, window, raw, now, r.Bookmaker)
		if err != nil || q == nil || q.IsInternal() || q.ObservedAt.IsZero() || !q.ObservedAt.Before(*m.ScheduledAt) || !q.Matches(m.Format) {
			return err
		}
		_, err = ex.Exec(txCtx, `INSERT INTO match_market_quote_history
 (match_id,observed_at,bookmaker,first_team_id,second_team_id,series_kind,series_size,prices)
 VALUES($1,$2,$3,$4,$5,$6,$7,($8::jsonb)->'prices') ON CONFLICT DO NOTHING`,
			m.ID.Value, q.ObservedAt, q.Bookmaker, m.FirstTeam.ID.Value, m.SecondTeam.ID.Value, m.Format.Kind, m.Format.Size, string(raw))
		return err
	})
}
func (r *OddsRepository) PendingOddsPolls(ctx context.Context, now time.Time) ([]prediction.Poll, error) {
	return NewPredictionRepository(r.pool).queryPolls(ctx, ` WHERE op.state='WAITING' AND p.status='OPEN' AND p.telegram_message_id IS NOT NULL AND p.closes_at>$1
 AND EXISTS (SELECT 1 FROM telegram_chat c WHERE c.id=p.chat_id AND c.active)
 ORDER BY p.closes_at LIMIT 200`, now)
}
func (r *OddsRepository) FinishOddsPoll(ctx context.Context, p prediction.Poll, m competition.Match, q *prediction.OddsSnapshot, now time.Time) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error {
		ex := executor(ctx, r.pool)
		state := "FALLBACK"
		if q != nil {
			state = "READY"
		}
		tag, err := ex.Exec(ctx, `UPDATE poll_odds_policy op SET state=$2 FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE op.poll_id=$1 AND p.id=op.poll_id AND op.state='WAITING' AND p.status='OPEN' AND m.status='NOT_STARTED' AND p.closes_at>$3 AND m.scheduled_at=p.closes_at AND m.series_kind=$4 AND m.series_size=$5 AND EXISTS(SELECT 1 FROM match_team t WHERE t.match_id=m.id AND t.position=1 AND t.team_id=p.first_team_id) AND EXISTS(SELECT 1 FROM match_team t WHERE t.match_id=m.id AND t.position=2 AND t.team_id=p.second_team_id)`, p.ID.Value, state, now, m.Format.Kind, m.Format.Size)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		if q != nil {
			p.Odds = q
			if err := NewPredictionRepository(r.pool).savePollOdds(ctx, p); err != nil {
				return err
			}
		}
		if q == nil {
			enabled, err := NewChatRepository(r.pool).NotifyEnabled(ctx, common.ScopeChat, p.ChatID.Value, string(common.ChatOddsMissing))
			if err != nil || !enabled {
				return err
			}
		}
		raw, err := json.Marshal(prediction.OddsNotice{PollID: p.ID.Value.String(), ChatID: p.ChatID.Value})
		if err != nil {
			return err
		}
		_, err = NewOutbox(r.pool).Enqueue(ctx, "MATCH_POLL", p.ID.Value.String(), "telegram.poll-odds", string(raw))
		return err
	})
}

func (r *OddsRepository) ProviderBackoff(ctx context.Context, provider string, now time.Time) (bool, error) {
	var blocked bool
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM provider_retry_state WHERE provider=$1 AND retry_after>$2)`, provider, now).Scan(&blocked)
	return blocked, err
}
func (r *OddsRepository) DeferProvider(ctx context.Context, provider string, until time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO provider_retry_state(provider,retry_after) VALUES($1,$2) ON CONFLICT(provider) DO UPDATE SET retry_after=GREATEST(provider_retry_state.retry_after,excluded.retry_after)`, provider, until)
	return err
}

func (r *OddsRepository) FreezeInstant(ctx context.Context, p prediction.Poll) error {
	q := p.Odds
	if !InTransaction(ctx) || r.preview || !q.IsInternal() || q.Bookmaker != r.Bookmaker || q.FixtureID != p.MatchID.Value.String() || q.TrainedBefore == nil || q.ObservedAt.IsZero() || q.TrainedBefore.After(q.ObservedAt) || !q.ObservedAt.Before(p.ClosesAt) || !q.Matches(competition.SeriesFormat{Kind: q.FormatKind, Size: q.FormatSize}) {
		return errors.New("invalid instant odds")
	}
	tag, err := executor(ctx, r.pool).Exec(ctx, `UPDATE poll_odds_policy op SET state='READY'
 FROM match_poll p JOIN esport_match m ON m.id=p.match_id
 WHERE op.poll_id=p.id AND p.id=$1 AND op.mode='INSTANT' AND op.state='FALLBACK'
 AND p.status='OPEN' AND p.telegram_message_id IS NULL AND p.telegram_poll_id IS NULL
 AND p.closes_at=m.scheduled_at AND p.closes_at>clock_timestamp() AND m.status='NOT_STARTED'
 AND m.series_kind=$2 AND m.series_size=$3 AND m.id=$4
 AND EXISTS (SELECT 1 FROM match_team t WHERE t.match_id=m.id AND t.position=1 AND t.team_id=p.first_team_id)
 AND EXISTS (SELECT 1 FROM match_team t WHERE t.match_id=m.id AND t.position=2 AND t.team_id=p.second_team_id)`, p.ID.Value, q.FormatKind, q.FormatSize, p.MatchID.Value)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errors.New("instant odds no longer eligible")
	}
	return NewPredictionRepository(r.pool).savePollOdds(ctx, p)
}

// FreeModelCheck returns database time before the network request so slow responses cannot extend freshness.
func (r *OddsRepository) FreeModelCheck(ctx context.Context, provider, model string, policy int) (time.Time, time.Time, error) {
	var now, checked time.Time
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT statement_timestamp(), COALESCE(
 (SELECT checked_at FROM free_model_check WHERE provider=$1 AND model=$2 AND policy=$3), 'epoch'::timestamptz)`, provider, model, policy).Scan(&now, &checked)
	return now, checked, err
}

func (r *OddsRepository) SaveFreeModelCheck(ctx context.Context, provider, model string, policy int, checked time.Time) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO free_model_check(provider,model,policy,checked_at) VALUES($1,$2,$3,$4)
 ON CONFLICT(provider,model,policy) DO UPDATE SET checked_at=excluded.checked_at`, provider, model, policy, checked)
	return err
}
