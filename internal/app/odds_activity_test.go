package app

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"log/slog"
	"testing"
	"time"
)

type oddsActivityFake struct{}

func (oddsActivityFake) OddsLeaderboard(context.Context, common.ChatID, common.EventID) ([]scoring.UserStanding, error) {
	return []scoring.UserStanding{{UserID: common.UserID{Value: 42}, DisplayName: "Separate", Rank: 1, Points: 1500, Predictions: 1}}, nil
}
func (f oddsActivityFake) OddsLeaderboardPeriod(ctx context.Context, id common.ChatID, _ scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	return f.OddsLeaderboard(ctx, id, common.EventID{})
}
func TestOddsOnlyActivityGetsTournamentAndMonthlyReports(t *testing.T) {
	ctx := context.Background()
	id := common.NewEventID()
	catalog := &fakeCatalogForCompletion{matches: map[common.EventID][]competition.Match{id: {newMatch(competition.MatchFinished)}}}
	outbox := newTestOutboxForCompletion()
	repo := &fakeScoringForCompletion{}
	completion := NewEventCompletionService(catalog, &fakeSubsForCompletion{chats: []common.ChatID{{Value: -1}}}, fakeChatsForCompletion{}, repo, nil, outbox, common.SystemUTCClock(), identityTx, slog.Default()).WithSwitches(allNotificationsOn{})
	completion.Odds = oddsActivityFake{}
	if err := completion.Complete(ctx, competition.Event{ID: id}); err != nil {
		t.Fatal(err)
	}
	if len(outbox.enqueued) != 1 || outbox.enqueued[0] != "telegram.event-finished" {
		t.Fatalf("odds-only event report: %v", outbox.enqueued)
	}
	scheduler, digests, _ := newDigestScheduler(t, atLocal(t, time.April, 1, 21), nil)
	scheduler.Odds = oddsActivityFake{}
	scheduler.Dispatch(ctx)
	if len(digests.enqueued) != 1 {
		t.Fatalf("odds-only digest: %v", digests.enqueued)
	}
}
