//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestEventReactionRecovery(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewCompetitionRepository(pool)
	id := common.NewEventID()
	event := competition.Event{ID: id, Game: competition.GameDota2, Provider: "PANDASCORE", ExternalID: "recover", Name: "fixture", Status: competition.EventUpcoming}
	abort := errors.New("abort")
	save := func(ctx context.Context) error {
		if _, err := repo.SaveEvent(ctx, event); err != nil {
			return err
		}
		return repo.QueueEventReaction(ctx, id, false)
	}
	err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
		if err := save(ctx); err != nil {
			return err
		}
		return abort
	})
	if !errors.Is(err, abort) {
		t.Fatal(err)
	}
	if got, err := repo.FindEvent(ctx, id); err != nil || got != nil {
		t.Fatal("commit after abort", err)
	}
	if err := pg.RunInTx(ctx, pool, save); err != nil {
		t.Fatal(err)
	}
	claim := func(want bool) int64 {
		got, closing, rev, err := repo.ClaimEventReaction(ctx)
		if err != nil || got != id || closing != want || rev == 0 {
			t.Fatal("claim", err)
		}
		return rev
	}
	empty := func() {
		if _, _, rev, err := repo.ClaimEventReaction(ctx); err != nil || rev != 0 {
			t.Fatal("unexpected claim", err)
		}
	}
	expire := func() {
		if _, err := pool.Exec(ctx, "UPDATE event_reaction SET due_at=now()-interval '1 second' WHERE event_id=$1", id.Value); err != nil {
			t.Fatal(err)
		}
	}
	old := claim(false)
	empty()
	expire()
	repo = pg.NewCompetitionRepository(pool)
	current := claim(false)
	if err := repo.FinishEventReaction(ctx, id, old, true); err == nil {
		t.Fatal("accepted expired lease")
	}
	if err := repo.QueueEventReaction(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishEventReaction(ctx, id, current, true); err == nil {
		t.Fatal("lost completion")
	}
	for range 8 {
		if err := repo.FinishEventReaction(ctx, id, claim(true), false); err != nil {
			t.Fatal(err)
		}
		empty()
		expire()
	}
	empty()
	if err := repo.QueueEventReaction(ctx, id, true); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishEventReaction(ctx, id, claim(true), true); err != nil {
		t.Fatal(err)
	}
	empty()
}
