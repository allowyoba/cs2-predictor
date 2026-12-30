//go:build integration

package postgres_test

import (
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func TestTournamentCleanupFromPrivateMenu(t *testing.T) {
	pool, ctx := newTestPool(t)
	id, other := common.ChatID{Value: -1}, common.ChatID{Value: -2}
	chats, subs, catalog := pg.NewChatRepository(pool), pg.NewSubscriptionRepository(pool), pg.NewCompetitionRepository(pool)
	for _, group := range []common.ChatID{id, other} {
		if _, err := chats.Save(ctx, chat.Settings{ChatID: group, Title: "Group", Active: true, Locale: common.LocaleEN, Timezone: "UTC"}); err != nil {
			t.Fatal(err)
		}
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	now := time.Now().UTC().Truncate(time.Second)
	fixtures := map[string]common.EventID{}
	for _, name := range []string{"Live", "Complete", "Reopened", "Incomplete", "Unsettled", "Nonterminal", "NoRecap", "StaleDate", "Correction", "LateResult", "Early", "OngoingPoll"} {
		event := competition.Event{ID: common.NewEventID(), Name: name, ExternalID: name, Game: competition.GameCS2, Status: competition.EventFinished, Provider: "PANDASCORE"}
		if name == "Live" || name == "StaleDate" {
			event.Status = competition.EventRunning
		}
		if name == "StaleDate" {
			past := now.Add(-time.Hour)
			event.EndsAt = &past
		}
		if _, err := catalog.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		fixtures[name] = event.ID
		for _, group := range []common.ChatID{id, other} {
			if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: group, EventID: event.ID, SubscribedAt: now.Add(-time.Hour)}); err != nil {
				t.Fatal(err)
			}
		}
		if name != "NoRecap" {
			exec("INSERT INTO event_chat_completion(chat_id,event_id,completed_at,result_hash) VALUES ($1,$2,now(),'example')", id.Value, event.ID.Value)
		}
		status := "FINISHED"
		if name == "Nonterminal" || name == "Live" {
			status = "NOT_STARTED"
		}
		exec(`INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size,scheduled_at)
          SELECT gen_random_uuid(),id,provider_id,external_id,$2,'BEST_OF',3,now() FROM tournament_event WHERE id=$1`, event.ID.Value, status)
	}
	exec("UPDATE tournament_event SET match_snapshot_incomplete=true WHERE id=$1", fixtures["Incomplete"].Value)
	exec("INSERT INTO pending_match_settlement(match_id) SELECT id FROM esport_match WHERE event_id=$1", fixtures["Unsettled"].Value)
	exec(`INSERT INTO match_poll(id,chat_id,match_id,status,closes_at,telegram_poll_id)
		  SELECT gen_random_uuid(),$1,id,CASE WHEN external_id='OngoingPoll' THEN 'OPEN' ELSE 'CLOSED' END,now(),external_id
		  FROM esport_match WHERE external_id IN ('Correction','LateResult','Complete','Early','OngoingPoll')`, id.Value)
	exec(`INSERT INTO match_settlement(poll_id,result_hash,settled_at,needs_vote_recount)
		  SELECT id,'example',now(),telegram_poll_id='Correction' FROM match_poll WHERE telegram_poll_id IN ('Correction','Early','Complete')`)
	exec("INSERT INTO telegram_user(id,display_name) VALUES(1,'Fixture')")
	exec("INSERT INTO poll_option(poll_id,option_index,first_score,second_score) SELECT id,0,2,0 FROM match_poll")
	exec("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) SELECT id,1,0,now() FROM match_poll")
	exec("INSERT INTO early_telegram_vote(telegram_poll_id,update_id,user_id,option_index,display_name,received_at) VALUES('Early',1,1,0,'Fixture',now())")
	exec("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) SELECT id,1,3,'EXACT_SCORE',now() FROM match_poll WHERE telegram_poll_id='Complete'")
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	actions := pg.NewAdminActionRepository(pool)
	h := &telegram.UpdateHandler{
		Chats: chats, Catalog: catalog, Subscriptions: subs, AdminActions: actions, Texts: texts, Clock: common.SystemUTCClock(),
		Authorization: chat.NewAuthorizationService(chats, invitationRoles{}),
		Log:           slog.New(slog.NewTextHandler(io.Discard, nil)), Client: telegram.NewClient(telegram.Config{}, http.DefaultClient),
	}
	menu := func(action string) (common.MenuView, error) {
		return h.Menu(ctx, common.UserID{Value: 1}, common.LocaleEN, common.MenuAction{ChatID: &id.Value, Callback: action})
	}
	render := func(action string) string {
		t.Helper()
		view, err := menu(action)
		if err != nil {
			t.Fatal(err)
		}
		b, err := json.Marshal(view)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	active, err := subs.Subscriptions(ctx, id)
	if err != nil || len(active) != 1 || active[0].EventID != fixtures["Live"] {
		t.Fatal("normal subscription feed included a completed event")
	}
	list := render("tour:list")
	if !strings.Contains(list, "tour:cleanup") || !strings.Contains(list, "Complete") || !strings.Contains(list, "Live") {
		t.Fatal("completed subscription missing from private management")
	}
	preview := render("tour:cleanup:0:0")
	button := regexp.MustCompile("tour:cleanup:0:ok[0-9a-f]{12}")
	original := button.FindString(preview)
	if original == "" || !strings.Contains(preview, "Complete") || !strings.Contains(preview, "Reopened") {
		t.Fatal("missing eligible tournament in preview")
	}
	for name := range fixtures {
		if name != "Complete" && name != "Reopened" && strings.Contains(preview, name) {
			t.Errorf("unsafe cleanup preview for %s", name)
		}
	}
	exec("UPDATE tournament_event SET status='RUNNING' WHERE id=$1", fixtures["Reopened"].Value)
	stale := []subscription.EventSubscription{
		{ChatID: other, EventID: fixtures["Complete"], SubscribedAt: now.Add(-time.Hour)},
		{ChatID: id, EventID: fixtures["Complete"], SubscribedAt: now.Add(-2 * time.Hour)},
		{ChatID: id, EventID: fixtures["Reopened"], SubscribedAt: now.Add(-time.Hour)},
		{ChatID: id, EventID: fixtures["Nonterminal"], SubscribedAt: now.Add(-time.Hour)},
	}
	if removed, err := subs.ArchiveFinished(ctx, id, stale); err != nil || len(removed) != 0 {
		t.Fatal("stale or foreign batch updated a subscription")
	}
	updated := render(original)
	apply := button.FindString(updated)
	if apply == "" || apply == original || !strings.Contains(updated, "Complete") {
		t.Fatal("missing revised preview")
	}
	if entries, err := actions.Recent(ctx, id, 10); err != nil || len(entries) != 0 {
		t.Fatal("outdated review changed subscriptions")
	}
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			if _, err := menu(apply); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	for name, event := range fixtures {
		ids, err := subs.SubscribedChats(ctx, event)
		if err != nil || !slices.Contains(ids, other) || slices.Contains(ids, id) != (name != "Complete") {
			t.Errorf("wrong group state for %s", name)
		}
	}
	entries, err := actions.Recent(ctx, id, 10)
	if err != nil || len(entries) != 1 || entries[0].Detail != "Complete" || entries[0].Kind != "unsubscribe" {
		t.Fatal("wrong number of cleanup history entries")
	}
	var preserved bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM event_subscription s JOIN event_chat_completion c USING(chat_id,event_id)
 WHERE s.chat_id=$1 AND s.event_id=$2 AND NOT s.active AND c.result_hash='example')`, id.Value, fixtures["Complete"].Value).Scan(&preserved); err != nil || !preserved {
		t.Fatal("lost completion or subscription history")
	}
	var points int
	if err := pool.QueryRow(ctx, `SELECT a.points FROM score_award a JOIN prediction_vote v USING(poll_id,user_id)
		JOIN match_poll p ON p.id=a.poll_id WHERE p.telegram_poll_id='Complete' AND v.option_index=0`).Scan(&points); err != nil || points != 3 {
		t.Fatal("cleanup changed a saved prediction or award")
	}
	if strings.Contains(render("tour:list"), "tour:cleanup") {
		t.Fatal("cleanup still offered for unsafe subscriptions")
	}
}
