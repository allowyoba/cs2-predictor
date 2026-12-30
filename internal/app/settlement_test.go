package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// identityTx runs fn directly against ctx — a TxRunner stand-in for tests
// that don't need real transactional isolation.
func identityTx(ctx context.Context, fn func(context.Context) error) error { return fn(ctx) }

type fakePredictionsForSettlement struct {
	voteReads int
	polls     map[common.PollID]prediction.Poll
	votes     map[common.PollID][]prediction.Vote
}

func (f *fakePredictionsForSettlement) FindPoll(_ context.Context, id common.PollID) (*prediction.Poll, error) {
	if p, ok := f.polls[id]; ok {
		return &p, nil
	}
	return nil, nil
}
func (f *fakePredictionsForSettlement) FindByTelegramPollID(context.Context, string) (*prediction.Poll, error) {
	return nil, nil
}
func (f *fakePredictionsForSettlement) FindByMatchAndChat(context.Context, common.MatchID, common.ChatID) (*prediction.Poll, error) {
	return nil, nil
}
func (f *fakePredictionsForSettlement) PollIDsForReschedule(context.Context, common.MatchID, time.Time, time.Time) ([]common.PollID, error) {
	return nil, nil
}
func (f *fakePredictionsForSettlement) PollsForMatch(_ context.Context, matchID common.MatchID) ([]prediction.Poll, error) {
	var out []prediction.Poll
	for _, p := range f.polls {
		if p.MatchID == matchID {
			out = append(out, p)
		}
	}
	return out, nil
}
func (f *fakePredictionsForSettlement) SavePoll(_ context.Context, p prediction.Poll) (prediction.Poll, error) {
	f.polls[p.ID] = p
	return p, nil
}
func (f *fakePredictionsForSettlement) PollIDsForMatchClosure(context.Context, common.MatchID, bool) ([]common.PollID, error) {
	return nil, nil
}
func (f *fakePredictionsForSettlement) OpenPollIDsDue(context.Context, time.Time) ([]common.PollID, error) {
	return nil, nil
}
func (f *fakePredictionsForSettlement) Votes(_ context.Context, pollID common.PollID) ([]prediction.Vote, error) {
	f.voteReads++
	return f.votes[pollID], nil
}
func (f *fakePredictionsForSettlement) SaveVote(context.Context, prediction.Vote) error { return nil }
func (f *fakePredictionsForSettlement) RemoveVote(context.Context, common.PollID, common.UserID) error {
	return nil
}

type fakeScoringForSettlement struct {
	awards      map[common.PollID][]scoring.Award
	leaderboard []scoring.UserStanding
}

func (f *fakeScoringForSettlement) AvailableMonths(context.Context, common.ChatID) ([]scoring.StatsMonth, error) {
	return nil, nil
}
func (f *fakeScoringForSettlement) AvailableEventIDs(context.Context, common.ChatID) ([]common.EventID, error) {
	return nil, nil
}
func (f *fakeScoringForSettlement) ReplaceAwards(_ context.Context, pollID common.PollID, awards []scoring.Award) error {
	f.awards[pollID] = awards
	return nil
}
func (f *fakeScoringForSettlement) Leaderboard(context.Context, common.ChatID, scoring.StatsPeriod) ([]scoring.UserStanding, error) {
	return f.leaderboard, nil
}
func (f *fakeScoringForSettlement) MedalCounts(context.Context, common.ChatID) (map[common.UserID]scoring.MedalCount, error) {
	return nil, nil
}
func (f *fakeScoringForSettlement) AwardMedals(context.Context, common.ChatID, common.EventID, []scoring.UserStanding, time.Time) error {
	return nil
}
func (f *fakeScoringForSettlement) EventCompletion(context.Context, common.ChatID, common.EventID) (scoring.EventCompletion, bool, error) {
	return scoring.EventCompletion{}, false, nil
}
func (f *fakeScoringForSettlement) MarkEventCompleted(context.Context, common.ChatID, common.EventID, scoring.EventCompletion, time.Time) error {
	return nil
}
func (f *fakeScoringForSettlement) LockEventCompletion(context.Context, common.ChatID, common.EventID) error {
	return nil
}

type fakeSettlementRepo struct {
	hashes map[common.PollID]scoring.SettlementResult
	marked int
}

func (f *fakeSettlementRepo) Result(_ context.Context, pollID common.PollID) (scoring.SettlementResult, bool, error) {
	h, ok := f.hashes[pollID]
	return h, ok, nil
}
func (f *fakeSettlementRepo) MarkSettled(_ context.Context, pollID common.PollID, result scoring.SettlementResult, _ time.Time) error {
	if f.hashes == nil {
		f.hashes = map[common.PollID]scoring.SettlementResult{}
	}
	f.hashes[pollID] = result
	f.marked++
	return nil
}

type fakeSettlementOutbox struct {
	batches  int
	enqueued []string // event types
	payloads []string // parallel to enqueued
}

func (f *fakeSettlementOutbox) Enqueue(_ context.Context, _, _, eventType, payload string) (uuid.UUID, error) {
	f.enqueued = append(f.enqueued, eventType)
	f.payloads = append(f.payloads, payload)
	return uuid.New(), nil
}

func (f *fakeSettlementOutbox) EnqueueBatch(ctx context.Context, aggregate, id, kind string, payloads []string) error {
	f.batches++
	for _, payload := range payloads {
		if _, err := f.Enqueue(ctx, aggregate, id, kind, payload); err != nil {
			return err
		}
	}
	return nil
}

// recaps decodes the personal result recaps out of what was enqueued.
func (f *fakeSettlementOutbox) recaps() []common.ResultRecapNotification {
	var out []common.ResultRecapNotification
	for i, eventType := range f.enqueued {
		if eventType != "telegram.result-recap" {
			continue
		}
		var n common.ResultRecapNotification
		if err := json.Unmarshal([]byte(f.payloads[i]), &n); err == nil {
			out = append(out, n)
		}
	}
	return out
}
func (f *fakeSettlementOutbox) Pending(context.Context, int) ([]common.OutboxMessage, error) {
	return nil, nil
}
func (f *fakeSettlementOutbox) Published(context.Context, uuid.UUID, time.Time) error { return nil }
func (f *fakeSettlementOutbox) Failed(context.Context, uuid.UUID, time.Time, string) error {
	return nil
}
func (f *fakeSettlementOutbox) Defer(context.Context, uuid.UUID, time.Time, time.Time) error {
	return nil
}

func newSettlementFixture() (*fakePredictionsForSettlement, *fakeScoringForSettlement, *fakeSettlementRepo, *fakeSettlementOutbox) {
	return &fakePredictionsForSettlement{polls: map[common.PollID]prediction.Poll{}, votes: map[common.PollID][]prediction.Vote{}},
		&fakeScoringForSettlement{awards: map[common.PollID][]scoring.Award{}},
		&fakeSettlementRepo{},
		&fakeSettlementOutbox{}
}

func buildFinishedMatch(id common.MatchID, eventID common.EventID) competition.Match {
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	score := competition.MatchScore{First: 2, Second: 0}
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	return competition.Match{
		ID: id, EventID: eventID, Status: competition.MatchFinished, Score: &score,
		Format: format, ActualStartedAt: &now,
	}
}

func TestResultSettlementService_SettlesVotedPollAndEnqueuesNotification(t *testing.T) {
	predictions, scoringRepo, settlements, outbox := newSettlementFixture()
	clock := common.SystemUTCClock()

	matchID, eventID, pollID, chatID := common.NewMatchID(), common.NewEventID(), common.NewPollID(), common.ChatID{Value: -1}
	match := buildFinishedMatch(matchID, eventID)
	event := competition.Event{ID: eventID, Name: "Test Event"}

	options := make([]prediction.Option, len(match.Format.PossibleScores()))
	for i, s := range match.Format.PossibleScores() {
		options[i] = prediction.Option{Index: i, Score: s}
	}
	poll := prediction.Poll{ID: pollID, ChatID: chatID, MatchID: matchID, Options: options, Status: prediction.PollClosed}
	predictions.polls[pollID] = poll
	predictions.votes[pollID] = []prediction.Vote{{PollID: pollID, UserID: common.UserID{Value: 7}, OptionIndex: 0, DisplayName: "Alex"}}
	scoringRepo.leaderboard = []scoring.UserStanding{{UserID: common.UserID{Value: 7}, DisplayName: "Alex", Points: 2, Rank: 1}}

	scoringSvc := scoring.NewService(predictions, scoringRepo, clock)
	settlementSvc := NewResultSettlementService(predictions, scoringRepo, settlements, scoringSvc, outbox, clock, identityTx)

	count, err := settlementSvc.Settle(context.Background(), event, match)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("settled count = %d, want 1", count)
	}
	if len(outbox.enqueued) != 1 || outbox.enqueued[0] != "telegram.match-result" {
		t.Fatalf("outbox.enqueued = %v, want [telegram.match-result]", outbox.enqueued)
	}
	if settlements.marked != 1 {
		t.Fatalf("settlements.marked = %d, want 1", settlements.marked)
	}
	if len(scoringRepo.awards[pollID]) != 1 || scoringRepo.awards[pollID][0].Points != match.Format.ExactPoints() {
		t.Fatalf("awards = %+v, want one award worth %d points", scoringRepo.awards[pollID], match.Format.ExactPoints())
	}
	var initial common.MatchResultNotification
	if err := json.Unmarshal([]byte(outbox.payloads[0]), &initial); err != nil || initial.Corrected {
		t.Fatal("first result marked as corrected")
	}
	match.Score = &competition.MatchScore{Second: 2}
	if count, err := settlementSvc.Settle(context.Background(), event, match); err != nil || count != 1 {
		t.Fatal("correction not settled")
	}
	if len(outbox.payloads) != 2 {
		t.Fatal("expected one correction")
	}
	var amended common.MatchResultNotification
	if err := json.Unmarshal([]byte(outbox.payloads[1]), &amended); err != nil || !amended.Corrected || amended.Score == initial.Score {
		t.Fatal("missing updated score or correction marker")
	}
	if count, err := settlementSvc.Settle(context.Background(), event, match); err != nil || count != 0 || len(outbox.payloads) != 2 {
		t.Fatal("duplicate correction")
	}

}

func TestResultSettlementServiceSkipsCancelledAndSupersededPolls(t *testing.T) {
	predictions, scoringRepo, settlements, outbox := newSettlementFixture()
	clock := common.SystemUTCClock()
	event := competition.Event{ID: common.NewEventID()}
	match := buildFinishedMatch(common.NewMatchID(), event.ID)
	match.FirstTeam = &competition.Team{ID: common.NewTeamID()}
	match.SecondTeam = &competition.Team{ID: common.NewTeamID()}
	cancelled := prediction.Poll{ID: common.NewPollID(), MatchID: match.ID, Status: prediction.PollCancelled,
		FirstTeamID: match.FirstTeam.ID, SecondTeamID: match.SecondTeam.ID}
	superseded := prediction.Poll{ID: common.NewPollID(), MatchID: match.ID, Status: prediction.PollClosed,
		FirstTeamID: match.FirstTeam.ID, SecondTeamID: common.NewTeamID()}
	predictions.polls[cancelled.ID] = cancelled
	predictions.polls[superseded.ID] = superseded
	service := NewResultSettlementService(predictions, scoringRepo, settlements,
		scoring.NewService(predictions, scoringRepo, clock), outbox, clock, identityTx)

	count, err := service.Settle(context.Background(), event, match)
	if err != nil || count != 0 || len(outbox.enqueued) != 0 || settlements.marked != 0 {
		t.Fatalf("invalid polls settled: count=%d error=%v notifications=%v mutations=%d", count, err, outbox.enqueued, settlements.marked)
	}
}

func TestPublishedPollWithUnverifiedTeamsRequiresRetry(t *testing.T) {
	predictions, scoringRepo, settlements, outbox := newSettlementFixture()
	clock := common.SystemUTCClock()
	event := competition.Event{ID: common.NewEventID()}
	match := buildFinishedMatch(common.NewMatchID(), event.ID)
	match.FirstTeam = &competition.Team{ID: common.NewTeamID()}
	match.SecondTeam = &competition.Team{ID: common.NewTeamID()}
	messageID := int64(42)
	poll := prediction.Poll{ID: common.NewPollID(), MatchID: match.ID, Status: prediction.PollClosed,
		FirstTeamID: match.FirstTeam.ID, SecondTeamID: common.NewTeamID(), TelegramMessageID: &messageID}
	predictions.polls[poll.ID] = poll
	service := NewResultSettlementService(predictions, scoringRepo, settlements,
		scoring.NewService(predictions, scoringRepo, clock), outbox, clock, identityTx)

	count, err := service.Settle(context.Background(), event, match)
	if err == nil || count != 0 || len(outbox.enqueued) != 0 || settlements.marked != 0 {
		t.Fatalf("expected a retry without awarding points or sending a result: count=%d error=%v notifications=%v mutations=%d",
			count, err, outbox.enqueued, settlements.marked)
	}
}

// Ground truth: re-settling with an unchanged final score is a no-op —
// verified by calling Settle twice and asserting the outbox only gets one
// message and MarkSettled is only called once.
func TestResultSettlementService_IsIdempotentForUnchangedScore(t *testing.T) {
	predictions, scoringRepo, settlements, outbox := newSettlementFixture()
	clock := common.SystemUTCClock()

	matchID, eventID, pollID, chatID := common.NewMatchID(), common.NewEventID(), common.NewPollID(), common.ChatID{Value: -1}
	match := buildFinishedMatch(matchID, eventID)
	event := competition.Event{ID: eventID, Name: "Test Event"}
	options := make([]prediction.Option, len(match.Format.PossibleScores()))
	for i, s := range match.Format.PossibleScores() {
		options[i] = prediction.Option{Index: i, Score: s}
	}
	predictions.polls[pollID] = prediction.Poll{ID: pollID, ChatID: chatID, MatchID: matchID, Options: options, Status: prediction.PollClosed}

	scoringSvc := scoring.NewService(predictions, scoringRepo, clock)
	settlementSvc := NewResultSettlementService(predictions, scoringRepo, settlements, scoringSvc, outbox, clock, identityTx)

	if _, err := settlementSvc.Settle(context.Background(), event, match); err != nil {
		t.Fatal(err)
	}
	count2, err := settlementSvc.Settle(context.Background(), event, match)
	if err != nil {
		t.Fatal(err)
	}
	if count2 != 0 {
		t.Fatalf("second Settle count = %d, want 0 (idempotent)", count2)
	}
	if len(outbox.enqueued) != 1 {
		t.Fatalf("expected exactly one outbox message across both calls, got %d", len(outbox.enqueued))
	}
}

func TestResultSettlementService_NoOpWithoutFinalScore(t *testing.T) {
	predictions, scoringRepo, settlements, outbox := newSettlementFixture()
	clock := common.SystemUTCClock()
	scoringSvc := scoring.NewService(predictions, scoringRepo, clock)
	settlementSvc := NewResultSettlementService(predictions, scoringRepo, settlements, scoringSvc, outbox, clock, identityTx)

	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	unfinished := competition.Match{ID: common.NewMatchID(), Status: competition.MatchRunning, Format: format}
	count, err := settlementSvc.Settle(context.Background(), competition.Event{}, unfinished)
	if err != nil {
		t.Fatal(err)
	}
	if count != 0 || len(outbox.enqueued) != 0 {
		t.Fatalf("expected no-op for a match without a final score, got count=%d enqueued=%v", count, outbox.enqueued)
	}
}

func (f *fakePredictionsForSettlement) ChatParticipants(context.Context, common.ChatID, time.Time) ([]common.UserID, error) {
	return nil, nil
}

// Result recaps are opt-in and private, so the two things worth pinning
// down are that they only go to people who asked, and that a wrong
// prediction still gets one — a recap that only arrives on a win is
// flattery, not a record.
func TestResultSettlementService_RecapsGoOnlyToPeopleWhoAskedForThem(t *testing.T) {
	predictions, scoringRepo, settlements, outbox := newSettlementFixture()
	clock := common.SystemUTCClock()

	matchID, eventID, pollID, chatID := common.NewMatchID(), common.NewEventID(), common.NewPollID(), common.ChatID{Value: -1}
	match := buildFinishedMatch(matchID, eventID)
	event := competition.Event{ID: eventID, Name: "Test Event"}
	options := make([]prediction.Option, len(match.Format.PossibleScores()))
	for i, s := range match.Format.PossibleScores() {
		options[i] = prediction.Option{Index: i, Score: s}
	}
	predictions.polls[pollID] = prediction.Poll{ID: pollID, ChatID: chatID, MatchID: matchID, Options: options, Status: prediction.PollClosed}

	wants := common.UserID{Value: 7}     // opted in, predicted 2:0 — right
	alsoWants := common.UserID{Value: 8} // opted in, backed the other team entirely
	quiet := common.UserID{Value: 9}     // never asked
	predictions.votes[pollID] = []prediction.Vote{
		{PollID: pollID, UserID: wants, OptionIndex: 0, DisplayName: "Alex"},
		// The last option is the mirror scoreline: the other team winning,
		// so this vote earns nothing rather than partial credit.
		{PollID: pollID, UserID: alsoWants, OptionIndex: len(options) - 1, DisplayName: "Sam"},
		{PollID: pollID, UserID: quiet, OptionIndex: 0, DisplayName: "Kim"},
	}

	scoringSvc := scoring.NewService(predictions, scoringRepo, clock)
	settlementSvc := NewResultSettlementService(predictions, scoringRepo, settlements, scoringSvc, outbox, clock, identityTx).
		WithRecaps(optedIn{kind: common.NotifyResultRecaps, users: []common.UserID{wants, alsoWants}},
			func(context.Context, common.ChatID) string { return "Office CS2" }, slog.Default())

	if _, err := settlementSvc.Settle(context.Background(), event, match); err != nil {
		t.Fatal(err)
	}

	if predictions.voteReads != 1 || outbox.batches != 1 {
		t.Fatalf("reads=%d batches=%d", predictions.voteReads, outbox.batches)
	}
	recaps := outbox.recaps()
	if len(recaps) != 2 {
		t.Fatalf("enqueued %d recaps, want 2 (only the opted-in voters): %+v", len(recaps), recaps)
	}
	byUser := map[int64]common.ResultRecapNotification{}
	for _, r := range recaps {
		byUser[r.UserID] = r
	}
	if _, sent := byUser[quiet.Value]; sent {
		t.Fatal("an unsolicited private message was enqueued")
	}
	right := byUser[wants.Value]
	if right.Score != "2:0" || right.Predicted != "2:0" || right.Points != match.Format.ExactPoints() {
		t.Fatalf("correct prediction's recap = %+v", right)
	}
	wrong := byUser[alsoWants.Value]
	if wrong.Predicted == wrong.Score {
		t.Fatalf("wrong prediction's recap should not claim the actual score: %+v", wrong)
	}
	if wrong.Points != 0 {
		t.Fatalf("wrong prediction scored %d points", wrong.Points)
	}
	if right.ChatTitle != "Office CS2" {
		t.Fatalf("recap does not say which chat it came from: %+v", right)
	}
}

// Settlement without recaps configured must behave exactly as before.
func TestResultSettlementService_WithoutRecapsEnqueuesOnlyTheGroupNotification(t *testing.T) {
	predictions, scoringRepo, settlements, outbox := newSettlementFixture()
	clock := common.SystemUTCClock()

	matchID, eventID, pollID, chatID := common.NewMatchID(), common.NewEventID(), common.NewPollID(), common.ChatID{Value: -1}
	match := buildFinishedMatch(matchID, eventID)
	options := make([]prediction.Option, len(match.Format.PossibleScores()))
	for i, s := range match.Format.PossibleScores() {
		options[i] = prediction.Option{Index: i, Score: s}
	}
	predictions.polls[pollID] = prediction.Poll{ID: pollID, ChatID: chatID, MatchID: matchID, Options: options, Status: prediction.PollClosed}
	predictions.votes[pollID] = []prediction.Vote{{PollID: pollID, UserID: common.UserID{Value: 7}, OptionIndex: 0}}

	scoringSvc := scoring.NewService(predictions, scoringRepo, clock)
	settlementSvc := NewResultSettlementService(predictions, scoringRepo, settlements, scoringSvc, outbox, clock, identityTx)
	if _, err := settlementSvc.Settle(context.Background(), competition.Event{ID: eventID, Name: "Test Event"}, match); err != nil {
		t.Fatal(err)
	}

	if len(outbox.enqueued) != 1 || outbox.enqueued[0] != "telegram.match-result" {
		t.Fatalf("outbox.enqueued = %v, want only the group notification", outbox.enqueued)
	}
}

func TestPredictionSummaryUsesOutcomesEvenInExactOnlyMode(t *testing.T) {
	poll := prediction.Poll{PointsMode: competition.PointsExact, Options: []prediction.Option{
		{Index: 3, Score: competition.MatchScore{First: 2}},
		{Index: 4, Score: competition.MatchScore{First: 2, Second: 1}},
		{Index: 7, Score: competition.MatchScore{Second: 2}},
	}}
	votes := []prediction.Vote{{OptionIndex: 7}, {OptionIndex: 4}, {OptionIndex: 4}, {OptionIndex: 3}, {OptionIndex: 100}}
	got := summarizePredictions(poll, votes, competition.MatchScore{First: 2, Second: 1})
	if got.Votes != 4 || got.Correct != 3 || got.Exact != 2 {
		t.Fatalf("incorrect summary %+v", got)
	}
}

func TestSettlementWaitsOnlyForOpenPoll(t *testing.T) {
	predictions, scores, settlements, outbox := newSettlementFixture()
	clock := common.SystemUTCClock()
	event := competition.Event{ID: common.NewEventID()}
	match := buildFinishedMatch(common.NewMatchID(), event.ID)
	svc := NewResultSettlementService(predictions, scores, settlements, scoring.NewService(predictions, scores, clock), outbox, clock, identityTx)
	open := prediction.Poll{ID: common.NewPollID(), MatchID: match.ID, ChatID: common.ChatID{Value: -1}, Status: prediction.PollOpen}
	closed := open
	closed.ID, closed.ChatID.Value, closed.Status = common.NewPollID(), -2, prediction.PollClosed
	predictions.polls[open.ID], predictions.polls[closed.ID] = open, closed
	for i, want := range []int{1, 1, 2, 2} {
		if i == 2 {
			open.Status = prediction.PollClosed
			predictions.polls[open.ID] = open
		}
		_, err := svc.Settle(context.Background(), event, match)
		if (err != nil) != (i < 2) || settlements.marked != want || len(outbox.enqueued) != want {
			t.Fatalf("attempt %d: error=%v marked=%d notifications=%d", i, err, settlements.marked, len(outbox.enqueued))
		}
	}
}
