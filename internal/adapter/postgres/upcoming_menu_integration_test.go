//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func TestFollowedScheduleMatchesTelegramMenu(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	starts := now.Add(time.Hour)
	id := common.ChatID{Value: -1000000001123}
	chats, catalog := pg.NewChatRepository(pool), pg.NewCompetitionRepository(pool)
	targets, subs := pg.NewTargetSubscriptionRepository(pool), pg.NewSubscriptionRepository(pool)
	scoring := pg.NewScoringRepository(pool)
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, Timezone: "UTC", Title: "Test"}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	match.FirstTeam.Name, match.SecondTeam.Name = "Aurora", "Delta"
	match.ScheduledAt = &starts
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	other := match
	other.ID, other.ExternalID = common.NewMatchID(), "same-event"
	later := starts.Add(5 * time.Minute)
	other.ScheduledAt = &later
	other.FirstTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "unfollowed", Name: "Unrelated"}
	if _, err := catalog.SaveMatch(ctx, other); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO match_poll(id,chat_id,match_id,status,closes_at,telegram_message_id,topic_id,first_team_id,second_team_id)
        VALUES(gen_random_uuid(),$1,$2,'OPEN',$3,42,17,$4,$5)`, id.Value, match.ID.Value, starts, match.SecondTeam.ID.Value, match.FirstTeam.ID.Value); err != nil {
		t.Fatal(err)
	}
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		t.Error("unexpected Telegram request from the menu preview")
		w.WriteHeader(http.StatusBadRequest)
	}))
	defer server.Close()
	clock := common.FixedClock(now)
	h := &telegram.UpdateHandler{
		Chats: chats, Catalog: catalog, Subscriptions: subs, Targets: targets, Texts: texts, Clock: clock,
		Client: telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "test"}, server.Client()),
		Log:    slog.New(slog.NewTextHandler(io.Discard, nil)), Authorization: chat.NewAuthorizationService(chats, invitationRoles{}),
		Predictions: prediction.NewService(pg.NewPredictionRepository(pool), nil, clock),
	}
	check := func(stage string, count int, link bool) string {
		t.Helper()
		list, err := scoring.SubscriptionSchedule(ctx, id, competition.GameCS2, now, 10, true)
		if err != nil || len(list) != count {
			t.Fatalf("%s: calendar count=%d, want %d, error=%v", stage, len(list), count, err)
		}
		view, err := h.Menu(ctx, common.UserID{Value: 1}, common.LocaleEN, common.MenuAction{ChatID: &id.Value, Callback: "g:matches:c"})
		if err != nil {
			t.Fatal(err)
		}
		raw, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		s := string(raw)
		if strings.Contains(s, "Aurora") != (count > 0) || strings.Contains(s, "Unrelated") != (count > 1) {
			t.Errorf("%s: menu does not match the calendar", stage)
		}
		if strings.Contains(s, "/17/42") != link {
			t.Errorf("%s: incorrect link to the original poll", stage)
		}
		if link && (strings.Index(s, "Delta") > strings.Index(s, "Aurora") || !strings.Contains(s, "Delta") ||
			list[0].First != "Delta" || list[0].Second != "Aurora" || list[0].MessageID == nil || *list[0].MessageID != 42) {
			t.Errorf("%s: lost the original poll or team order", stage)
		}
		if !link && len(list) > 0 && list[0].MessageID != nil {
			t.Errorf("%s: stale calendar link", stage)
		}
		return s
	}
	check("no subscriptions", 0, false)
	target := subscription.TargetSubscription{ChatID: id, Kind: subscription.TargetTeam, TargetID: match.FirstTeam.ID.Value.String(), SubscribedAt: now, Mode: subscription.MatchesOnly}
	if _, err := targets.SubscribeTarget(ctx, target); err != nil {
		t.Fatal(err)
	}
	check("team only", 1, true)
	h.Dedup = pg.NewUpdateDeduplicator(pool)
	checkFollowedScheduleCard(t, ctx, h, id)
	if _, err := pool.Exec(ctx, "UPDATE tournament_event SET status='FINISHED' WHERE id=$1", match.EventID.Value); err != nil {
		t.Fatal(err)
	}
	check("tournament finished", 0, false)
	if _, err := pool.Exec(ctx, "UPDATE tournament_event SET status='RUNNING' WHERE id=$1", match.EventID.Value); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	check("game disabled", 0, false)
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: id, EventID: match.EventID, SubscribedAt: now}); err != nil {
		t.Fatal(err)
	}
	check("also following tournament", 2, true)
	if err := subs.Unsubscribe(ctx, id, match.EventID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET scheduled_at=$1, status='POSTPONED' WHERE id=$2", starts.Add(time.Hour), match.ID.Value); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE tournament_event SET ends_at=$1 WHERE id=$2", now.Add(-time.Hour), match.EventID.Value); err != nil {
		t.Fatal(err)
	}
	check("rescheduled beyond expected event end", 1, false)
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET scheduled_at=NULL WHERE id=$1", match.ID.Value); err != nil {
		t.Fatal(err)
	}
	if s := check("waiting for new date", 0, false); !strings.Contains(s, texts.Get("upcoming.empty", common.LocaleEN)) || strings.Contains(s, "tour:add") {
		t.Error("active team subscription mistaken for an empty list of subscriptions")
	}
	if err := targets.UnsubscribeTarget(ctx, id, target.Kind, target.TargetID); err != nil {
		t.Fatal(err)
	}
	if s := check("unsubscribed", 0, false); !strings.Contains(s, "tour:add") {
		t.Error("empty state has no setup link")
	}
}

func checkFollowedScheduleCard(t *testing.T, ctx context.Context, h *telegram.UpdateHandler, id common.ChatID) {
	t.Helper()
	var edits, answers atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/editMessageText"):
			edits.Add(1)
			if r.ParseMultipartForm(8<<20) != nil || r.FormValue("message_id") != "27" || r.FormValue("chat_id") != id.String() || r.FormValue("message_thread_id") != "" {
				t.Error("schedule edit changed destination")
			}
			rich, buttons := r.FormValue("rich_message"), r.FormValue("reply_markup")
			if !strings.Contains(rich, "attach://card_media") || len(r.MultipartForm.File["card_media"]) != 1 || r.MultipartForm.File["card_media"][0].Size == 0 {
				t.Error("missing schedule image")
			}
			if strings.Contains(rich, "Aurora") || strings.Contains(rich, "Delta") || strings.Contains(rich, "/17/42") || strings.Contains(rich+buttons, "Unrelated") {
				t.Error("repeated vote or unrelated match in schedule")
			}
			if !strings.Contains(buttons, "Delta — Aurora") || strings.Count(buttons, "/17/42") != 1 {
				t.Error("missing vote button, wrong team order or duplicate link")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":27}}`)
		case strings.HasSuffix(r.URL.Path, "/answerCallbackQuery"):
			answers.Add(1)
			_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
		default:
			t.Error("schedule edit created a new message")
			w.WriteHeader(http.StatusBadRequest)
		}
	}))
	defer srv.Close()
	client, cards := h.Client, h.Cards
	defer func() { h.Client, h.Cards = client, cards }()
	h.Client = telegram.NewClient(telegram.Config{BaseURL: srv.URL, Token: "test"}, srv.Client())
	h.Cards = &telegram.CardManager{Client: h.Client, Switches: h.Chats.(common.NotifySwitchboard), Log: h.Log}
	action, topic := "g:matches", int64(9)
	update := telegram.Update{UpdateID: 83, CallbackQuery: &telegram.CallbackQuery{
		ID: "fixture", From: telegram.User{ID: 5}, Data: &action, Message: &telegram.Message{
			MessageID: 27, MessageThreadID: &topic, Chat: telegram.Chat{ID: id.Value, Type: "supergroup"},
		},
	}}
	for range 2 {
		if err := h.Handle(ctx, update); err != nil {
			t.Fatal(err)
		}
	}
	if edits.Load() != 1 || answers.Load() != 1 {
		t.Error("missing or duplicate edit after redelivery")
	}
}
