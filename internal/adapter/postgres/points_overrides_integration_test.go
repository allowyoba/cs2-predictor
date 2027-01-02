//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"testing"
)

func TestPointsOverrideSnapshot(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	chats, polls := pg.NewChatRepository(pool), pg.NewPredictionRepository(pool)
	id := common.ChatID{Value: -883}
	cs, dota := competition.GameCS2, competition.GameDota2
	none := common.EventID{}
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{cs, dota}); err != nil {
		t.Fatal(err)
	}
	set := func(g competition.GameCode, e common.EventID, v competition.PointsMode, want bool) {
		t.Helper()
		if changed, err := chats.SetPointsOverride(ctx, id, g, e, v); err != nil || changed != want {
			t.Fatalf("changed=%v error=%v", changed, err)
		}
	}
	set(cs, m.EventID, competition.PointsExact, false)
	if _, err := pool.Exec(ctx, "INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) VALUES(-883,$1,now(),true)", m.EventID.Value); err != nil {
		t.Fatal(err)
	}
	set(dota, m.EventID, competition.PointsExact, false)
	set(dota, none, competition.PointsDistance, true)
	p, err := polls.SavePoll(ctx, prediction.Poll{ID: common.NewPollID(), ChatID: id, MatchID: m.ID, ClosesAt: *m.ScheduledAt, Status: prediction.PollOpen})
	if err != nil || p.PointsMode != competition.PointsCurrent {
		t.Fatalf("initial=%s error=%v", p.PointsMode, err)
	}
	refresh := func(want competition.PointsMode) {
		t.Helper()
		if got, err := polls.RefreshPollDraft(ctx, p.ID, p.ClosesAt, nil); err != nil || got != want {
			t.Fatalf("got=%s want=%s error=%v", got, want, err)
		}
	}
	set(cs, none, competition.PointsSeries, true)
	refresh(competition.PointsSeries)
	set(cs, m.EventID, competition.PointsExact, true)
	set(cs, m.EventID, competition.PointsExact, false)
	refresh(competition.PointsExact)
	scopes, err := chats.PointsScopes(ctx, id)
	if err != nil || len(scopes) != 3 || scopes[0].Game != cs || scopes[0].Mode != competition.PointsSeries || scopes[1].EventID != m.EventID || scopes[1].Mode != competition.PointsExact || scopes[2].Game != dota {
		t.Fatal("incorrect editable scopes", err)
	}
	games, event, err := chats.PointsOverrides(ctx, id, m.EventID)
	if err != nil || event != competition.PointsExact || games[cs] != competition.PointsSeries || games[dota] != competition.PointsDistance {
		t.Fatal("wrong scopes", err)
	}
	games, event, err = chats.PointsOverrides(ctx, common.ChatID{Value: -884}, m.EventID)
	if err != nil || event != "" || len(games) != 0 {
		t.Fatal("cross-chat override", err)
	}
	set(cs, m.EventID, "", true)
	refresh(competition.PointsSeries)
	msg, key := int64(42), "scoped"
	p.TelegramMessageID, p.TelegramPollID = &msg, &key
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	set(cs, none, "", true)
	if _, err := polls.RefreshPollDraft(ctx, p.ID, p.ClosesAt, nil); err == nil {
		t.Fatal("refreshed published poll")
	}
	stored, err := polls.FindPoll(ctx, p.ID)
	if err != nil || stored == nil || stored.PointsMode != competition.PointsSeries {
		t.Fatal("lost published scale", err)
	}
	if _, err := chats.SetPointsOverride(ctx, id, cs, none, "bad"); err == nil {
		t.Fatal("accepted invalid scale")
	}
	if _, err := pool.Exec(ctx, "UPDATE tournament_event SET status='FINISHED' WHERE id=$1", m.EventID.Value); err != nil {
		t.Fatal(err)
	}
	set(cs, m.EventID, competition.PointsExact, false)
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{dota}); err != nil {
		t.Fatal(err)
	}
	set(cs, none, competition.PointsSeries, false)
	scopes, err = chats.PointsScopes(ctx, id)
	if err != nil || len(scopes) != 1 || scopes[0].Game != dota {
		t.Fatal("disabled game visible", err)
	}
}
