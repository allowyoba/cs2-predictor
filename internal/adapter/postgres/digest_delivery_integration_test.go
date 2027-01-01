//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestDigestRevisionFollowsSettlementsAndSubscription(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	chats := pg.NewChatRepository(pool)
	store := pg.NewScheduledReportRepository(pool)
	id := common.ChatID{Value: -883}
	if rows, err := store.DigestChats(ctx); err != nil || len(rows) != 0 {
		t.Fatal("unsubscribed chat included")
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatNotifyDigests), true); err != nil {
		t.Fatal(err)
	}
	if rows, err := store.DigestChats(ctx); err != nil || len(rows) != 1 {
		t.Fatal("subscribed chat missing")
	}
	start := time.Date(2026, time.March, 31, 23, 55, 0, 0, time.UTC)
	end := time.Date(2026, time.April, 1, 0, 0, 0, 0, time.UTC)
	m.Status = competition.MatchRunning
	m.ScheduledAt = &start
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: id, MatchID: m.ID, Status: prediction.PollClosed, ClosesAt: start}
	for i, s := range m.Format.PossibleScores() {
		poll.Options = append(poll.Options, prediction.Option{Index: i, Score: s})
	}
	if _, err := pg.NewPredictionRepository(pool).SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	job := common.DigestJob{ChatID: id, Kind: "MONTHLY", Key: "2026-03", From: time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC), Until: end}
	for range 2 {
		if err := store.ScheduleDigest(ctx, job); err != nil {
			t.Fatal(err)
		}
	}
	pending := func(now time.Time, want int) []common.DigestJob {
		t.Helper()
		rows, err := store.PendingDigests(ctx, now)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) != want {
			t.Fatalf("pending=%d, want %d", len(rows), want)
		}
		return rows
	}
	now := end.Add(20 * time.Hour)
	pending(now, 0)
	old := pending(end.Add(45*time.Hour), 1)[0]
	m.Status = competition.MatchFinished
	m.Score = &competition.MatchScore{First: 2}
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	pending(now, 0)
	settle := func(score string) {
		t.Helper()
		if err := pg.NewSettlementRepository(pool).MarkSettled(ctx, poll.ID, scoring.SettlementResult{Hash: score, ExactPoints: 3}, now); err != nil {
			t.Fatal(err)
		}
	}
	settle("first")
	if changed, err := store.ClaimDigest(ctx, old); err != nil || changed {
		t.Fatal("concurrent settlement ignored")
	}
	current := pending(now, 1)[0]
	if changed, err := store.ClaimDigest(ctx, current); err != nil || !changed {
		t.Fatal("claim failed")
	}
	if changed, err := store.ClaimDigest(ctx, current); err != nil || changed {
		t.Fatal("duplicate claim")
	}
	assertDelivery := func(revision int64, want bool) {
		t.Helper()
		ok, err := chats.DigestCurrent(ctx, id.Value, job.Kind, job.Key, revision)
		if err != nil || ok != want {
			t.Fatal("incorrect delivery guard")
		}
	}
	assertDelivery(current.Revision, true)
	settle("first")
	pending(now, 0)
	settle("changed")
	assertDelivery(current.Revision, false)
	if got := pending(end.AddDate(0, 1, 0), 1)[0]; got.Revision != current.Revision+1 {
		t.Fatal("late correction missing")
	}
	updated := pending(now, 1)[0]
	if ok, err := store.ClaimDigest(ctx, updated); err != nil || !ok {
		t.Fatal("updated claim failed")
	}
	assertDelivery(updated.Revision, true)
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatNotifyDigests), false); err != nil {
		t.Fatal(err)
	}
	assertDelivery(updated.Revision, false)
	settle("after opt out")
	pending(now, 0)
}

func TestReportAudienceOnlyIncludesActiveOptIns(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	repo := pg.NewScheduledReportRepository(pool)
	chats := pg.NewChatRepository(pool)
	holidays := repo.Audience(common.ChatHolidayChristmas, common.ChatHolidayNewYear, common.ChatHolidayVictoryDay)
	eve := repo.Audience(common.ChatNotifyEventEve)
	if rows, err := holidays.ListActive(ctx); err != nil || len(rows) != 0 {
		t.Fatal("unexpected default greeting", err)
	}
	for _, kind := range []common.ChatNotificationKind{common.ChatHolidayChristmas, common.ChatHolidayVictoryDay} {
		if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, -883, string(kind), true); err != nil {
			t.Fatal(err)
		}
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, -883, string(common.ChatNotifyEventEve), false); err != nil {
		t.Fatal(err)
	}
	if rows, err := eve.ListActive(ctx); err != nil || len(rows) != 0 {
		t.Fatal("disabled eve included", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE telegram_chat SET default_topic_id=42 WHERE id=-883"); err != nil {
		t.Fatal(err)
	}
	rows, err := holidays.ListActive(ctx)
	if err != nil || len(rows) != 1 || !rows[0].Active || rows[0].Timezone != "UTC" || rows[0].DefaultTopicID == nil || *rows[0].DefaultTopicID != 42 {
		t.Fatal("lost destination or duplicate", err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, -883, string(common.ChatNotifyEventEve), true); err != nil {
		t.Fatal(err)
	}
	if rows, err := eve.ListActive(ctx); err != nil || len(rows) != 1 {
		t.Fatal("missing eve", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE telegram_chat SET active=false WHERE id=-883"); err != nil {
		t.Fatal(err)
	}
	if rows, err := holidays.ListActive(ctx); err != nil || len(rows) != 0 {
		t.Fatal("inactive chat included", err)
	}
}
