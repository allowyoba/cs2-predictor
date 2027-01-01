//go:build integration

package postgres_test

import (
	"context"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

type scheduleGateway struct{ oddsTestGateway }

func (g *scheduleGateway) Send(ctx context.Context, p prediction.Poll) (prediction.SentPoll, error) {
	sent, err := g.oddsTestGateway.Send(ctx, p)
	sent.TopicID = p.TopicID
	return sent, err
}

func TestTopicScheduleTracksOnlyOriginalOpenPolls(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(2 * time.Hour)
	m.ScheduledAt = &deadline
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	id := common.ChatID{Value: -883}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, id, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	const thread int64 = 17
	topic := thread
	svc := prediction.NewService(pg.NewPredictionRepository(pool), &scheduleGateway{}, common.FixedClock(now))
	poll, _, err := svc.Ensure(ctx, m, id, &topic)
	if err != nil {
		t.Fatal(err)
	}
	repo := pg.NewScoringRepository(pool)
	expect := func(thread int64, when time.Time, n int) {
		t.Helper()
		list, err := repo.TopicPolls(ctx, id, when, thread)
		if err != nil || len(list) != n {
			t.Fatalf("expected %d, got %d: %v", n, len(list), err)
		}
		if n == 1 && (list[0].TopicID == nil || *list[0].TopicID != topic || list[0].MessageID != *poll.TelegramMessageID || !list[0].ClosesAt.Equal(deadline)) {
			t.Fatal("misdirected poll")
		}
	}
	expect(thread, now, 0)
	subs := pg.NewSubscriptionRepository(pool)
	if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: id, EventID: m.EventID, SubscribedAt: now, Active: true}); err != nil {
		t.Fatal(err)
	}
	expect(thread, now, 1)
	expect(thread, deadline, 0)
	expect(0, now, 0)
	expect(thread+1, now, 0)
	later := deadline.Add(time.Hour)
	m.ScheduledAt = &later
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	expect(thread, now, 0)
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET closes_at=$1 WHERE id=$2", later, poll.ID.Value); err != nil {
		t.Fatal(err)
	}
	deadline = later
	expect(thread, now, 1)
	m.ActualStartedAt = &now
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	expect(thread, now, 0)
	media := pg.NewTelegramMedia(pool)
	b, err := media.TopicSchedule(ctx, id.Value, topic)
	if err != nil || b.MessageID != 0 || b.Enabled {
		t.Fatalf("unexpected new board: %v", err)
	}
	b.Enabled, b.MessageID, b.Media, b.Digest = true, 16, "rich_photo", "content"
	if err := media.SaveTopicSchedule(ctx, b, now); err != nil {
		t.Fatal(err)
	}
	due := func(when time.Time, n int) {
		t.Helper()
		rows, err := media.DueTopicSchedules(ctx, when)
		if err != nil || len(rows) != n || n > 0 && rows[0].MessageID != 16 {
			t.Fatalf("due %d want %d: %v", len(rows), n, err)
		}
	}
	due(now, 0)
	due(now.Add(time.Minute), 1)
	due(now.Add(time.Minute), 0)
	read, err := media.TopicSchedule(ctx, id.Value, topic)
	if err != nil || read.Media != b.Media || read.MessageID != b.MessageID || read.Digest != b.Digest || !read.Enabled {
		t.Fatal("board not persisted")
	}
	b.Enabled = false
	if err := media.SaveTopicSchedule(ctx, b, now); err != nil {
		t.Fatal(err)
	}
	due(now.Add(2*time.Minute), 0)
}

func TestTopicScheduleLeaseAcrossDeliveries(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	media := pg.NewTelegramMedia(pool)
	b, err := media.TopicSchedule(ctx, -883, 17)
	if err != nil {
		t.Fatal(err)
	}
	b.Enabled, b.MessageID, b.Media, b.Digest = true, 16, "rich_photo", "original"
	save := func(board common.TopicSchedule, at time.Time) {
		t.Helper()
		if err := media.SaveTopicSchedule(ctx, board, at); err != nil {
			t.Fatal(err)
		}
	}
	read := func() common.TopicSchedule {
		t.Helper()
		board, err := media.TopicSchedule(ctx, -883, 17)
		if err != nil {
			t.Fatal(err)
		}
		return board
	}
	save(b, now)
	type claim struct {
		rows []common.TopicSchedule
		err  error
	}
	race := func(at time.Time) common.TopicSchedule {
		t.Helper()
		results := make(chan claim, 3)
		for range 3 {
			go func() {
				rows, err := pg.NewTelegramMedia(pool).DueTopicSchedules(ctx, at)
				results <- claim{rows, err}
			}()
		}
		var all []common.TopicSchedule
		for range 3 {
			r := <-results
			if r.err != nil {
				t.Fatal(r.err)
			}
			all = append(all, r.rows...)
		}
		if len(all) != 1 || all[0].LeaseUntil == nil || !all[0].LeaseUntil.Equal(at.Add(time.Minute)) {
			t.Fatal("expected one dated lease")
		}
		return all[0]
	}
	first := race(now.Add(time.Minute))
	second := race(now.Add(2 * time.Minute))
	first.Digest, first.Enabled = "late", false
	save(first, now.Add(90*time.Second))
	if current := read(); !current.Enabled || current.Digest != "original" {
		t.Fatal("old lease disabled replacement")
	}
	second.Enabled, second.Digest, second.Media = true, "fresh", b.Media
	save(second, now.Add(121*time.Second))
	if current := read(); !current.Enabled || current.Digest != "fresh" {
		t.Fatal("current lease did not commit")
	}
	third := race(now.Add(181 * time.Second))
	b.Enabled = false
	save(b, now.Add(182*time.Second))
	third.Enabled = true
	save(third, now.Add(183*time.Second))
	if read().Enabled {
		t.Fatal("stale worker reactivated a stopped board")
	}
}
