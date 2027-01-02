//go:build integration

package postgres_test

import (
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"cybersport-predictor/internal/adapter/openrouter"
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestAIIncompleteResponseRetryAcrossWorkers(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	start := now.Add(10 * time.Minute)
	m.ScheduledAt = &start
	catalog := pg.NewCompetitionRepository(pool)
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	for i := range 2 {
		cid := common.ChatID{Value: -9001 - int64(i)}
		if _, err := chats.Save(ctx, chat.Settings{ChatID: cid, Active: true, Locale: common.LocaleEN, Timezone: "UTC"}); err != nil {
			t.Fatal(err)
		}
		if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, cid.Value, string(common.ChatAIParticipant), true); err != nil {
			t.Fatal(err)
		}
		message := int64(100 + i)
		p := prediction.Poll{ID: common.NewPollID(), ChatID: cid, MatchID: m.ID, FirstTeamID: m.FirstTeam.ID, SecondTeamID: m.SecondTeam.ID, Status: prediction.PollOpen, ClosesAt: start, BotManagedDeadline: true, TelegramMessageID: &message}
		for j, score := range m.Format.PossibleScores() {
			p.Options = append(p.Options, prediction.Option{Index: j, Score: score})
		}
		if _, err := polls.SavePoll(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	var models, accounts, requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/models":
			models.Add(1)
			_, _ = fmt.Fprintf(w, `{"data":[{"id":%q,"pricing":{"prompt":"0","completion":"0"}}]}`, aipredictor.Model)
		case "/key":
			accounts.Add(1)
			_, _ = io.WriteString(w, `{"data":{"is_free_tier":true,"free_model_daily_requests":{"used":48,"limit":50,"remaining":2}}}`)
		case "/chat/completions":
			n := requests.Add(1)
			var body struct {
				Reasoning *struct {
					Enabled bool `json:"enabled"`
				} `json:"reasoning"`
			}
			if json.NewDecoder(r.Body).Decode(&body) != nil || (body.Reasoning != nil) != (n == 2) || (body.Reasoning != nil && body.Reasoning.Enabled) {
				t.Error("wrong inference profile")
			}
			if n == 1 {
				_, _ = io.WriteString(w, `{"choices":[{"finish_reason":null,"message":{"content":"partial"}}]}`)
				return
			}
			_, _ = fmt.Fprintf(w, `{"choices":[{"finish_reason":"stop","message":{"content":%q}}]}`, `{"first":2,"second":1,"reason":"форма","reason_en":"form","facts":[],"missing":[]}`)
		default:
			t.Error("unexpected provider request")
		}
	}))
	defer server.Close()
	dispatch := func(at time.Time) {
		client := &openrouter.Client{BaseURL: server.URL, HTTP: server.Client(), Budget: pg.NewOddsRepository(pool)}
		worker := app.AIPredictor{Catalog: catalog, Store: pg.NewAIPredictionRepository(pool), Provider: client, Lock: pg.NewScheduledLock(pool), Clock: common.FixedClock(at), Log: slog.New(slog.NewTextHandler(io.Discard, nil))}
		worker.Dispatch(ctx)
	}
	dispatch(now)
	dispatch(now.Add(59 * time.Second))
	if requests.Load() != 1 || accounts.Load() != 1 {
		t.Fatal("cooldown or first request failed", requests.Load(), accounts.Load())
	}
	dispatch(now.Add(time.Minute))
	dispatch(now.Add(2 * time.Minute))
	if requests.Load() != 2 || accounts.Load() != 2 || models.Load() != 1 {
		t.Fatal("unexpected shared request counts", requests.Load(), accounts.Load(), models.Load())
	}
	var entries, attempts, spent int
	var fast bool
	err := pool.QueryRow(ctx, `SELECT a.attempts,f.profile=$2,
 (SELECT count(*) FROM ai_poll_entry e JOIN match_poll p ON p.id=e.poll_id WHERE e.match_id=f.match_id AND e.enrolled_at<p.closes_at),
 (SELECT sum(attempts) FROM provider_request_budget WHERE provider='openrouter-ai')
 FROM ai_prediction_attempt a JOIN ai_prediction f USING(match_id) WHERE a.match_id=$1 AND a.status='SAVED' AND f.predicted_at<$3`, m.ID.Value, aipredictor.FastRetryProfile, start).Scan(&attempts, &fast, &entries, &spent)
	if err != nil || !fast || attempts != 2 || entries != 2 || spent != 2 {
		t.Fatal("wrong recovery result", err, fast, attempts, entries, spent)
	}
}
