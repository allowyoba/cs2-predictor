//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestPollScheduleEditsRemainBoundToCurrentDelivery(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	at := time.Now().UTC().Truncate(time.Second)
	later := at.Add(time.Hour)
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run(`UPDATE esport_match SET scheduled_at=$1 WHERE id=$2`, later, match.ID.Value)
	run(`INSERT INTO telegram_chat(id,title,locale,timezone,active)
		SELECT -3000-n,'Test','EN','UTC',n<>6 FROM generate_series(1,7) n`)
	id := common.NewPollID()
	run(`INSERT INTO match_poll(id,chat_id,match_id,topic_id,telegram_poll_id,telegram_message_id,status,closes_at,bot_managed_deadline)
		VALUES ($1,-883,$2,7,'managed',42,'OPEN',$3,true),
		(gen_random_uuid(),-3001,$2,NULL,NULL,NULL,'OPEN',$3,true),
		(gen_random_uuid(),-3002,$2,NULL,'legacy',44,'OPEN',$3,false),
		(gen_random_uuid(),-3003,$2,NULL,'ended',45,'CLOSED',$3,true),
		(gen_random_uuid(),-3004,$2,NULL,'cancelled',46,'CANCELLED',$3,true),
		(gen_random_uuid(),-3005,$2,NULL,'expired',47,'OPEN',$4,true),
		(gen_random_uuid(),-3006,$2,NULL,'inactive',48,'OPEN',$3,true),
		(gen_random_uuid(),-3007,$2,NULL,'no-message',NULL,'OPEN',$3,true)`, id.Value, match.ID.Value, later, at)
	store := pg.NewPollMessageRepository(pool)
	outbox := pg.NewOutbox(pool)
	kind := common.PollMessageSchedule
	read := func(when time.Time) *common.PollMessage {
		t.Helper()
		res, err := store.PollMessage(ctx, id, kind, when)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	queue := func() {
		t.Helper()
		if err := store.QueuePollSchedules(ctx, match.ID, at); err != nil {
			t.Fatal(err)
		}
	}
	ack := func(m *common.PollMessage) {
		t.Helper()
		if err := store.MarkPollMessageDelivered(ctx, *m, kind, m.ReplyID); err != nil {
			t.Fatal(err)
		}
	}
	rollback := errors.New("roll back schedule")
	err := pg.RunInTx(ctx, pool, func(tx context.Context) error {
		if err := store.QueuePollSchedules(tx, match.ID, at); err != nil {
			return err
		}
		return rollback
	})
	events, pendingErr := outbox.Pending(ctx, 30)
	if !errors.Is(err, rollback) || read(at) != nil || pendingErr != nil || len(events) != 0 {
		t.Fatal("rolled back schedule was visible")
	}
	queue()
	events, err = outbox.Pending(ctx, 30)
	if err != nil || len(events) != 1 || events[0].Type != common.PollScheduleEvent || events[0].AggregateID != id.Value.String() {
		t.Fatalf("expected one edit for a managed open delivered poll, got %d: %v", len(events), err)
	}
	var target common.PollMessageNotification
	if json.Unmarshal([]byte(events[0].Payload), &target) != nil || target.PollID != id.Value.String() || target.ChatID != -883 {
		t.Fatal("wrong schedule destination")
	}
	first := read(at)
	if first == nil || first.ReplyID != 42 || first.TopicID == nil || *first.TopicID != 7 || first.TelegramPollID != "managed" ||
		first.VotingClosed || first.ScheduledAt == nil || !first.ScheduledAt.Equal(later) || first.MessageID != nil {
		t.Fatal("lost original delivery or effective time")
	}
	run(`UPDATE match_poll SET first_team_id=$2,second_team_id=$3 WHERE id=$1`, id.Value, match.SecondTeam.ID.Value, match.FirstTeam.ID.Value)
	if read(at).ScheduledAt == nil {
		t.Fatal("team order change hid the schedule")
	}
	run(`DELETE FROM match_team WHERE match_id=$1 AND position=2`, match.ID.Value)
	if read(at).ScheduledAt != nil {
		t.Fatal("time shown for changed opponents")
	}
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	if !read(later).VotingClosed {
		t.Error("expired poll still offered voting")
	}
	run(`UPDATE esport_match SET scheduled_at=NULL,status='POSTPONED' WHERE id=$1`, match.ID.Value)
	queue()
	ack(first)
	second := read(at)
	if second == nil || second.MessageID != nil || second.ScheduledAt != nil || second.VotingClosed || !second.QueuedAt.After(first.QueuedAt) {
		t.Fatal("a late acknowledgement hid a postponement")
	}
	ack(second)
	if done := read(at); done.MessageID == nil || *done.MessageID != 42 {
		t.Error("lost acknowledged edit")
	}
	run(`UPDATE esport_match SET status='NOT_STARTED',scheduled_at=$1 WHERE id=$2`, later.Add(time.Hour), match.ID.Value)
	queue()
	if state := read(at); state.ScheduledAt != nil || state.MessageID != nil {
		t.Error("stale voting deadline shown")
	}
	run(`UPDATE esport_match SET scheduled_at=$1,actual_started_at=$2 WHERE id=$3`, later, at, match.ID.Value)
	if !read(at).VotingClosed {
		t.Error("missed early start")
	}
	run(`UPDATE esport_match SET actual_started_at=NULL WHERE id=$1`, match.ID.Value)
	inFlight := read(at)
	repo := pg.NewPredictionRepository(pool)
	repo.OnSaved = store.PollSaved
	svc := prediction.NewService(repo, nil, common.FixedClock(at))
	if err := svc.ObserveClosed(ctx, "managed"); err != nil {
		t.Fatal(err)
	}
	ack(inFlight)
	closed := read(at)
	if closed == nil || !closed.VotingClosed || closed.MessageID != nil || !closed.QueuedAt.After(inFlight.QueuedAt) {
		t.Fatal("closure did not supersede in-flight edit")
	}
	ack(closed)
	queue()
	if read(at).MessageID == nil {
		t.Error("closed poll rescheduled")
	}
	run(`UPDATE telegram_chat SET active=false WHERE id=-883`)
	if read(at) != nil {
		t.Error("inactive destination available")
	}
	if pending, err := outbox.Pending(ctx, 30); err != nil || len(pending) != 0 {
		t.Fatal("inactive destination retained undelivered edits")
	}
}
