package httpapi

import (
	"context"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type pendingReader struct {
	stubActive
	group common.ChatID
	until time.Time
	reads int
}

func (p *pendingReader) PredictionChats(context.Context, common.UserID, competition.GameCode, *common.ChatID, time.Time) ([]common.ChatID, error) {
	return []common.ChatID{p.group}, nil
}
func (p *pendingReader) PredictionsForChats(_ context.Context, _ common.UserID, _ competition.GameCode, groups []common.ChatID, now time.Time) ([]scoring.ActivePrediction, []scoring.OpenPrediction, error) {
	p.reads++
	topic := int64(17)
	open := scoring.OpenPrediction{PollPrices: scoring.PollPrices{MarketPrices: "provider", ModelPrices: "model", Source: "example", Rows: []scoring.PriceRow{{Score: "2:0", Model: "1.50", Market: "1.25"}}}, PointsMode: competition.PointsSeries, PendingPoll: scoring.PendingPoll{ChatID: groups[0], ClosesAt: p.until, MessageID: 42, TopicID: &topic}, Game: competition.GameCS2, Format: competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}}
	other, wrong, closed := open, open, open
	other.ChatID = common.ChatID{Value: -111}
	wrong.Game = competition.GameDota2
	closed.ClosesAt = now
	return p.active, []scoring.OpenPrediction{open, other, wrong, closed}, nil
}
func TestOpenPredictionsRequireLiveScopeAndDeadline(t *testing.T) {
	id := common.ChatID{Value: -1000000000883}
	now := time.Now()
	reader := &pendingReader{group: id, until: now.Add(time.Hour)}
	reader.active = []scoring.ActivePrediction{{ChatID: id, Game: competition.GameCS2}}
	authz := &testScheduleMembership{allowed: true}
	for i, granted := range []bool{true, false} {
		authz.allowed = granted
		rows, pending, err := activeView(t.Context(), reader, common.UserID{Value: 42}, scope{Game: competition.GameCS2}, authz, common.FixedClock(now))
		if err != nil || authz.calls != i+1 || reader.reads != 1 {
			t.Fatal("repeated membership check or unauthorized lookup")
		}
		if granted {
			if len(rows) != 1 || len(pending) != 1 || pending[0].Series != "BO2" || pending[0].PollURL != "https://t.me/c/883/17/42" {
				t.Fatal("missing link or stale selection")
			}
			if pending[0].ModelPrices != "model" || pending[0].MarketPrices != "provider" || len(pending[0].Rows) != 1 || pending[0].Source != "example" {
				t.Fatal("missing pre-vote prices")
			}
			if rule := pending[0].Scoring; rule == nil || rule.Mode != competition.PointsSeries || len(rule.Awards) != 2 || rule.Awards[0] != 2 {
				t.Fatal("missing BO2 scoring")
			}
		} else if len(rows)+len(pending) != 0 {
			t.Fatal("departed group exposed")
		}
	}
}

func TestOpenPredictionsKeepEarliestEightGroupsAfterMembershipCheck(t *testing.T) {
	now := time.Now().UTC()
	var groups []common.ChatID
	var polls []scoring.OpenPrediction
	for i := 1; i <= 9; i++ {
		id := common.ChatID{Value: -int64(i)}
		groups = append(groups, id)
		polls = append(polls, scoring.OpenPrediction{PendingPoll: scoring.PendingPoll{ChatID: id, ClosesAt: now.Add(time.Duration(i) * time.Minute)}})
	}
	last := polls[0]
	last.ClosesAt = now.Add(time.Hour)
	entries := openEntries(append(polls, last), scope{}, groups, now)
	if len(entries) != 9 || !entries[7].ClosesAt.Equal(polls[7].ClosesAt) || !entries[8].ClosesAt.Equal(last.ClosesAt) {
		t.Fatal("group limit dropped a later poll from an included group")
	}
}
