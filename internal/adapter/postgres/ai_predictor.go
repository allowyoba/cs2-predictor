package postgres

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

type AIPredictionRepository struct{ pool *pgxpool.Pool }

func NewAIPredictionRepository(pool *pgxpool.Pool) *AIPredictionRepository {
	return &AIPredictionRepository{pool: pool}
}

// A second attempt consumes the same shared provider budget as the first.
const aiRetryEligible = `a.attempts < 2 AND (a.status IN ('STALE','INTERRUPTED') OR (a.status='FAILED' AND a.error_code IN ('timeout','provider_error','incomplete_response','output_limit','choice_count','invalid_answer','save_error')))`

const aiOptedIn = `EXISTS(SELECT 1 FROM notification_preference n WHERE n.scope='chat' AND n.subject_id=p.chat_id AND n.kind='ai_participant' AND n.enabled)`

const aiCandidateFrom = `FROM esport_match m JOIN match_poll p ON p.match_id=m.id
 JOIN telegram_chat c ON c.id=p.chat_id
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1
 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2`

const aiDeliveredPoll = `p.status='OPEN' AND p.telegram_message_id>0 AND NOT p.telegram_message_missing`

const aiPollReady = aiDeliveredPoll + ` AND (NOT p.bot_managed_deadline OR p.closes_at=m.scheduled_at)`

const aiOpenPoll = `c.active AND ` + aiPollReady + `
 AND ((p.first_team_id=t1.team_id AND p.second_team_id=t2.team_id)
   OR (p.first_team_id=t2.team_id AND p.second_team_id=t1.team_id))
 AND ` + aiOptedIn

const aiCandidateEligible = aiOpenPoll + ` AND m.status='NOT_STARTED'
 AND (m.actual_started_at IS NULL OR m.actual_started_at>$1)
 AND m.scheduled_at>$1::timestamptz+interval '1 minute' AND m.scheduled_at<=$1::timestamptz+interval '15 minutes'
 AND p.closes_at>$1 AND NOT EXISTS (SELECT 1 FROM ai_prediction f WHERE f.match_id=m.id)`

// Limit the batch before catalog and account requests. BeginAttempt still reserves atomically.
const aiCapacity = `SELECT greatest(0, least(50-COALESCE(sum(attempts) FILTER(WHERE day=utc_day),0),
 900-COALESCE(sum(attempts),0))) FROM provider_request_budget
 CROSS JOIN (SELECT ($1::timestamptz AT TIME ZONE 'UTC')::date AS utc_day) clock
 WHERE provider='openrouter-ai' AND day>=date_trunc('month',utc_day)::date
 AND day<(date_trunc('month',utc_day)+interval '1 month')::date`

func (r *AIPredictionRepository) Candidates(ctx context.Context, now time.Time) ([]aipredictor.Candidate, error) {
	if _, err := executor(ctx, r.pool).Exec(ctx, `UPDATE ai_prediction_attempt SET status='INTERRUPTED',finished_at=$1,error_code='interrupted' WHERE status='REQUESTED' AND attempted_at<$1::timestamptz-interval '2 minutes'`, now); err != nil {
		return nil, err
	}
	rows, err := executor(ctx, r.pool).Query(ctx, `WITH eligible AS (
 SELECT m.id,m.scheduled_at,coalesce(bool_or(a.status='FAILED' AND a.error_code IN ('timeout','output_limit','incomplete_response','choice_count')),false) fast_retry,
 array_agg(DISTINCT p.points_mode::text ORDER BY p.points_mode::text) modes `+aiCandidateFrom+`
 LEFT JOIN ai_prediction_attempt a ON a.match_id=m.id
 WHERE `+aiCandidateEligible+` AND (a.match_id IS NULL OR (`+aiRetryEligible+` AND a.finished_at <= $1::timestamptz-interval '1 minute'))
 GROUP BY m.id,m.scheduled_at
 ), capacity AS (
 SELECT (`+aiCapacity+`) AS remaining,
 EXISTS(SELECT 1 FROM provider_retry_state WHERE provider='openrouter-ai' AND retry_after>$1) AS paused
 ), selected AS (
 SELECT id,scheduled_at,modes,fast_retry FROM eligible ORDER BY scheduled_at,id
 LIMIT (SELECT CASE WHEN paused THEN 0 ELSE least(8,remaining) END FROM capacity)
 ), observed AS (
 INSERT INTO ai_prediction_opportunity AS opportunity(match_id,first_eligible_at,first_selected_at,last_quota_denied_at)
 SELECT e.id,$1,CASE WHEN s.id IS NOT NULL THEN $1 END,CASE WHEN remaining=0 THEN $1 END
 FROM eligible e LEFT JOIN selected s USING(id) CROSS JOIN capacity
 ON CONFLICT(match_id) DO UPDATE SET first_selected_at=COALESCE(opportunity.first_selected_at,EXCLUDED.first_selected_at),
 last_quota_denied_at=COALESCE(EXCLUDED.last_quota_denied_at,opportunity.last_quota_denied_at)
 WHERE (opportunity.first_selected_at IS NULL AND EXCLUDED.first_selected_at IS NOT NULL)
 OR (EXCLUDED.last_quota_denied_at IS NOT NULL AND (opportunity.last_quota_denied_at IS NULL
 OR opportunity.last_quota_denied_at<=EXCLUDED.last_quota_denied_at-interval '1 minute'))
 )
 SELECT id,modes,fast_retry FROM selected ORDER BY scheduled_at,id`, now)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []aipredictor.Candidate
	for rows.Next() {
		var c aipredictor.Candidate
		if err := rows.Scan(&c.MatchID.Value, &c.Modes, &c.FastRetry); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}
func (r *AIPredictionRepository) BeginAttempt(ctx context.Context, id common.MatchID, now time.Time) (bool, error) {
	return r.beginAttempt(ctx, id, now, nil)
}

func (r *AIPredictionRepository) BeginAttemptForMatch(ctx context.Context, match competition.Match, now time.Time) (bool, error) {
	if match.ScheduledAt == nil || !match.ParticipantsKnown() {
		return false, nil
	}
	return r.beginAttempt(ctx, match.ID, now, &match)
}

func (r *AIPredictionRepository) beginAttempt(ctx context.Context, id common.MatchID, now time.Time, snapshot *competition.Match) (bool, error) {
	eligibility := aiCandidateEligible
	args := []any{now, id.Value}
	if snapshot != nil {
		eligibility += `
 AND m.scheduled_at=$3 AND m.series_kind=$4 AND m.series_size=$5
 AND ((t1.team_id=$6 AND t2.team_id=$7) OR (t1.team_id=$7 AND t2.team_id=$6))`
		args = append(args, snapshot.ScheduledAt, string(snapshot.Format.Kind), snapshot.Format.Size, snapshot.FirstTeam.ID.Value, snapshot.SecondTeam.ID.Value)
	}
	var claimed bool
	quotaUnavailable := errors.New("AI quota unavailable")
	err := RunInTx(ctx, r.pool, func(ctx context.Context) error {
		tag, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO ai_prediction_attempt AS a(match_id,attempted_at)
 SELECT $2::uuid,$1::timestamptz
 WHERE NOT EXISTS (SELECT 1 FROM provider_retry_state WHERE provider='openrouter-ai' AND retry_after>$1)
 AND EXISTS(SELECT 1 `+aiCandidateFrom+` WHERE m.id=$2 AND `+eligibility+`)
 ON CONFLICT(match_id) DO UPDATE SET attempted_at=EXCLUDED.attempted_at, status='REQUESTED',
 finished_at=NULL,error_code=NULL,attempts=a.attempts+1
 WHERE `+aiRetryEligible+` AND a.finished_at <= EXCLUDED.attempted_at-interval '1 minute'`, args...)
		if err != nil || tag.RowsAffected() == 0 {
			return err
		}
		reserved, err := NewOddsRepository(r.pool).ReserveRequest(ctx, "openrouter-ai", now, 900, 50)
		if err != nil {
			return err
		}
		if !reserved {
			return quotaUnavailable
		}
		claimed = true
		return nil
	})
	if errors.Is(err, quotaUnavailable) {
		_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO ai_prediction_opportunity(match_id,first_eligible_at,last_quota_denied_at)
 VALUES($1,$2,$2) ON CONFLICT(match_id) DO UPDATE SET last_quota_denied_at=EXCLUDED.last_quota_denied_at`, id.Value, now)
		return false, err
	}
	return claimed && err == nil, err
}

func (r *AIPredictionRepository) Save(ctx context.Context, in aipredictor.Input, a aipredictor.Answer, now time.Time) error {
	return RunInTx(ctx, r.pool, func(ctx context.Context) error { return r.save(ctx, in, a, now) })
}
func (r *AIPredictionRepository) save(ctx context.Context, in aipredictor.Input, a aipredictor.Answer, now time.Time) error {
	if err := a.Validate(in); err != nil {
		return err
	}
	if !in.AttemptedAt.IsZero() {
		var locked bool
		err := executor(ctx, r.pool).QueryRow(ctx, `
			SELECT true FROM ai_prediction_attempt
			WHERE match_id=$1 AND attempted_at=$2 AND status='REQUESTED' FOR UPDATE
		`, in.Match.ID.Value, in.AttemptedAt).Scan(&locked)
		if errors.Is(err, pgx.ErrNoRows) {
			return aipredictor.ErrStale
		}
		if err != nil {
			return err
		}
	}
	snapshot, err := json.Marshal(in)
	if err != nil {
		return err
	}
	answer, err := json.Marshal(a)
	if err != nil {
		return err
	}
	tag, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO ai_prediction(match_id,profile,model,first_team_id,second_team_id,first_score,second_score,series_kind,series_size,context,requested_at,predicted_at,confidence,reason,reason_en,answer)
 SELECT m.id,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$14,$15,$16,$17 FROM esport_match m
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 WHERE m.id=$1 AND m.status='NOT_STARTED' AND m.scheduled_at>$12 AND (m.actual_started_at IS NULL OR m.actual_started_at>$12)
 AND ((t1.team_id=$4 AND t2.team_id=$5) OR (t1.team_id=$5 AND t2.team_id=$4))
 AND m.series_kind=$8 AND m.series_size=$9
 AND m.scheduled_at=$13 AND $12>= $11
 AND ($18::boolean OR EXISTS(SELECT 1 FROM match_poll p JOIN telegram_chat c ON c.id=p.chat_id
 WHERE p.match_id=m.id AND p.closes_at>$12 AND `+aiOpenPoll+`))
 ON CONFLICT(match_id) DO NOTHING`, in.Match.ID.Value, in.Profile, aipredictor.Model, in.Match.FirstTeam.ID.Value, in.Match.SecondTeam.ID.Value, a.First, a.Second, string(in.Match.Format.Kind), in.Match.Format.Size, snapshot, in.ObservedAt, now, in.Match.ScheduledAt, a.Confidence, a.Reason, a.ReasonEN, answer, in.AttemptedAt.IsZero())
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := executor(ctx, r.pool).QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM ai_prediction WHERE match_id=$1)`, in.Match.ID.Value).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return aipredictor.ErrStale
		}
	}
	// Register before slower peers in the same batch can run past this poll's deadline.
	if !in.AttemptedAt.IsZero() {
		if err := r.enroll(ctx, now, in.Match.ID.Value); err != nil {
			return err
		}
	}
	return r.FinishAttempt(ctx, in.Match.ID, "SAVED", "", now)
}
func (r *AIPredictionRepository) FinishAttempt(ctx context.Context, id common.MatchID, status, code string, at time.Time) error {
	return r.finishAttempt(ctx, id, nil, status, code, at)
}
func (r *AIPredictionRepository) FinishAttemptForStart(ctx context.Context, id common.MatchID, startedAt time.Time, status, code string, at time.Time) error {
	return r.finishAttempt(ctx, id, &startedAt, status, code, at)
}
func (r *AIPredictionRepository) finishAttempt(ctx context.Context, id common.MatchID, startedAt *time.Time, status, code string, at time.Time) error {
	if status != "SAVED" && status != "FAILED" && status != "STALE" {
		return fmt.Errorf("invalid AI state")
	}
	_, err := executor(ctx, r.pool).Exec(ctx, `UPDATE ai_prediction_attempt SET status=$2,error_code=NULLIF($3,''),finished_at=$4 WHERE match_id=$1 AND status='REQUESTED' AND ($5::timestamptz IS NULL OR attempted_at=$5)`, id.Value, status, code, at, startedAt)
	return err
}
func (r *AIPredictionRepository) Enroll(ctx context.Context, now time.Time) error {
	return r.enroll(ctx, now, nil)
}
func (r *AIPredictionRepository) enroll(ctx context.Context, now time.Time, matchID any) error {
	_, err := executor(ctx, r.pool).Exec(ctx, `INSERT INTO ai_poll_entry(poll_id,match_id,enrolled_at)
 SELECT p.id,m.id,$1 FROM match_poll p JOIN esport_match m ON m.id=p.match_id JOIN ai_prediction f ON f.match_id=m.id
 JOIN telegram_chat c ON c.id=p.chat_id
 JOIN match_team t1 ON t1.match_id=m.id AND t1.position=1
 JOIN match_team t2 ON t2.match_id=m.id AND t2.position=2
 WHERE ($2::uuid IS NULL OR m.id=$2) AND c.active AND `+aiPollReady+` AND m.status='NOT_STARTED'
 AND p.closes_at>$1 AND m.scheduled_at>$1 AND (m.actual_started_at IS NULL OR m.actual_started_at>$1)
 AND f.predicted_at<p.closes_at AND p.first_team_id IS NOT NULL AND p.second_team_id IS NOT NULL
 AND `+aiTeamOrder+`<>0
 AND m.series_kind=f.series_kind AND m.series_size=f.series_size
 AND `+aiOptedIn+` AND EXISTS(SELECT 1 FROM poll_option o WHERE o.poll_id=p.id AND
 ((`+aiPublishedOrder+`=1 AND o.first_score=f.first_score AND o.second_score=f.second_score)
 OR (`+aiPublishedOrder+`=-1 AND o.first_score=f.second_score AND o.second_score=f.first_score)))
 ON CONFLICT(poll_id) DO NOTHING`, now, matchID)
	return err
}

// Keep only a complete set from the current series revision known before the forecast.
const dotaHistoryGames = `COALESCE((
 SELECT jsonb_agg(jsonb_strip_nulls(jsonb_build_object('position',d.position,
   'winner_team_id',d.winner_team_id,'duration_seconds',d.duration_seconds)) ORDER BY d.position)
 FROM (SELECT * FROM match_result_observation WHERE match_id=mm.id ORDER BY revision DESC LIMIT 1) o
 CROSS JOIN LATERAL (
   SELECT DISTINCT ON (position) position,external_id,winner_team_id,duration_seconds
   FROM match_game_observation WHERE match_id=o.match_id AND result_revision=o.revision AND observed_at<$3
   ORDER BY position,revision DESC
 ) d
 WHERE o.observed_at<$3 AND (o.event_id,o.game_id,o.first_team_id,o.second_team_id,o.series_kind,o.series_size,o.first_score,o.second_score)
   =(mm.event_id,g.id,ma.team_id,mb.team_id,mm.series_kind,mm.series_size,mm.first_score,mm.second_score)
 HAVING min(d.position)=1 AND max(d.position)=count(*) AND count(DISTINCT d.external_id)=count(*)
 AND count(*)=mm.first_score+mm.second_score
 AND count(*) FILTER(WHERE d.winner_team_id=ma.team_id)=mm.first_score
 AND count(*) FILTER(WHERE d.winner_team_id=mb.team_id)=mm.second_score
),'[]'::jsonb)`

// Both history samples use the same event discipline and forecast cutoff.
const aiPastResult = `mm.id<>$4 AND mm.status='FINISHED' AND mm.first_score IS NOT NULL AND mm.second_score IS NOT NULL
 AND mm.result_observed_at<$3 AND mm.updated_at<$3 AND (mm.finished_at IS NULL OR mm.finished_at<$3)
 AND COALESCE(mm.actual_started_at,mm.scheduled_at)<$3
 AND e.game_id=(SELECT game_id FROM tournament_event WHERE id=$5)
 AND ` + finalSeriesScoreSQL

func (r *AIPredictionRepository) Context(ctx context.Context, m competition.Match, now time.Time) (json.RawMessage, error) {
	// Public match history is bounded independently for each side and H2H.
	rows, err := executor(ctx, r.pool).Query(ctx, `SELECT DISTINCT h.id,h.played_at,h.event_name,h.first_name,h.second_name,h.first_score,h.second_score,h.series_kind,h.series_size,h.map_scores,h.first_team_id,h.second_team_id FROM (
 SELECT hist.* FROM (VALUES ($1::uuid,NULL::uuid),($2::uuid,NULL::uuid),($1::uuid,$2::uuid)) sides(team_id,opponent_id)
 CROSS JOIN LATERAL (SELECT mm.id,COALESCE(mm.actual_started_at,mm.scheduled_at) played_at,e.name event_name,
 a.name first_name,b.name second_name,mm.first_score,mm.second_score,mm.series_kind,mm.series_size,ma.team_id first_team_id,mb.team_id second_team_id,
 CASE WHEN g.code='DOTA2' THEN `+dotaHistoryGames+` ELSE (SELECT COALESCE(jsonb_agg(to_jsonb(ms)-'match_id' ORDER BY ms.position),'[]'::jsonb) FROM match_map_score ms WHERE ms.match_id=mm.id AND g.code='CS2' AND ms.observed_at<$3) END map_scores
 FROM esport_match mm JOIN match_team ma ON ma.match_id=mm.id AND ma.position=1 JOIN match_team mb ON mb.match_id=mm.id AND mb.position=2
 JOIN team a ON a.id=ma.team_id JOIN team b ON b.id=mb.team_id JOIN tournament_event e ON e.id=mm.event_id JOIN game g ON g.id=e.game_id
 WHERE `+aiPastResult+`
 AND (ma.team_id=sides.team_id OR mb.team_id=sides.team_id)
 AND (sides.opponent_id IS NULL OR ma.team_id=sides.opponent_id OR mb.team_id=sides.opponent_id)
 ORDER BY COALESCE(mm.actual_started_at,mm.scheduled_at) DESC,mm.id LIMIT 15) hist
 ) h ORDER BY h.played_at DESC,h.id`, m.FirstTeam.ID.Value, m.SecondTeam.ID.Value, now, m.ID.Value, m.EventID.Value)
	if err != nil {
		return nil, err
	}
	history := []map[string]any{}
	for rows.Next() {
		var id string
		var played time.Time
		var event, first, second, kind, firstID, secondID string
		var maps json.RawMessage
		var fs, ss, size int
		if err := rows.Scan(&id, &played, &event, &first, &second, &fs, &ss, &kind, &size, &maps, &firstID, &secondID); err != nil {
			rows.Close()
			return nil, err
		}
		history = append(history, map[string]any{"match_id": id, "first_team_id": firstID, "second_team_id": secondID, "maps": maps, "played_at": played, "event": event, "first": first, "second": second, "score": competition.MatchScore{First: fs, Second: ss}, "format": competition.SeriesFormat{Kind: competition.SeriesKind(kind), Size: size}})
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	event, err := NewCompetitionRepository(r.pool).FindEvent(ctx, m.EventID)
	if err != nil {
		return nil, err
	}
	rankings, err := r.contextRankings(ctx, m, event, now)
	if err != nil {
		return nil, err
	}
	facts, err := NewCompetitionRepository(r.pool).matchFactsAt(ctx, &m, &now)
	if err != nil {
		return nil, err
	}
	var scores []string
	for _, score := range m.Format.PossibleScores() {
		scores = append(scores, score.String())
	}
	var supplemental json.RawMessage
	err = executor(ctx, r.pool).QueryRow(ctx, `SELECT jsonb_build_object(
 'cached_form',COALESCE((SELECT jsonb_agg(to_jsonb(f)) FROM team_form f WHERE f.team_id IN ($1,$2) AND f.fetched_at<=$3),'[]'::jsonb),
 'cached_h2h',COALESCE((SELECT jsonb_agg(to_jsonb(h)) FROM head_to_head h WHERE h.team_a_id IN ($1,$2) AND h.team_b_id IN ($1,$2) AND h.fetched_at<=$3),'[]'::jsonb),
 'odds_snapshots',COALESCE((SELECT jsonb_agg(o ORDER BY o.observed_at DESC,o.bookmaker,o.fixture_id) FROM (
 SELECT DISTINCT s.bookmaker,s.fixture_id,$1::uuid first_team_id,$2::uuid second_team_id,s.observed_at,line.prices
 FROM poll_odds_snapshot s JOIN match_poll p ON p.id=s.poll_id
 CROSS JOIN LATERAL (
   SELECT jsonb_agg(jsonb_build_object('first',v.a,'second',v.b,'decimal_odds',v.price_cents/100.0)
     ORDER BY v.a DESC,v.b) prices
   FROM (SELECT CASE WHEN p.first_team_id=$1 THEN po.first_score ELSE po.second_score END a,
                CASE WHEN p.first_team_id=$1 THEN po.second_score ELSE po.first_score END b,r.price_cents
         FROM poll_option_odds r JOIN poll_option po USING(poll_id,option_index) WHERE r.poll_id=p.id) v
   HAVING count(*)=cardinality($8::text[]) AND bool_and((v.a::text||':'||v.b::text)=ANY($8))
 ) line
 WHERE p.match_id=$4 AND p.status='OPEN' AND p.telegram_message_id>0 AND NOT p.telegram_message_missing
 AND p.closes_at=$5 AND p.closes_at>$3 AND s.format_kind=$6 AND s.format_size=$7
 AND ((p.first_team_id=$1 AND p.second_team_id=$2) OR (p.first_team_id=$2 AND p.second_team_id=$1))
 AND s.observed_at<=$3 AND CASE WHEN s.bookmaker LIKE $9 THEN s.fixture_id=p.match_id::text AND s.trained_before<=s.observed_at ELSE s.observed_at>=$10 END
 ORDER BY s.observed_at DESC,s.bookmaker,s.fixture_id,line.prices LIMIT 3) o),'[]'::jsonb))`,
		m.FirstTeam.ID.Value, m.SecondTeam.ID.Value, now, m.ID.Value, m.ScheduledAt, string(m.Format.Kind), m.Format.Size, scores,
		prediction.InternalOddsSourcePrefix+"%", now.Add(-prediction.MarketMaxAge)).Scan(&supplemental)
	if err != nil {
		return nil, err
	}
	assessments, err := r.previousAssessments(ctx, m, now)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"previous_ai_assessments": assessments, "ai_history_limit_per_team": 5, "ai_history_days": 90, "cached_context": supplemental, "observed_at": now, "sources": []string{"local PandaScore match history", "cached published rankings"}, "recent_matches": history, "rankings": rankings, "event_record": facts, "history_limit_per_team": 15, "missing_when_empty": []string{"rankings", "history", "bookmaker odds"}})
}

func (r *AIPredictionRepository) previousAssessments(ctx context.Context, m competition.Match, now time.Time) (json.RawMessage, error) {
	var history json.RawMessage
	err := executor(ctx, r.pool).QueryRow(ctx, `SELECT jsonb_agg(jsonb_build_object('team_id',s.team_id,'matches',h.matches))
 FROM (VALUES ($1::uuid),($2::uuid)) s(team_id)
 CROSS JOIN LATERAL (
  SELECT COALESCE(jsonb_agg(x.payload ORDER BY x.played_at DESC,x.id),'[]'::jsonb) matches FROM (
   SELECT mm.id,COALESCE(mm.actual_started_at,mm.scheduled_at) played_at,
    jsonb_build_object('match_id',mm.id,'played_at',COALESCE(mm.actual_started_at,mm.scheduled_at),
     'first_team_id',f.first_team_id,'second_team_id',f.second_team_id,
     'first',a.name,'second',b.name,'predicted_score',jsonb_build_object('first',f.first_score,'second',f.second_score),
     'actual_score',jsonb_build_object('first',CASE WHEN `+aiTeamOrder+`=1 THEN mm.first_score ELSE mm.second_score END,
      'second',CASE WHEN `+aiTeamOrder+`=1 THEN mm.second_score ELSE mm.first_score END),
     'confidence',f.confidence,'reason',left(f.reason,240),
     'model',f.model,'profile',f.profile,'predicted_at',f.predicted_at) payload
   FROM ai_prediction f JOIN esport_match mm ON mm.id=f.match_id
   JOIN match_team t1 ON t1.match_id=mm.id AND t1.position=1 JOIN match_team t2 ON t2.match_id=mm.id AND t2.position=2
   JOIN team a ON a.id=f.first_team_id JOIN team b ON b.id=f.second_team_id
   JOIN tournament_event e ON e.id=mm.event_id
   WHERE `+aiPastResult+` AND (f.first_team_id=s.team_id OR f.second_team_id=s.team_id)
    AND mm.series_kind=f.series_kind AND mm.series_size=f.series_size
    AND `+aiTeamOrder+`<>0
    AND COALESCE(mm.actual_started_at,mm.scheduled_at)>=$3::timestamptz-interval '90 days'
    AND f.predicted_at<COALESCE(mm.actual_started_at,mm.scheduled_at)
   ORDER BY COALESCE(mm.actual_started_at,mm.scheduled_at) DESC,mm.id LIMIT 5
  ) x
 ) h`, m.FirstTeam.ID.Value, m.SecondTeam.ID.Value, now, m.ID.Value, m.EventID.Value).Scan(&history)
	return history, err
}

func (r *AIPredictionRepository) contextRankings(ctx context.Context, m competition.Match, event *competition.Event, now time.Time) ([]enrichment.TeamRanking, error) {
	rankings := []enrichment.TeamRanking{}
	if event == nil {
		return rankings, nil
	}
	return NewEnrichmentRepository(r.pool).matchRankings(ctx, m.FirstTeam.ID, m.SecondTeam.ID, event.Game, &now)
}
