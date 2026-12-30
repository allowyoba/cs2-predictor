package app

import (
	"context"
	"fmt"
	"log/slog"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type electionMemory struct {
	election.Store
	ballots  map[string]election.Ballot
	released int
	saveErr  error
}

func electionKey(chat int64, year, round int) string {
	return fmt.Sprintf("%d:%d:%d", chat, year, round)
}
func (m *electionMemory) Find(_ context.Context, chat int64, year, round int) (*election.Ballot, error) {
	b, ok := m.ballots[electionKey(chat, year, round)]
	if !ok {
		return nil, nil
	}
	return &b, nil
}
func (m *electionMemory) Create(_ context.Context, b election.Ballot) (bool, error) {
	k := electionKey(b.ChatID, b.Year, b.Round)
	if _, ok := m.ballots[k]; ok {
		return false, nil
	}
	m.ballots[k] = b
	return true, nil
}
func (m *electionMemory) ClaimSend(context.Context, election.Ballot) (string, error) {
	return "attempt", nil
}
func (m *electionMemory) ReleaseSend(context.Context, election.Ballot, string) error {
	m.released++
	return nil
}
func (m *electionMemory) Sent(_ context.Context, b election.Ballot, _ string) error {
	if m.saveErr != nil {
		return m.saveErr
	}
	m.ballots[electionKey(b.ChatID, b.Year, b.Round)] = b
	return nil
}
func (m *electionMemory) Finish(_ context.Context, b election.Ballot) (bool, error) {
	k := electionKey(b.ChatID, b.Year, b.Round)
	if m.ballots[k].Finished {
		return false, nil
	}
	b.Finished = true
	m.ballots[k] = b
	return true, nil
}
func (m *electionMemory) CloseBallot(_ context.Context, id string, counts []int) (bool, error) {
	for k, b := range m.ballots {
		if b.PollID == id && !b.Closed && !b.Finished {
			b.Closed = true
			b.Counts = counts
			m.ballots[k] = b
			return true, nil
		}
	}
	return false, nil
}

type electionWire struct {
	opens, closes, presented int
	openErr                  error
	counts                   []int
}

func (w *electionWire) OpenElection(_ context.Context, _ chat.Settings, b election.Ballot) (string, int64, error) {
	w.opens++
	if w.openErr != nil {
		return "", 0, w.openErr
	}
	return fmt.Sprintf("poll-%d", b.Round), int64(b.Round), nil
}
func (w *electionWire) CloseElection(context.Context, election.Ballot) ([]int, error) {
	w.closes++
	return w.counts, nil
}
func (w *electionWire) PresentElection(context.Context, chat.Settings, election.Ballot) {
	w.presented++
}
func (w *electionWire) UnpinElection(context.Context, election.Ballot) {}
func electionTestService() (*ElectionService, *electionMemory, *electionWire, *fakeSyncOutbox) {
	store := &electionMemory{ballots: map[string]election.Ballot{}}
	wire := &electionWire{}
	out := &fakeSyncOutbox{}
	return &ElectionService{Chats: fakeChatsForCompletion{}, Store: store, Gateway: wire, Outbox: out, RunTx: identityTx, Clock: fixedClock{now: time.Date(2027, 1, 2, 12, 0, 0, 0, time.UTC)}, Switches: allNotificationsOn{}, Log: slog.Default()}, store, wire, out
}
func TestElectionWinnerIsAwardedOnce(t *testing.T) {
	s, store, wire, out := electionTestService()
	ctx := context.Background()
	b := election.Ballot{ChatID: -1, Year: 2026, Round: 1, PollID: "p", MessageID: 1, Deadline: s.Clock.Now().Add(-time.Minute), Candidates: []election.Candidate{{UserID: 1}, {UserID: 2}, {UserID: 3}}}
	_, _ = store.Create(ctx, b)
	wire.counts = []int{1, 4, 2}
	if err := s.advance(ctx, b); err != nil {
		t.Fatal(err)
	}
	saved, _ := store.Find(ctx, -1, 2026, 1)
	if !saved.Finished || saved.WinnerID == nil || *saved.WinnerID != 2 || len(out.enqueued) != 1 {
		t.Fatalf("winner: %+v out=%+v", saved, out.enqueued)
	}
	if err := s.advance(ctx, *saved); err != nil {
		t.Fatal(err)
	}
	if len(out.enqueued) != 1 {
		t.Fatal("duplicate award notification")
	}
}
func TestElectionRunoffAndEmptyVotes(t *testing.T) {
	for _, counts := range [][]int{{3, 3, 1}, {0, 0, 0}} {
		s, store, wire, _ := electionTestService()
		ctx := context.Background()
		wire.counts = counts
		b := election.Ballot{ChatID: -1, Year: 2026, Round: 1, PollID: "p", MessageID: 1, Deadline: s.Clock.Now().Add(-time.Minute), Candidates: []election.Candidate{{UserID: 1}, {UserID: 2}, {UserID: 3}}}
		_, _ = store.Create(ctx, b)
		if err := s.advance(ctx, b); err != nil {
			t.Fatal(err)
		}
		next, _ := store.Find(ctx, -1, 2026, 2)
		if counts[0] == 0 {
			if next != nil {
				t.Fatal("empty vote creates runoff")
			}
			continue
		}
		if next == nil || len(next.Candidates) != 2 {
			t.Fatalf("runoff: %+v", next)
		}
		if err := s.advance(ctx, *next); err != nil {
			t.Fatal(err)
		}
		next, _ = store.Find(ctx, -1, 2026, 2)
		if next.Deadline.Sub(s.Clock.Now()) != 24*time.Hour || wire.opens != 1 {
			t.Fatalf("runoff duration: %+v", next)
		}
		next.Closed = true
		next.Counts = []int{1, 1}
		if err := s.advance(ctx, *next); err != nil {
			t.Fatal(err)
		}
		next, _ = store.Find(ctx, -1, 2026, 2)
		if !next.Finished || next.WinnerID != nil {
			t.Fatalf("tied runoff award: %+v", next)
		}
	}
}
func TestElectionPreparationFreezesCandidatesAndDoesNotBackfill(t *testing.T) {
	s, store, _, _ := electionTestService()
	ctx := context.Background()
	rows := []scoring.UserStanding{}
	for i := int64(1); i <= 4; i++ {
		rows = append(rows, scoring.UserStanding{UserID: common.UserID{Value: i}, DisplayName: "A", Points: int(i), Predictions: 50, Tournaments: 3})
	}
	s.Scoring = &fakeScoringForCompletion{leaderboard: rows}
	settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Active: true}
	if err := s.prepare(ctx, settings, 2026); err != nil {
		t.Fatal(err)
	}
	b, _ := store.Find(ctx, -1, 2026, 1)
	if b == nil || len(b.Candidates) != 3 || b.Finished {
		t.Fatalf("prepared %+v", b)
	}
	s.Scoring = &fakeScoringForCompletion{}
	if err := s.prepare(ctx, settings, 2026); err != nil {
		t.Fatal(err)
	}
	frozen, _ := store.Find(ctx, -1, 2026, 1)
	if len(frozen.Candidates) != 3 {
		t.Fatal("snapshot changed")
	}
	if err := s.prepare(ctx, settings, 2025); err != nil {
		t.Fatal(err)
	}
	empty, _ := store.Find(ctx, -1, 2025, 1)
	if !empty.Finished {
		t.Fatal("insufficient candidates must not create poll")
	}
}

type electionSwitches struct {
	allNotificationsOn
	off bool
}

func (s electionSwitches) NotifySettings(context.Context, common.NotifyScope, int64) (map[string]bool, error) {
	if s.off {
		return map[string]bool{election.Kind: false}, nil
	}
	return nil, nil
}
func (m *electionMemory) Pending(context.Context) ([]election.Ballot, error) {
	var out []election.Ballot
	for _, b := range m.ballots {
		if !b.Finished {
			out = append(out, b)
		}
	}
	return out, nil
}
func TestElectionScheduleAndExplicitOff(t *testing.T) {
	for _, tc := range []struct {
		month     time.Month
		day, hour int
		off, want bool
	}{
		{time.December, 31, 23, false, false}, {time.January, 1, 13, false, false}, {time.January, 2, 11, false, false},
		{time.January, 2, 12, false, true}, {time.January, 7, 23, false, true}, {time.January, 8, 12, false, false}, {time.January, 2, 12, true, false},
	} {
		s, _, wire, _ := electionTestService()
		settings := chat.Settings{ChatID: common.ChatID{Value: -1}, Active: true, Timezone: "UTC"}
		s.Active = &fakeSyncChats{active: []chat.Settings{settings}}
		s.Chats = s.Active.(*fakeSyncChats)
		s.Lock = fakeClusterLock{}
		s.Clock = fixedClock{now: time.Date(2027, tc.month, tc.day, tc.hour, 0, 0, 0, time.UTC)}
		s.Switches = electionSwitches{off: tc.off}
		rows := []scoring.UserStanding{}
		for i := int64(1); i <= 3; i++ {
			rows = append(rows, scoring.UserStanding{UserID: common.UserID{Value: i}, Predictions: 50, Tournaments: 3})
		}
		s.Scoring = &fakeScoringForCompletion{leaderboard: rows}
		s.Dispatch(context.Background())
		s.Dispatch(context.Background())
		want := 0
		if tc.want {
			want = 1
		}
		if wire.opens != want {
			t.Fatalf("%+v opens=%d want=%d", tc, wire.opens, want)
		}
	}
}

func TestElectionAttemptOutcomes(t *testing.T) {
	for _, tc := range []struct {
		name             string
		send, save       error
		release, present int
	}{
		{"timeout", context.DeadlineExceeded, nil, 0, 0},
		{"refusal", election.ErrNotSent, nil, 1, 0},
		{"lost commit", nil, context.Canceled, 0, 0},
		{"saved", nil, nil, 0, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, round := range []int{1, 2} {
				s, store, wire, _ := electionTestService()
				wire.openErr, store.saveErr = tc.send, tc.save
				err := s.open(context.Background(), chat.Settings{Active: true, Timezone: "UTC"}, election.Ballot{ChatID: -1, Year: 2026, Round: round})
				if (err == nil) != (tc.present == 1) || wire.opens != 1 || wire.presented != tc.present || store.released != tc.release {
					t.Fatalf("round %d wrong attempt outcome: %v", round, err)
				}
			}
		})
	}
}
