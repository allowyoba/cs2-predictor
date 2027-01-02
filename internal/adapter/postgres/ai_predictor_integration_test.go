//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestVirtualParticipantCumulativeCommonMatches(t *testing.T) {
	for _, mode := range []competition.PointsMode{competition.PointsCurrent, competition.PointsSeries} {
		t.Run(string(mode), func(t *testing.T) { checkVirtualParticipant(t, mode) })
	}
}

func checkVirtualParticipant(t *testing.T, mode competition.PointsMode) {
	t.Helper()
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	messages := pg.NewPollMessageRepository(pool)
	polls.OnSaved = messages.PollSaved
	ai := pg.NewAIPredictionRepository(pool)
	stats := pg.NewScoringRepository(pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	start := now.Add(10 * time.Minute)
	chatID := common.ChatID{Value: -901}
	user := common.UserID{Value: 901}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "AI test", PointsMode: mode, Locale: common.LocaleRU, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "AI event", ExternalID: "ai-event", Provider: "PANDASCORE", Status: competition.EventRunning}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	first := &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "ai-a"}
	second := &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "ai-b"}
	for _, kind := range []common.ChatNotificationKind{common.ChatPollMedia, common.ChatWidgetMotion, common.ChatNotifyStreams, common.ChatPinPolls} {
		if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(kind), true); err != nil {
			t.Fatal(err)
		}
	}
	var matches []competition.Match
	var savedPolls []prediction.Poll
	for i := range 4 {
		m := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: common.NewMatchID().Value.String(), Format: format, Status: competition.MatchNotStarted, ScheduledAt: &start, FirstTeam: first, SecondTeam: second, Streams: []competition.Stream{{URL: "https://twitch.tv/test", Language: "en", Official: true}}}
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
		message := int64(i + 1)
		p := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: m.ID, FirstTeamID: first.ID, SecondTeamID: second.ID, Status: prediction.PollOpen, ClosesAt: start, TelegramMessageID: &message}
		for j, score := range format.PossibleScores() {
			p.Options = append(p.Options, prediction.Option{Index: j, Score: score})
		}
		stored, err := polls.SavePoll(ctx, p)
		if err != nil || stored.PointsMode != mode {
			t.Fatalf("mode not saved: %v", err)
		}
		p = stored
		matches = append(matches, m)
		savedPolls = append(savedPolls, p)
	}
	settings, err := chats.Find(ctx, chatID)
	if err != nil || settings == nil {
		t.Fatal("missing chat")
	}
	settings.PointsMode = competition.PointsExact
	if _, err := chats.Save(ctx, *settings); err != nil {
		t.Fatal(err)
	}
	var pins int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event WHERE event_type='telegram.poll-pin'`).Scan(&pins); err != nil || pins != 4 {
		t.Fatalf("pin queue %d %v", pins, err)
	}
	pin, err := messages.PollMessage(ctx, savedPolls[0].ID, common.PollMessagePin, now)
	if err != nil || pin == nil {
		t.Fatalf("pin state unavailable: %v", err)
	}
	if err := messages.MarkPollMessageDelivered(ctx, *pin, common.PollMessagePin, pin.ReplyID); err != nil {
		t.Fatal(err)
	}
	gif, err := messages.PollMessage(ctx, savedPolls[0].ID, common.PollMessageGIF, now)
	if err != nil || gif != nil {
		t.Fatalf("separate GIF must not be queued: %+v %v", gif, err)
	}
	candidates, err := ai.Candidates(ctx, now)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("default must be off: %v %v", candidates, err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatAIParticipant), true); err != nil {
		t.Fatal(err)
	}
	candidates, err = ai.Candidates(ctx, now)
	if err != nil || len(candidates) != 4 {
		t.Fatalf("candidates: %v %v", candidates, err)
	}
	for _, candidate := range candidates {
		if len(candidate.Modes) != 1 || candidate.Modes[0] != mode {
			t.Fatalf("missing poll scoring mode %v", candidate.Modes)
		}
	}
	var observed, selected int
	if err := pool.QueryRow(ctx, "SELECT count(*),count(first_selected_at) FROM ai_prediction_opportunity").Scan(&observed, &selected); err != nil || observed != 4 || selected != 4 {
		t.Fatalf("eligible=%d selected=%d error=%v", observed, selected, err)
	}

	if _, err := pool.Exec(ctx, "UPDATE match_poll SET first_team_id=NULL, second_team_id=NULL WHERE id=$1", savedPolls[3].ID.Value); err != nil {
		t.Fatal(err)
	}
	if current, err := ai.Candidates(ctx, now); err != nil || len(current) != 3 {
		t.Fatalf("expected three candidates with current teams: %v %v", current, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET first_team_id=$2, second_team_id=$3 WHERE id=$1", savedPolls[3].ID.Value, first.ID.Value, second.ID.Value); err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct{ daily, monthly, want int }{{49, 49, 1}, {50, 50, 0}, {0, 898, 2}, {0, 900, 0}} {
		day := now.Format("2006-01-02")
		if _, err := pool.Exec(ctx, `INSERT INTO provider_request_budget(provider,day,attempts) VALUES('openrouter-ai',$1::date,$2),
 ('openrouter-ai',CASE WHEN extract(day from $1::date)=1 THEN $1::date+1 ELSE $1::date-1 END,$3)`, day, tc.daily, tc.monthly-tc.daily); err != nil {
			t.Fatal(err)
		}
		batch, err := ai.Candidates(ctx, now)
		if err != nil || len(batch) != tc.want {
			t.Fatalf("capacity %+v returned %d: %v", tc, len(batch), err)
		}
		for i, item := range batch {
			if item.MatchID != candidates[i].MatchID {
				t.Fatal("capacity changed priority")
			}
		}
		if tc.want == 0 {
			var denied int
			if err := pool.QueryRow(ctx, "SELECT count(*) FROM ai_prediction_opportunity WHERE last_quota_denied_at=$1 AND first_selected_at IS NOT NULL", now).Scan(&denied); err != nil || denied != 4 {
				t.Fatal("quota denial not recorded", err)
			}
		}
		if _, err := pool.Exec(ctx, "DELETE FROM provider_request_budget WHERE provider='openrouter-ai'"); err != nil {
			t.Fatal(err)
		}
	}
	rollbackCooldown := errors.New("cooldown fixture")
	if err := pg.RunInTx(ctx, pool, func(tx context.Context) error {
		until := now.Add(3 * time.Minute)
		if err := pg.NewOddsRepository(pool).DeferProvider(tx, "openrouter-ai", until); err != nil {
			return err
		}
		if batch, err := ai.Candidates(tx, now); err != nil || len(batch) != 0 {
			return fmt.Errorf("preflight during cooldown: %v", err)
		}
		if batch, err := ai.Candidates(tx, until); err != nil || len(batch) != 4 {
			return fmt.Errorf("preflight at reset: %v", err)
		}
		if ok, err := ai.BeginAttempt(tx, matches[0].ID, now); err != nil || ok {
			return fmt.Errorf("claim during cooldown: %v", err)
		}
		if ok, err := ai.BeginAttempt(tx, matches[0].ID, until); err != nil || !ok {
			return fmt.Errorf("claim at reset: %v", err)
		}
		return rollbackCooldown
	}); !errors.Is(err, rollbackCooldown) {
		t.Fatal(err)
	}

	for _, code := range []string{"invalid_answer", "save_error", "provider_rejected", "timeout", "output_limit", "choice_count", "incomplete_response", "content_filtered"} {
		rollback := errors.New("retry fixture")
		err := pg.RunInTx(ctx, pool, func(tx context.Context) error {
			id := matches[3].ID
			if ok, err := ai.BeginAttempt(tx, id, now); err != nil || !ok {
				return fmt.Errorf("initial %s: %v", code, err)
			}
			if err := ai.FinishAttempt(tx, id, "FAILED", code, now); err != nil {
				return err
			}
			retry := code != "provider_rejected" && code != "content_filtered"
			batch, err := ai.Candidates(tx, now.Add(time.Minute))
			if err != nil {
				return err
			}
			found := false
			for _, candidate := range batch {
				if candidate.MatchID == id {
					found = true
					if candidate.FastRetry != (code == "timeout" || code == "output_limit" || code == "incomplete_response" || code == "choice_count") {
						return fmt.Errorf("incorrect retry profile for %s", code)
					}
				} else if candidate.FastRetry {
					return errors.New("profile leaked to other match")
				}
			}
			if found != retry {
				return fmt.Errorf("incorrect retry selection for %s", code)
			}
			if ok, err := ai.BeginAttempt(tx, id, now.Add(time.Minute)); err != nil || ok != retry {
				return fmt.Errorf("retry %s: %v %v", code, ok, err)
			}
			return rollback
		})
		if !errors.Is(err, rollback) {
			t.Fatal(err)
		}
	}
	for attempt := range 4 {
		ok, err := ai.BeginAttempt(ctx, matches[3].ID, now.Add(time.Duration(attempt)*3*time.Minute))
		if err != nil || ok != (attempt == 0) {
			t.Fatalf("single attempt %d: %v %v", attempt, ok, err)
		}
	}

	failedAt := now.Add(10 * time.Second)
	if err := ai.FinishAttempt(ctx, matches[3].ID, "FAILED", "timeout", failedAt); err != nil {
		t.Fatal(err)
	}
	if claimed, err := ai.BeginAttempt(ctx, matches[3].ID, failedAt.Add(30*time.Second)); err != nil || claimed {
		t.Fatalf("retry before cooldown: %v %v", claimed, err)
	}
	retryAt := failedAt.Add(time.Minute)
	if claimed, err := ai.BeginAttempt(ctx, matches[3].ID, retryAt); err != nil || !claimed {
		t.Fatalf("retry after cooldown: %v %v", claimed, err)
	}
	if err := ai.FinishAttempt(ctx, matches[3].ID, "FAILED", "timeout", retryAt); err != nil {
		t.Fatal(err)
	}
	if claimed, err := ai.BeginAttempt(ctx, matches[3].ID, retryAt.Add(time.Minute)); err != nil || claimed {
		t.Fatalf("third attempt: %v %v", claimed, err)
	}

	var claims atomic.Int32
	var claimers sync.WaitGroup
	for range 8 {
		claimers.Go(func() {
			ok, err := pg.NewAIPredictionRepository(pool).BeginAttempt(ctx, matches[0].ID, now)
			if err != nil {
				t.Error(err)
			}
			if ok {
				claims.Add(1)
			}
		})
	}
	claimers.Wait()
	if claims.Load() != 1 {
		t.Fatalf("concurrent AI claims: %d", claims.Load())
	}
	rollbackAttemptFixture := errors.New("rollback attempt fixture")
	err = pg.RunInTx(ctx, pool, func(txCtx context.Context) error {
		m := matches[2]
		poll := savedPolls[2]
		poll.Status = prediction.PollClosed
		if _, err := polls.SavePoll(txCtx, poll); err != nil {
			return err
		}
		if ok, err := ai.BeginAttempt(txCtx, m.ID, now); err != nil || ok {
			return fmt.Errorf("closed poll claimed after candidate selection: claimed=%v, error=%v", ok, err)
		}
		poll.Status = prediction.PollOpen
		if _, err := polls.SavePoll(txCtx, poll); err != nil {
			return err
		}
		rescheduled := m
		newStart := m.ScheduledAt.Add(time.Minute)
		rescheduled.ScheduledAt = &newStart
		if _, err := catalog.SaveMatch(txCtx, rescheduled); err != nil {
			return err
		}
		if ok, err := ai.BeginAttemptForMatch(txCtx, m, now); err != nil || ok {
			return fmt.Errorf("outdated match snapshot claimed: claimed=%v, error=%v", ok, err)
		}
		if _, err := catalog.SaveMatch(txCtx, m); err != nil {
			return err
		}
		if ok, err := ai.BeginAttemptForMatch(txCtx, m, now); err != nil || !ok {
			return fmt.Errorf("initial attempt: claimed=%v, error=%v", ok, err)
		}
		if _, err := ai.Candidates(txCtx, now.Add(3*time.Minute)); err != nil {
			return err
		}
		retryAt := now.Add(4 * time.Minute)
		if ok, err := ai.BeginAttempt(txCtx, m.ID, retryAt); err != nil || !ok {
			return fmt.Errorf("replacement attempt: claimed=%v, error=%v", ok, err)
		}
		answer := aipredictor.Answer{First: 2, Second: 1, Reason: "fixture", Facts: []string{}, Missing: []string{}}
		input := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: now, AttemptedAt: now, Match: m, Event: event, Allowed: format.PossibleScores(), Context: []byte(`{}`)}
		if err := ai.Save(txCtx, input, answer, retryAt.Add(time.Second)); !errors.Is(err, aipredictor.ErrStale) {
			return fmt.Errorf("expired attempt saved a forecast: %v", err)
		}
		if err := ai.FinishAttemptForStart(txCtx, m.ID, now, "FAILED", "timeout", retryAt.Add(time.Second)); err != nil {
			return err
		}
		m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
		if _, err := catalog.SaveMatch(txCtx, m); err != nil {
			return err
		}
		input.AttemptedAt = retryAt
		poll.Status = prediction.PollClosed
		if _, err := polls.SavePoll(txCtx, poll); err != nil {
			return err
		}
		if err := ai.Save(txCtx, input, answer, retryAt.Add(time.Second)); !errors.Is(err, aipredictor.ErrStale) {
			return fmt.Errorf("forecast accepted after poll closure: %v", err)
		}
		poll.Status = prediction.PollOpen
		if _, err := polls.SavePoll(txCtx, poll); err != nil {
			return err
		}
		if err := ai.Save(txCtx, input, answer, retryAt.Add(time.Second)); err != nil {
			return fmt.Errorf("current attempt could not save after team reordering: %w", err)
		}
		poll.Status = prediction.PollClosed
		if _, err := polls.SavePoll(txCtx, poll); err != nil {
			return err
		}
		if forecast, err := stats.AIForecast(txCtx, poll.ID); err != nil || forecast == nil {
			return fmt.Errorf("missing immediate enrollment: %v", err)
		}
		return rollbackAttemptFixture
	})
	if !errors.Is(err, rollbackAttemptFixture) {
		t.Fatalf("check stale AI attempt: %v", err)
	}

	late := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: now, Match: matches[2], Event: event, Allowed: format.PossibleScores(), Context: []byte(`{}`)}
	if err := ai.Save(ctx, late, aipredictor.Answer{First: 2, Reason: "late", Facts: []string{}, Missing: []string{}}, start.Add(time.Second)); !errors.Is(err, aipredictor.ErrStale) {
		t.Fatal(err)
	}
	for i, m := range matches {
		if i == 2 {
			continue
		} // Human-only match must not contribute to ±AI.
		in := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: now, Match: m, Event: event, Allowed: format.PossibleScores(), Context: []byte(`{}`)}
		answer := aipredictor.Answer{First: 2, Second: 1, Reason: "ranking and form", Facts: []string{}, Missing: []string{}}
		if err := ai.Save(ctx, in, answer, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		answer.First = 0
		answer.Second = 2
		if err := ai.Save(ctx, in, answer, now.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ai.Context(ctx, matches[0], now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET actual_started_at=$2 WHERE id=$1", matches[0].ID.Value, now.Add(2*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := ai.Enroll(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	var earlyEntry bool
	if err := pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM ai_poll_entry WHERE poll_id=$1)", savedPolls[0].ID.Value).Scan(&earlyEntry); err != nil || earlyEntry {
		t.Fatalf("forecast enrolled after actual start: %v %v", earlyEntry, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET actual_started_at=NULL WHERE id=$1", matches[0].ID.Value); err != nil {
		t.Fatal(err)
	}
	if err := ai.Enroll(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if f, err := stats.AIForecast(ctx, savedPolls[0].ID); err != nil || f != nil {
		t.Fatalf("open forecast leaked: %+v %v", f, err)
	}
	closed := savedPolls[0]
	closed.Status = prediction.PollClosed
	polls.OnSaved = func(ctx context.Context, p prediction.Poll) error {
		if err := messages.PollSaved(ctx, p); err != nil {
			return err
		}
		return errors.New("rollback")
	}
	if _, err := polls.SavePoll(ctx, closed); err == nil {
		t.Fatal("expected rollback")
	}
	polls.OnSaved = messages.PollSaved
	var reveals int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event WHERE event_type='telegram.ai-forecast'`).Scan(&reveals); err != nil || reveals != 0 {
		t.Fatalf("outbox escaped rollback: %d %v", reveals, err)
	}
	if persisted, err := polls.FindPoll(ctx, closed.ID); err != nil || persisted.Status != prediction.PollOpen {
		t.Fatalf("closure escaped rollback: %+v %v", persisted, err)
	}
	if _, err := polls.SavePoll(ctx, closed); err != nil {
		t.Fatal(err)
	}
	_, err = messages.PollMessage(ctx, closed.ID, common.PollMessageStream, now)
	var deferred *common.DeferredError
	if !errors.As(err, &deferred) || !deferred.Until.Equal(start) {
		t.Fatalf("early closure must defer stream to kickoff: %v", err)
	}
	stream, err := messages.PollMessage(ctx, closed.ID, common.PollMessageStream, start.Add(time.Minute))
	if err != nil || stream == nil || stream.StreamURL != "https://twitch.tv/test" {
		t.Fatalf("closure stream reply: %+v %v", stream, err)
	}
	if err := messages.MarkPollMessageDelivered(ctx, *stream, common.PollMessageStream, 778); err != nil {
		t.Fatal(err)
	}
	if _, err := polls.SavePoll(ctx, closed); err != nil {
		t.Fatal(err)
	}
	persisted, err := polls.FindPoll(ctx, closed.ID)
	if err != nil || persisted.StreamURL != "https://twitch.tv/test" {
		t.Fatalf("stream marker lost on save: %+v %v", persisted, err)
	}
	service := scoring.NewService(polls, stats, common.FixedClock(start.Add(time.Hour)))
	for i := range matches {
		p := savedPolls[i]
		if i < 3 {
			choice := 0
			if i == 1 {
				choice = 3
			} // Original team B wins 0:2.
			if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: user, DisplayName: "Human", OptionIndex: choice, VotedAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		p.Status = prediction.PollClosed
		if stored, err := polls.SavePoll(ctx, p); err != nil || stored.PointsMode != mode {
			t.Fatalf("closure changed points mode: %v", err)
		}
		m := matches[i]
		m.Status = competition.MatchFinished
		m.Score = &competition.MatchScore{First: 2, Second: 0}
		if i == 1 {
			m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
		}
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Settle(ctx, event, m, p); err != nil {
			t.Fatal(err)
		}
		matches[i] = m
	}
	if _, err := polls.SavePoll(ctx, closed); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event WHERE event_type='telegram.ai-forecast'`).Scan(&reveals); err != nil || reveals != 0 {
		t.Fatalf("separate AI reveal queued: %d %v", reveals, err)
	}
	if stream, err := messages.PollMessage(ctx, savedPolls[1].ID, common.PollMessageStream, start.Add(time.Minute)); err != nil || stream != nil {
		t.Fatalf("finished match must not announce stream: %v %v", stream, err)
	}
	if err := messages.QueueUnpin(ctx, chatID.Value, closed.TelegramMessageID); err != nil {
		t.Fatal(err)
	}
	if err := messages.QueueUnpin(ctx, chatID.Value, closed.TelegramMessageID); err != nil {
		t.Fatal(err)
	}
	var unpins int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event WHERE event_type='telegram.poll-unpin'`).Scan(&unpins); err != nil || unpins != 1 {
		t.Fatalf("unpin must be idempotent %d %v", unpins, err)
	}
	// SaveMatch leaves finished_at empty, including for historical results.
	contextJSON, err := ai.Context(ctx, matches[0], start.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var contextData struct {
		History []struct {
			ID string `json:"match_id"`
		} `json:"recent_matches"`
		AIHistory []struct {
			Matches []json.RawMessage `json:"matches"`
		} `json:"previous_ai_assessments"`
	}
	if err := json.Unmarshal(contextJSON, &contextData); err != nil || len(contextData.History) != 3 {
		t.Fatalf("historical context count=%d err=%v", len(contextData.History), err)
	}
	for _, item := range contextData.History {
		if item.ID == "" || item.ID == matches[0].ID.Value.String() {
			t.Fatal("forecast target in history")
		}
	}
	if len(contextData.AIHistory) != 2 || len(contextData.AIHistory[0].Matches) != 2 || len(contextData.AIHistory[1].Matches) != 2 {
		t.Fatalf("settled assessments must exclude the current and human-only matches: %s", contextJSON)
	}

	for _, raw := range contextData.AIHistory[0].Matches {
		var previous struct {
			ID        string                 `json:"match_id"`
			Predicted competition.MatchScore `json:"predicted_score"`
			Actual    competition.MatchScore `json:"actual_score"`
		}
		if err := json.Unmarshal(raw, &previous); err != nil {
			t.Fatal(err)
		}
		if previous.ID == matches[1].ID.Value.String() && (previous.Predicted.First != 2 || previous.Predicted.Second != 1 || previous.Actual.First != 0 || previous.Actual.Second != 2) {
			t.Fatalf("assessment scores lost original team order: %s", raw)
		}
	}
	quality, err := stats.AIQuality(ctx, user, scoring.AllTime())
	if err != nil || len(quality.Groups) != 1 || quality.Groups[0].Predictions != 2 {
		t.Fatalf("quality must count unique shared matches: %+v %v", quality, err)
	}
	if _, err := pool.Exec(ctx, `
		WITH replacement AS (
			INSERT INTO team(id,game_id,provider_id,external_id,name)
			SELECT gen_random_uuid(),game_id,provider_id,'ai-replaced-opponent','Old opponent' FROM team WHERE id=$2
			RETURNING id
		)
		UPDATE match_poll SET second_team_id=(SELECT id FROM replacement) WHERE id=$1
	`, savedPolls[0].ID.Value, first.ID.Value); err != nil {
		t.Fatal(err)
	}
	quality, err = stats.AIQuality(ctx, user, scoring.AllTime())
	if err != nil || len(quality.Groups) != 1 || quality.Groups[0].Predictions != 1 {
		t.Fatalf("quality included a vote for a different pair of opponents: %+v %v", quality, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET second_team_id=$2 WHERE id=$1", savedPolls[0].ID.Value, second.ID.Value); err != nil {
		t.Fatal(err)
	}
	t.Run("verified replacement in reversed match", func(t *testing.T) {
		id := savedPolls[1].ID
		setTeam := func(external string) {
			t.Helper()
			tag, err := pool.Exec(ctx, `UPDATE match_team SET team_id=(
				SELECT id FROM team WHERE external_id=$2 AND (provider_id,game_id)=(SELECT provider_id,game_id FROM team WHERE id=$3)
			) WHERE match_id=$1 AND position=2`, matches[1].ID.Value, external, first.ID.Value)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("alias regression fixture: %v", err)
			}
		}
		setTeam("ai-replaced-opponent")
		defer setTeam(first.ExternalID)
		if got, err := stats.AIForecast(ctx, id); err != nil || got != nil {
			t.Fatalf("unverified alias regression: %v", err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO verified_provider_team_alias(provider_id,game_id,external_id,canonical_external_id)
			SELECT provider_id,game_id,'ai-replaced-opponent',external_id FROM team WHERE id=$1`, first.ID.Value); err != nil {
			t.Fatal(err)
		}
		defer func() {
			if _, err := pool.Exec(ctx, "DELETE FROM verified_provider_team_alias WHERE external_id='ai-replaced-opponent'"); err != nil {
				t.Error(err)
			}
		}()
		if states, err := stats.AIStates(ctx, user, []common.PollID{id}); err != nil || states[id].Status != "SAVED" {
			t.Fatalf("verified alias regression in AI status: %v", err)
		}
		if got, err := stats.AIComparisons(ctx, chatID, scoring.AllTime()); err != nil || got.Summary.Predictions != 3 || got.Users[user] == nil || got.Users[user].Common != 2 {
			t.Fatalf("verified alias regression in standings: %v", err)
		}
		if got, err := stats.AIForecast(ctx, id); err != nil || got == nil || got.Score != "1:2" {
			t.Fatalf("alias regression in match order: %v", err)
		}
		if got, err := stats.AIForecastForPollOrder(ctx, id); err != nil || got == nil || got.Score != "2:1" {
			t.Fatalf("alias regression in poll order: %v", err)
		}
		if got, err := stats.AIQuality(ctx, user, scoring.AllTime()); err != nil || len(got.Groups) != 1 || got.Groups[0].Predictions != 2 {
			t.Fatalf("alias regression in quality: %v", err)
		}
	})
	rollbackHorizonFixture := errors.New("rollback horizon fixture")
	err = pg.RunInTx(ctx, pool, func(txCtx context.Context) error {
		// Move the match dates expressed in this transaction instead of rewriting stored forecasts.
		for i, lead := range []time.Duration{15*time.Minute - time.Millisecond, time.Hour - time.Millisecond} {
			forecast, err := stats.AIForecast(txCtx, savedPolls[i].ID)
			if err != nil {
				return err
			}
			if forecast == nil {
				return fmt.Errorf("missing forecast for horizon fixture %d", i)
			}
			m := matches[i]
			actualStart := forecast.PredictedAt.Add(lead)
			m.ActualStartedAt = &actualStart
			if _, err := catalog.SaveMatch(txCtx, m); err != nil {
				return err
			}
		}
		got, err := stats.AIQuality(txCtx, user, scoring.AllTime())
		if err != nil {
			return err
		}
		if len(got.Horizons) != 2 || got.Horizons[0].Window != "under_15m" || got.Horizons[1].Window != "15m_1h" {
			return fmt.Errorf("forecasts below interval boundaries moved to the next interval: %+v", got.Horizons)
		}
		return rollbackHorizonFixture
	})
	if !errors.Is(err, rollbackHorizonFixture) {
		t.Fatalf("check horizon boundaries: %v", err)
	}
	states, err := stats.AIStates(ctx, user, []common.PollID{savedPolls[0].ID})
	if err != nil || states[savedPolls[0].ID].Status != "SAVED" {
		t.Fatalf("saved AI state: %+v %v", states, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE esport_match SET series_size=5 WHERE id=$1`, matches[0].ID.Value); err != nil {
		t.Fatal(err)
	}
	changed, err := stats.AIStates(ctx, user, []common.PollID{savedPolls[0].ID})
	if err != nil || changed[savedPolls[0].ID].Status != "STALE" {
		t.Fatalf("changed fixture must invalidate AI state: %+v %v", changed, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE esport_match SET series_size=3 WHERE id=$1`, matches[0].ID.Value); err != nil {
		t.Fatal(err)
	}
	c, err := stats.AIComparisons(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatal(err)
	}
	expectedDelta, afterCancellation := 3, -1
	if mode == competition.PointsSeries {
		expectedDelta, afterCancellation = 5, -2
	}
	if c.Users[user] == nil || c.Users[user].Delta != expectedDelta || c.Users[user].Common != 2 || c.Users[user].Predictions != 3 || c.Users[user].Points != 2 {
		t.Fatalf("cumulative common matches: %+v", c.Users[user])
	}
	if err := catalog.QueueMatchSettlement(ctx, matches[0].ID, true); err != nil {
		t.Fatal(err)
	}
	quality, err = stats.AIQuality(ctx, user, scoring.AllTime())
	if err != nil || len(quality.Groups) != 1 || quality.Groups[0].Predictions != 1 || quality.Groups[0].ScoredPolls != 1 {
		t.Fatal("quality included pending recount")
	}
	waiting, err := stats.AIComparisons(ctx, chatID, scoring.AllTime())
	if err != nil || waiting.Summary.Predictions != 2 || waiting.Users[user] == nil || waiting.Users[user].Common != 1 {
		t.Fatalf("AI comparison included unresolved human awards: %+v, %v", waiting, err)
	}
	items, err := catalog.ClaimPendingSettlements(ctx, 1)
	if err != nil || len(items) != 1 {
		t.Fatalf("claim comparison fixture: %+v, %v", items, err)
	}
	if err := catalog.ClearPendingSettlement(ctx, items[0]); err != nil {
		t.Fatal(err)
	}
	personal, err := stats.UserAIComparison(ctx, user, scoring.ForEvent(event.ID).ForChat(&chatID))
	if err != nil || personal == nil || *personal != *c.Users[user] {
		t.Fatalf("personal comparison must retain the full AI totals: %+v, want %+v: %v", personal, c.Users[user], err)
	}

	const zone = "Asia/Tokyo"
	if _, err := pool.Exec(ctx, "UPDATE telegram_chat SET timezone=$1 WHERE id=$2", zone, chatID.Value); err != nil {
		t.Fatal(err)
	}
	localStart := start.In(chat.ZoneOrDefault(zone))
	month := scoring.ForMonth(localStart.Year(), localStart.Month())
	monthly, err := stats.UserAIComparisonsByChat(ctx, user, month)
	if err != nil || monthly[chatID] == nil || *monthly[chatID] != *c.Users[user] {
		t.Fatalf("monthly batch comparison must use the chat timezone: %+v: %v", monthly, err)
	}

	f, err := stats.AIForecast(ctx, savedPolls[0].ID)
	if err != nil || f == nil || f.Score != "2:1" {
		t.Fatalf("immutable forecast: %+v %v", f, err)
	}
	swapped, err := stats.AIForecast(ctx, savedPolls[1].ID)
	if err != nil || swapped == nil || swapped.Score != "1:2" {
		t.Fatalf("swapped display: %+v %v", swapped, err)
	}
	anchored, err := stats.AIForecastForPollOrder(ctx, savedPolls[1].ID)
	if err != nil || anchored == nil || anchored.Score != "2:1" {
		t.Fatalf("poll result forecast lost its original team order: %+v %v", anchored, err)
	}
	standing, err := stats.UserStats(ctx, user, scoring.AllTime())
	if err != nil || standing.AI == nil || standing.AI.Delta != expectedDelta || standing.Points != 3*mode.ExactAward(format) {
		t.Fatalf("personal comparison %+v %v", standing, err)
	}
	if rows, err := stats.Leaderboard(ctx, chatID, scoring.AllTime()); err != nil || len(rows) != 1 || rows[0].AI == nil {
		t.Fatalf("human leaderboard: %+v %v", rows, err)
	}
	// Corrections reuse Calculate immediately for both participants.
	matches[0].Score = &competition.MatchScore{First: 2, Second: 1}
	if _, err := catalog.SaveMatch(ctx, matches[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Settle(ctx, event, matches[0], savedPolls[0]); err != nil {
		t.Fatal(err)
	}
	c, err = stats.AIComparisons(ctx, chatID, scoring.ForEvent(event.ID))
	if err != nil || c.Users[user].Delta != 1 {
		t.Fatalf("correction %+v %v", c.Users[user], err)
	}
	quality, err = stats.AIQuality(ctx, user, scoring.AllTime().ForChat(&chatID))
	if err != nil || len(quality.Groups) != 1 || quality.Groups[0].Points != mode.ExactAward(format) || quality.Groups[0].Predictions != 2 || quality.Groups[0].ScoredPolls != 2 || quality.Groups[0].Exact != 1 {
		t.Fatalf("corrected AI points did not follow frozen %s rules", mode)
	}
	matches[1].Status = competition.MatchCancelled
	if _, err := catalog.SaveMatch(ctx, matches[1]); err != nil {
		t.Fatal(err)
	}
	c, err = stats.AIComparisons(ctx, chatID, scoring.AllTime())
	if err != nil || c.Users[user].Common != 1 || c.Users[user].Delta != afterCancellation {
		t.Fatalf("cancelled match %+v %v", c.Users[user], err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatAIParticipant), false); err != nil {
		t.Fatal(err)
	}
	c, err = stats.AIComparisons(ctx, chatID, scoring.AllTime())
	if err != nil || c.Users[user] != nil {
		t.Fatalf("disabled comparison %+v %v", c, err)
	}
	t.Run("assessment window and limit", func(t *testing.T) {
		for i := range 7 {
			played := now.Add(-time.Duration(i+1) * 24 * time.Hour)
			if i == 6 {
				played = now.Add(-100 * 24 * time.Hour)
			}
			historyMatch := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: common.NewMatchID().Value.String(), Format: format, Status: competition.MatchNotStarted, ScheduledAt: &played, FirstTeam: first, SecondTeam: second}
			if _, err := catalog.SaveMatch(ctx, historyMatch); err != nil {
				t.Fatal(err)
			}
			before := played.Add(-10 * time.Minute)
			input := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: before, Match: historyMatch, Event: event, Allowed: format.PossibleScores(), Context: []byte(`{}`)}
			if err := ai.Save(ctx, input, aipredictor.Answer{First: 2, Second: 1, Reason: "prior", Facts: []string{}, Missing: []string{}}, before); err != nil {
				t.Fatal(err)
			}
			historyMatch.Status = competition.MatchFinished
			historyMatch.Score = &competition.MatchScore{First: 0, Second: 2}
			if _, err := catalog.SaveMatch(ctx, historyMatch); err != nil {
				t.Fatal(err)
			}
		}
		raw, err := ai.Context(ctx, matches[0], start.Add(2*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &contextData); err != nil {
			t.Fatal(err)
		}
		for _, team := range contextData.AIHistory {
			if len(team.Matches) != 5 {
				t.Fatalf("history must be capped at five: %s", raw)
			}
		}
		raw, err = ai.Context(ctx, matches[0], start.Add(191*24*time.Hour))
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(raw, &contextData); err != nil {
			t.Fatal(err)
		}
		for _, team := range contextData.AIHistory {
			if len(team.Matches) != 0 {
				t.Fatalf("expired history leaked: %s", raw)
			}
		}
	})

}

func TestAIContextUsesCompleteCurrentOddsInMatchOrder(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	now := m.ScheduledAt.Add(-10 * time.Minute)
	ai := pg.NewAIPredictionRepository(pool)
	poll := common.NewPollID()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	ctx = pg.WithTx(ctx, tx)
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := tx.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}

	run("INSERT INTO match_poll(id,chat_id,match_id,status,closes_at,first_team_id,second_team_id,telegram_message_id) VALUES($1,-883,$2,'OPEN',$3,$4,$5,10)", poll.Value, m.ID.Value, m.ScheduledAt, m.SecondTeam.ID.Value, m.FirstTeam.ID.Value)
	run("INSERT INTO poll_odds_snapshot(poll_id,fixture_id,bookmaker,format_kind,format_size,observed_at) VALUES($1,'game','book','BEST_OF',3,$2)", poll.Value, now)
	for i, score := range m.Format.PossibleScores() {
		run("INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES($1,$2,$3,$4)", poll.Value, i, score.First, score.Second)
		run("INSERT INTO poll_option_odds(poll_id,option_index,price_cents) VALUES($1,$2,$3)", poll.Value, i, 200+i)
	}
	check := func(want int) {
		t.Helper()
		raw, err := ai.Context(ctx, m, now)
		if err != nil {
			t.Fatal(err)
		}
		var payload struct {
			Cache struct {
				Lines []struct {
					First  string `json:"first_team_id"`
					Prices []struct {
						First, Second int
						Price         float64 `json:"decimal_odds"`
					} `json:"prices"`
				} `json:"odds_snapshots"`
			} `json:"cached_context"`
		}
		if err := json.Unmarshal(raw, &payload); err != nil {
			t.Fatal(err)
		}
		lines := payload.Cache.Lines
		if len(lines) != want {
			t.Fatalf("lines=%d want %d", len(lines), want)
		}
		if want > 0 {
			if lines[0].First != m.FirstTeam.ID.Value.String() || len(lines[0].Prices) != 4 {
				t.Fatal("incorrect line")
			}
			price := lines[0].Prices[0]
			if price.First != 2 || price.Second != 0 || price.Price != 2.03 {
				t.Fatal("incorrect reversed price")
			}
		}
	}
	check(1)
	run("SAVEPOINT complete_line")
	for _, q := range []string{
		"UPDATE match_poll SET status='CANCELLED'",
		"UPDATE match_poll SET telegram_message_missing=true",
		"UPDATE match_poll SET telegram_message_id=NULL",
		"UPDATE match_poll SET first_team_id=NULL,second_team_id=NULL",
		"UPDATE match_poll SET closes_at=closes_at+interval '1 hour'",
		"UPDATE poll_odds_snapshot SET format_size=5",
		"UPDATE poll_odds_snapshot SET observed_at=observed_at+interval '1 second'",
		"UPDATE poll_odds_snapshot SET observed_at=observed_at-interval '31 minutes'",
		"UPDATE poll_odds_snapshot SET bookmaker='internal:test',trained_before=observed_at",
		"UPDATE poll_odds_snapshot SET bookmaker='internal:test',fixture_id=(SELECT match_id::text FROM match_poll),trained_before=observed_at+interval '1 second'",
		"DELETE FROM poll_option_odds WHERE option_index=1",
		"UPDATE poll_option SET first_score=5 WHERE option_index=1",
	} {
		run(q)
		check(0)
		run("ROLLBACK TO SAVEPOINT complete_line")
	}
	run("UPDATE poll_odds_snapshot SET bookmaker='internal:test',fixture_id=$1,observed_at=$2,trained_before=$3", m.ID.Value.String(), now.Add(-time.Hour), now.Add(-2*time.Hour))
	check(1)
}

func TestAIRegistrationIsSpecificToEachPoll(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	start := now.Add(10 * time.Minute)
	m.ScheduledAt = &start
	catalog := pg.NewCompetitionRepository(pool)
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	event, err := catalog.FindEvent(ctx, m.EventID)
	if err != nil || event == nil {
		t.Fatal("missing event")
	}
	ai := pg.NewAIPredictionRepository(pool)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	stats := pg.NewScoringRepository(pool)
	user := common.UserID{Value: 201}
	ids := []common.PollID{common.NewPollID(), common.NewPollID()}
	for i, id := range ids {
		cid := common.ChatID{Value: -901 - int64(i)}
		if _, err := chats.Save(ctx, chat.Settings{ChatID: cid, Active: true, Timezone: "UTC", Locale: common.LocaleEN, Title: "registration"}); err != nil {
			t.Fatal(err)
		}
		if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, cid.Value, string(common.ChatAIParticipant), true); err != nil {
			t.Fatal(err)
		}
		msg := int64(10 + i)
		p := prediction.Poll{ID: id, ChatID: cid, MatchID: m.ID, FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID, Status: prediction.PollOpen, ClosesAt: start.Add(time.Hour), BotManagedDeadline: true, TelegramMessageID: &msg}
		for j, score := range m.Format.PossibleScores() {
			p.Options = append(p.Options, prediction.Option{Index: j, Score: score})
		}
		if _, err := polls.SavePoll(ctx, p); err != nil {
			t.Fatal(err)
		}
		if err := polls.SaveVote(ctx, prediction.Vote{PollID: id, UserID: user, DisplayName: "Player", OptionIndex: 0, VotedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	check := func(first, second string) {
		t.Helper()
		states, err := stats.AIStates(ctx, user, ids)
		if err != nil || states[ids[0]].Status != first || states[ids[1]].Status != second {
			t.Fatalf("states=%s/%s want %s/%s err=%v", states[ids[0]].Status, states[ids[1]].Status, first, second, err)
		}
	}
	check("UNAVAILABLE", "UNAVAILABLE")
	if ok, err := ai.BeginAttemptForMatch(ctx, m, now); err != nil || ok {
		t.Fatal("spent quota before deadline reconciliation", err)
	}
	run("UPDATE match_poll SET closes_at=$2 WHERE id=$1", ids[0].Value, start)
	check("PENDING", "UNAVAILABLE")
	run("INSERT INTO ai_prediction_attempt(match_id,attempted_at,status,finished_at,error_code) VALUES($1,now(),'FAILED',now(),'timeout')", m.ID.Value)
	check("RETRY", "UNAVAILABLE")
	run("INSERT INTO provider_retry_state(provider,retry_after) VALUES('openrouter-ai',now()+interval '2 minutes')")
	check("PAUSED", "UNAVAILABLE")
	run("UPDATE provider_retry_state SET retry_after=now()+interval '20 minutes' WHERE provider='openrouter-ai'")
	check("UNAVAILABLE", "UNAVAILABLE")
	run("DELETE FROM provider_retry_state WHERE provider='openrouter-ai'")
	run("INSERT INTO provider_request_budget(provider,day,attempts) VALUES('openrouter-ai',(now() AT TIME ZONE 'UTC')::date,50)")
	check("QUOTA", "UNAVAILABLE")
	run("DELETE FROM provider_request_budget WHERE provider='openrouter-ai'")
	run("UPDATE ai_prediction_attempt SET attempts=2 WHERE match_id=$1", m.ID.Value)
	check("FAILED", "UNAVAILABLE")
	run("UPDATE ai_prediction_attempt SET attempts=1,error_code='provider_rejected' WHERE match_id=$1", m.ID.Value)
	check("FAILED", "UNAVAILABLE")
	run("DELETE FROM ai_prediction_attempt WHERE match_id=$1", m.ID.Value)
	if ok, err := ai.BeginAttemptForMatch(ctx, m, now); err != nil || !ok {
		t.Fatal("eligible poll unavailable", err)
	}
	input := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: now, AttemptedAt: now, Match: m, Event: *event, Allowed: m.Format.PossibleScores(), Context: []byte(`{}`)}
	answer := aipredictor.Answer{First: 2, Second: 1, Reason: "fixture", Facts: []string{}, Missing: []string{}}
	if err := ai.Save(ctx, input, answer, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	check("SAVED", "UNAVAILABLE")
	run("UPDATE match_poll SET closes_at=$2 WHERE id=$1", ids[1].Value, start)
	check("SAVED", "PENDING")
	run("UPDATE match_poll SET status='CLOSED' WHERE id=$1", ids[1].Value)
	check("SAVED", "UNAVAILABLE")
	run("UPDATE match_poll SET status='OPEN' WHERE id=$1", ids[1].Value)
	for range 2 {
		if err := ai.Enroll(ctx, now.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	check("SAVED", "SAVED")
	var attempts, entries int
	if err := pool.QueryRow(ctx, "SELECT (SELECT attempts FROM ai_prediction_attempt WHERE match_id=$1),count(*) FROM ai_poll_entry WHERE match_id=$1", m.ID.Value).Scan(&attempts, &entries); err != nil || attempts != 1 || entries != 2 {
		t.Fatalf("attempts=%d entries=%d err=%v", attempts, entries, err)
	}
	run("UPDATE match_poll SET status='CLOSED' WHERE match_id=$1", m.ID.Value)
	run("UPDATE esport_match SET status='FINISHED',first_score=2,second_score=1 WHERE id=$1", m.ID.Value)
	run("DELETE FROM pending_match_settlement WHERE match_id=$1", m.ID.Value)
	run("UPDATE telegram_chat SET timezone='Pacific/Kiritimati' WHERE id=-901")
	run("UPDATE telegram_chat SET timezone='Pacific/Honolulu' WHERE id=-902")
	checkComparisonScopes(t, ctx, pool, user, m, start)

}

func TestAIContextRankingCutoff(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	at := m.ScheduledAt.Add(-10 * time.Minute).UTC().Truncate(time.Microsecond)
	ai := pg.NewAIPredictionRepository(pool)
	for _, tc := range []struct {
		published, fetched time.Duration
		want               int
	}{
		{-30 * 24 * time.Hour, -time.Minute, 1},
		{-30*24*time.Hour - time.Microsecond, -time.Minute, 0},
		{-time.Hour, 0, 0},
		{-time.Hour, time.Minute, 0},
		{-time.Minute, -time.Hour, 0},
	} {
		_, err := pool.Exec(ctx, `INSERT INTO team_ranking(team_id,source,global_rank,published_at,fetched_at)
 VALUES($1,'HLTV',5,$2,$3) ON CONFLICT(team_id,source) DO UPDATE SET published_at=$2,fetched_at=$3`, m.FirstTeam.ID.Value, at.Add(tc.published), at.Add(tc.fetched))
		if err != nil {
			t.Fatal(err)
		}
		raw, err := ai.Context(ctx, m, at)
		if err != nil {
			t.Fatal(err)
		}
		var result struct{ Rankings []enrichment.TeamRanking }
		if err := json.Unmarshal(raw, &result); err != nil {
			t.Fatal(err)
		}
		if len(result.Rankings) != tc.want {
			t.Fatalf("cutoff %+v got %d", tc, len(result.Rankings))
		}
	}
}

func checkComparisonScopes(t *testing.T, ctx context.Context, pool *pgxpool.Pool, user common.UserID, m competition.Match, start time.Time) {
	t.Helper()
	cfg := pool.Config()
	trace := new(comparisonTrace)
	cfg.ConnConfig.Tracer = trace
	measured, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer measured.Close()
	repo := pg.NewScoringRepository(measured)
	east, west := common.ChatID{Value: -901}, common.ChatID{Value: -902}
	for _, tc := range []struct {
		period scoring.StatsPeriod
		chats  []common.ChatID
		count  int64
	}{
		{scoring.AllTime(), []common.ChatID{east, west}, 1},
		{scoring.ForEvent(m.EventID).ForChat(&west), []common.ChatID{west}, 1},
		{scoring.AllTime().ForGame(competition.GameDota2), nil, 1},
		{scoring.ForDay(start.In(chat.ZoneOrDefault("Pacific/Kiritimati"))).ForGame(competition.GameCS2), []common.ChatID{east}, 2},
		{scoring.ForDay(start.In(chat.ZoneOrDefault("Pacific/Honolulu"))), []common.ChatID{west}, 2},
	} {
		trace.queries.Store(0)
		got, err := repo.UserAIComparisonsByChat(ctx, user, tc.period)
		if err != nil || len(got) != len(tc.chats) {
			t.Fatalf("period %s: got %d chats, want %d: %v", tc.period.Kind, len(got), len(tc.chats), err)
		}
		if n := trace.queries.Load(); n != tc.count {
			t.Fatalf("period %s: %d reads, want %d", tc.period.Kind, n, tc.count)
		}
		for _, id := range tc.chats {
			group, err := repo.AIComparisons(ctx, id, tc.period)
			if err != nil || group.Users[user] == nil || got[id] == nil || *got[id] != *group.Users[user] || got[id].Common != 1 || got[id].Predictions != 1 {
				t.Fatalf("period %s: group mismatch: %v", tc.period.Kind, err)
			}
		}
	}
}

type comparisonTrace struct{ voteTrace }

func (*comparisonTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}
func (c *comparisonTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {
	c.queries.Add(1)
}
func (*comparisonTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}
