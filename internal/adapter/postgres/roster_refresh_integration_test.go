//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestRosterRefreshAcrossProcesses(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	events := []common.EventID{m.EventID, m.EventID}
	type response struct {
		teams []competition.Team
		err   error
	}
	replies := make(chan response, 3)
	for range 3 {
		go func() {
			batch, err := pg.NewRosterRepository(pool).ClaimRosterTeams(ctx, events, 1, time.Minute)
			replies <- response{batch[competition.GameCS2], err}
		}()
	}
	var claimed []competition.Team
	for range 3 {
		reply := <-replies
		if reply.err != nil {
			t.Fatal(reply.err)
		}
		claimed = append(claimed, reply.teams...)
	}
	if len(claimed) != 1 || claimed[0].ExternalID == "" {
		t.Fatal("expected a single team", len(claimed))
	}
	fresh := pg.NewRosterRepository(pool)
	next := func(limit, want int) []competition.Team {
		t.Helper()
		batch, err := fresh.ClaimRosterTeams(ctx, events, limit, time.Minute)
		if err != nil || len(batch[competition.GameCS2]) != want {
			t.Fatal("unexpected batch", len(batch[competition.GameCS2]), err)
		}
		return batch[competition.GameCS2]
	}
	next(1, 0)
	expire := func() {
		if _, err := pool.Exec(ctx, "UPDATE roster_refresh SET next_at=now()-interval '1 second'"); err != nil {
			t.Fatal(err)
		}
	}
	expire()
	if next(1, 1)[0].ID == claimed[0].ID {
		t.Fatal("starved second team")
	}
	expire()
	both := next(60, 2)
	if both[0].ID == both[1].ID || both[0].ID != claimed[0].ID {
		t.Fatal("rotation or duplicate")
	}
	expire()
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET status='FINISHED' WHERE id=$1", m.ID.Value); err != nil {
		t.Fatal(err)
	}
	next(60, 0)
}
