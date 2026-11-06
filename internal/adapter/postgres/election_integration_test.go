//go:build integration

package postgres_test

import (
	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/domain/election"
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
	if err := repo.Sent(ctx, b); err != nil {
		t.Fatal(err)
	}
	if err := repo.Observe(ctx, b.PollID, 10, true, []int{3, 1, 0}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Observe(ctx, b.PollID, 9, false, []int{0, 0, 0}); err != nil {
		t.Fatal(err)
	}
	if err := repo.Observe(ctx, b.PollID, 11, false, []int{1, 1, 0}); err != nil {
		t.Fatal(err)
	}
	saved, err := repo.Find(ctx, b.ChatID, b.Year, 1)
	if err != nil || !saved.Closed || saved.Counts[0] != 3 {
		t.Fatalf("closed snapshot: %+v %v", saved, err)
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
