//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/election"
	"testing"
	"time"
)

func TestAnnualElectionPersistenceAndFinalAward(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewElectionRepository(pool)
	if _, err := pool.Exec(ctx, `INSERT INTO telegram_chat(id,title) VALUES(-123,'Annual chat')`); err != nil {
		t.Fatal(err)
	}
	b := election.Ballot{ChatID: -123, Year: 2026, Round: 1, Candidates: []election.Candidate{{UserID: 1, Name: "A"}, {UserID: 2, Name: "B"}, {UserID: 3, Name: "C"}}, Deadline: time.Now().Add(time.Hour)}
	if ok, err := repo.Create(ctx, b); err != nil || !ok {
		t.Fatalf("create %v %v", ok, err)
	}
	if ok, err := repo.Create(ctx, b); err != nil || ok {
		t.Fatalf("duplicate %v %v", ok, err)
	}
	b.PollID = "annual-1"
	b.MessageID = 42
	token, claimErr := repo.ClaimSend(ctx, b)
	if claimErr != nil || token == "" {
		t.Fatal("claim", claimErr)
	}
	assertPollDeliveryState(t, ctx, pool, "annual_poll_reserved", 1)
	replacement := pg.NewElectionRepository(pool)
	if again, err := replacement.ClaimSend(ctx, b); err != nil || again != "" {
		t.Fatal("second owner acquired in-flight ballot", err)
	}
	if pending, err := replacement.Pending(ctx); err != nil || len(pending) != 0 {
		t.Fatal("uncertain ballot returned to queue", err)
	}
	if err := repo.ReleaseSend(ctx, b, token); err != nil {
		t.Fatal(err)
	}
	stale := token
	token, claimErr = replacement.ClaimSend(ctx, b)
	if claimErr != nil || token == "" || token == stale {
		t.Fatal("missing replacement claim", claimErr)
	}
	if err := repo.ReleaseSend(ctx, b, stale); err == nil {
		t.Fatal("stale release")
	}
	if err := repo.Sent(ctx, b, stale); err == nil {
		t.Fatal("stale receipt")
	}
	if err := repo.Sent(ctx, b, token); err != nil {
		t.Fatal(err)
	}
	if err := repo.Sent(ctx, b, token); err != nil {
		t.Fatal(err)
	}
	assertPollDeliveryState(t, ctx, pool, "annual_poll_reserved", 0)
	var checks int
	var scheduled bool
	err := pool.QueryRow(ctx, `SELECT count(*),coalesce(bool_and(next_attempt_at=$2::timestamptz+interval '2 minutes'
	    AND payload='{"chatId":-123,"messageId":42,"topic":null}'::jsonb),false) FROM outbox_event
	    WHERE aggregate_id=$1 AND event_type='telegram.annual-election-check'`, b.PollID, b.Deadline).Scan(&checks, &scheduled)
	if err != nil || checks != 1 || !scheduled {
		t.Fatal("expected one deferred annual verification", err)
	}
	if pending, err := repo.Pending(ctx); err != nil || len(pending) != 0 {
		t.Fatal("a queued verification should not also be closed by the scheduler", err)
	}
	current, err := repo.FindByPollID(ctx, b.PollID)
	if err != nil || current == nil || current.ChatID != b.ChatID || current.MessageID != b.MessageID || current.Closed {
		t.Fatalf("unexpected published ballot: %v", err)
	}
	for _, values := range [][]int{nil, {1, 2}, {1, -1, 2}, {1, 1, 1, 1}} {
		if ok, err := repo.CloseBallot(ctx, b.PollID, values); err != nil || ok {
			t.Fatalf("invalid result accepted: %v", err)
		}
	}
	if ok, err := repo.CloseBallot(ctx, b.PollID, []int{3, 1, 0}); err != nil || !ok {
		t.Fatalf("closure: %v", err)
	}
	if ok, err := repo.CloseBallot(ctx, b.PollID, []int{0, 2, 2}); err != nil || ok {
		t.Fatalf("second closure: %v", err)
	}
	saved, err := repo.Find(ctx, b.ChatID, b.Year, 1)
	if err != nil || !saved.Closed || saved.Counts[0] != 3 {
		t.Fatalf("closed snapshot: %+v %v", saved, err)
	}
	if pending, err := repo.Pending(ctx); err != nil || len(pending) != 1 || !pending[0].Closed {
		t.Fatal("a confirmed ballot should be ready for the scheduler", err)
	}
	winner := int64(1)
	saved.WinnerID = &winner
	if ok, err := repo.Finish(ctx, *saved); err != nil || !ok {
		t.Fatalf("finish %v %v", ok, err)
	}
	if ok, err := repo.Finish(ctx, *saved); err != nil || ok {
		t.Fatalf("double finish %v %v", ok, err)
	}
	awards, err := repo.Awards(ctx, 1)
	if err != nil || len(awards) != 1 || awards[0].Year != 2026 {
		t.Fatalf("awards %+v %v", awards, err)
	}
	awards, err = repo.Awards(ctx, 2)
	if err != nil || len(awards) != 0 {
		t.Fatalf("loser awards %+v %v", awards, err)
	}
	pending, err := repo.Pending(ctx)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending %+v %v", pending, err)
	}
}
