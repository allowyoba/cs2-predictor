//go:build integration

package postgres_test

import (
	"context"
	"maps"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestAwardReplacementIsAtomicAndRefreshesStandings(t *testing.T) {
	pool, ctx, other := pendingPollFixture(t)
	var poll common.PollID
	var event common.EventID
	err := pool.QueryRow(ctx, `UPDATE esport_match m SET status='FINISHED',first_score=2,second_score=0
	 FROM match_poll p WHERE p.match_id=m.id AND p.telegram_poll_id='prior-reminder'
	 RETURNING p.id,m.event_id`).Scan(&poll.Value, &event.Value)
	if err != nil {
		t.Fatal(err)
	}
	repo := pg.NewScoringRepository(pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	award := func(user int64, points int) scoring.Award {
		a := scoring.Award{PollID: poll, UserID: common.UserID{Value: user}, AwardedAt: now, Points: points, Kind: scoring.AwardOutcome}
		if points == 2 {
			a.Kind = scoring.AwardExactScore
		}
		return a
	}
	first, second, third := award(101, 2), award(102, 1), award(103, 2)
	side := award(102, 2)
	side.PollID = other
	if err := repo.ReplaceAwards(ctx, other, []scoring.Award{side}); err != nil {
		t.Fatal(err)
	}
	verify := func(winner common.UserID, awards ...scoring.Award) {
		t.Helper()
		expected := map[common.UserID]int{}
		for _, a := range awards {
			expected[a.UserID] = a.Points
		}
		got, err := repo.PollAwardPoints(ctx, poll)
		if err != nil || !maps.Equal(got, expected) {
			t.Fatalf("incorrect poll snapshot: %v", err)
		}
		sibling, err := repo.PollAwardPoints(ctx, other)
		if err != nil || len(sibling) != 1 || sibling[side.UserID] != 2 {
			t.Fatal("another poll changed")
		}
		for _, read := range []func(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error){repo.Leaderboard, repo.SettlementRanks} {
			ranks, err := read(ctx, common.ChatID{Value: -883}, scoring.ForEvent(event))
			if err != nil || len(ranks) != 3 {
				t.Fatalf("missing standings: %v", err)
			}
			if len(awards) > 0 && (ranks[0].UserID != winner || ranks[0].ExactPredictions != 1) {
				t.Fatal("stale leaderboard")
			}
			for _, r := range ranks {
				if r.Points != expected[r.UserID] || r.Predictions != 1 {
					t.Fatal("unexpected points or duplicated vote")
				}
			}
		}
	}
	if err := repo.ReplaceAwards(ctx, poll, []scoring.Award{first, second}); err != nil {
		t.Fatal(err)
	}
	verify(first.UserID, first, second)
	for _, bad := range [][]scoring.Award{{third, award(104, 1)}, {third, third}, {third, side}, {third, award(101, -1)}} {
		if err := repo.ReplaceAwards(ctx, poll, bad); err == nil {
			t.Fatal("invalid batch succeeded")
		}
		verify(first.UserID, first, second)
	}
	second.Points = 0
	for range 2 {
		if err := repo.ReplaceAwards(ctx, poll, []scoring.Award{second, third}); err != nil {
			t.Fatal(err)
		}
		verify(third.UserID, second, third)
	}
	if err := repo.ReplaceAwards(ctx, poll, nil); err != nil {
		t.Fatal(err)
	}
	verify(common.UserID{})
}
