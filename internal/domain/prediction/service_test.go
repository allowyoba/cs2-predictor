package prediction

import (
	"context"
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type inMemoryRepo struct {
	polls map[common.PollID]Poll
	votes map[[2]string]Vote // key: pollID.String()+userID
}

func newInMemoryRepo() *inMemoryRepo {
	return &inMemoryRepo{polls: map[common.PollID]Poll{}, votes: map[[2]string]Vote{}}
}

func voteKey(pollID common.PollID, userID common.UserID) [2]string {
	return [2]string{pollID.Value.String(), userID.String()}
}

func (r *inMemoryRepo) FindPoll(_ context.Context, id common.PollID) (*Poll, error) {
	if p, ok := r.polls[id]; ok {
		return &p, nil
	}
	return nil, nil
}
func (r *inMemoryRepo) FindByTelegramPollID(_ context.Context, telegramPollID string) (*Poll, error) {
	for _, p := range r.polls {
		if p.TelegramPollID != nil && *p.TelegramPollID == telegramPollID {
			cp := p
			return &cp, nil
		}
	}
	return nil, nil
}
func (r *inMemoryRepo) FindByMatchAndChat(_ context.Context, matchID common.MatchID, chatID common.ChatID) (*Poll, error) {
	for _, p := range r.polls {
		if p.MatchID == matchID && p.ChatID == chatID {
			cp := p
			return &cp, nil
		}
	}
	return nil, nil
}
func (r *inMemoryRepo) PollIDsForReschedule(_ context.Context, matchID common.MatchID, closesAt, now time.Time) ([]common.PollID, error) {
	var out []common.PollID
	for _, p := range r.polls {
		if p.MatchID == matchID && canReschedule(p, closesAt, now) {
			out = append(out, p.ID)
		}
	}
	return out, nil
}
func (r *inMemoryRepo) PollsForMatch(_ context.Context, matchID common.MatchID) ([]Poll, error) {
	var out []Poll
	for _, p := range r.polls {
		if p.MatchID == matchID {
			out = append(out, p)
		}
	}
	return out, nil
}
func (r *inMemoryRepo) SavePoll(_ context.Context, poll Poll) (Poll, error) {
	r.polls[poll.ID] = poll
	return poll, nil
}
func (r *inMemoryRepo) PollIDsForMatchClosure(_ context.Context, id common.MatchID, includeClosed bool) ([]common.PollID, error) {
	var ids []common.PollID
	for _, p := range r.polls {
		if p.MatchID == id && (p.Status == PollOpen || (includeClosed && p.Status == PollClosed)) {
			ids = append(ids, p.ID)
		}
	}
	return ids, nil
}
func (r *inMemoryRepo) OpenPollIDsDue(_ context.Context, at time.Time) ([]common.PollID, error) {
	var out []common.PollID
	for _, p := range r.polls {
		if p.Status == PollOpen && !p.ClosesAt.After(at) {
			out = append(out, p.ID)
		}
	}
	return out, nil
}
func (r *inMemoryRepo) Votes(_ context.Context, pollID common.PollID) ([]Vote, error) {
	var out []Vote
	for k, v := range r.votes {
		if k[0] == pollID.Value.String() {
			out = append(out, v)
		}
	}
	return out, nil
}
func (r *inMemoryRepo) SaveVote(_ context.Context, vote Vote) error {
	r.votes[voteKey(vote.PollID, vote.UserID)] = vote
	return nil
}
func (r *inMemoryRepo) RemoveVote(_ context.Context, pollID common.PollID, userID common.UserID) error {
	delete(r.votes, voteKey(pollID, userID))
	return nil
}

type stubGateway struct {
	closed    int
	cancelled int
	// failAfter, if > 0, makes the (closed+cancelled)'th call to
	// Close/Cancel return failErr instead of succeeding — used to test
	// that a batch aborts partway through on a gateway failure.
	failAfter int
	failErr   error
}

func (g *stubGateway) Send(context.Context, Poll) (SentPoll, error) {
	return SentPoll{PollID: "tg-poll", MessageID: 42}, nil
}
func (g *stubGateway) Close(context.Context, Poll) error {
	g.closed++
	if g.failAfter > 0 && g.closed+g.cancelled == g.failAfter {
		return g.failErr
	}
	return nil
}
func (g *stubGateway) Cancel(context.Context, Poll) error {
	g.cancelled++
	if g.failAfter > 0 && g.closed+g.cancelled == g.failAfter {
		return g.failErr
	}
	return nil
}

func testMatch(scheduledAt time.Time) competition.Match {
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	return competition.Match{
		ID:          common.NewMatchID(),
		EventID:     common.NewEventID(),
		ExternalID:  "m1",
		FirstTeam:   &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "a"},
		SecondTeam:  &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "b"},
		ScheduledAt: &scheduledAt,
		Status:      competition.MatchNotStarted,
		Format:      format,
	}
}

// A repeat vote replaces the
// previous vote; withdrawal (empty option list) removes it entirely.
func TestRecordVote_LatestVoteReplacesPreviousAndWithdrawalRemoves(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	repo := newInMemoryRepo()
	clock := common.FixedClock(now)
	gateway := &stubGateway{}
	svc := NewService(repo, gateway, clock)

	match := testMatch(now.Add(time.Hour))
	poll, err := svc.Create(context.Background(), match, common.ChatID{Value: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}

	user := common.UserID{Value: 7}
	username := "alex"
	if err := svc.RecordVote(context.Background(), "tg-poll", user, []int{0}, &username, "Alex"); err != nil {
		t.Fatal(err)
	}
	if err := svc.RecordVote(context.Background(), "tg-poll", user, []int{2}, &username, "Alex"); err != nil {
		t.Fatal(err)
	}
	votes, _ := repo.Votes(context.Background(), poll.ID)
	if len(votes) != 1 || votes[0].OptionIndex != 2 {
		t.Fatalf("expected single vote with optionIndex=2, got %+v", votes)
	}

	if err := svc.RecordVote(context.Background(), "tg-poll", user, []int{}, &username, "Alex"); err != nil {
		t.Fatal(err)
	}
	votes, _ = repo.Votes(context.Background(), poll.ID)
	if len(votes) != 0 {
		t.Fatalf("expected withdrawal to remove the vote, got %+v", votes)
	}
}

func TestCreate_FailsWhenParticipantMissing(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	repo := newInMemoryRepo()
	svc := NewService(repo, &stubGateway{}, common.FixedClock(now))

	match := testMatch(now.Add(time.Minute))
	match.SecondTeam = nil
	if _, err := svc.Create(context.Background(), match, common.ChatID{Value: -1}, nil); err == nil {
		t.Fatal("expected error when a participant is missing")
	}
}

// Ground truth: CloseDue is idempotent — a second call at the same "now"
// processes zero and the gateway's Close is invoked exactly once total.
func TestCloseDue_IsIdempotent(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	repo := newInMemoryRepo()
	gateway := &stubGateway{}
	svc := NewService(repo, gateway, common.FixedClock(now.Add(-time.Minute)))

	match := testMatch(now)
	if _, err := svc.Create(context.Background(), match, common.ChatID{Value: -1}, nil); err != nil {
		t.Fatal(err)
	}

	count1, err := svc.CloseDue(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	count2, err := svc.CloseDue(context.Background(), now)
	if err != nil {
		t.Fatal(err)
	}
	if count1 != 1 || count2 != 0 {
		t.Fatalf("expected (1, 0), got (%d, %d)", count1, count2)
	}
	if gateway.closed != 1 {
		t.Fatalf("expected gateway.Close called once, got %d", gateway.closed)
	}
}

// One poll's gateway failure must not stop CloseDue from attempting the
// rest of the due batch: a second due poll (a different match/chat) still
// gets closed, and the failure is still reported (joined) rather than
// silently swallowed.
func TestCloseDue_ContinuesPastAGatewayFailureAndJoinsTheError(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	repo := newInMemoryRepo()
	failure := errors.New("telegram unavailable")
	gateway := &stubGateway{failAfter: 1, failErr: failure}
	svc := NewService(repo, gateway, common.FixedClock(now.Add(-time.Minute)))

	matchA := testMatch(now)
	matchB := testMatch(now)
	if _, err := svc.Create(context.Background(), matchA, common.ChatID{Value: -1}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), matchB, common.ChatID{Value: -2}, nil); err != nil {
		t.Fatal(err)
	}

	count, err := svc.CloseDue(context.Background(), now)
	if !errors.Is(err, failure) {
		t.Fatalf("err = %v, want it to wrap %v", err, failure)
	}
	if count != 1 {
		t.Fatalf("count = %d, want 1 (the first poll fails, the second still gets closed)", count)
	}
}

func (r *inMemoryRepo) ChatParticipants(context.Context, common.ChatID, time.Time) ([]common.UserID, error) {
	return nil, nil
}

func TestCloseForRunningMatch_ClosesEveryOpenPollForTheMatch(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	repo := newInMemoryRepo()
	gateway := &stubGateway{}
	svc := NewService(repo, gateway, common.FixedClock(now))

	match := testMatch(now.Add(time.Hour))
	pollA, err := svc.Create(context.Background(), match, common.ChatID{Value: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	pollB, err := svc.Create(context.Background(), match, common.ChatID{Value: -2}, nil)
	if err != nil {
		t.Fatal(err)
	}

	count, err := svc.CloseForRunningMatch(context.Background(), match.ID)
	if err != nil {
		t.Fatal(err)
	}
	if count != 2 || gateway.closed != 2 {
		t.Fatalf("count=%d gateway.closed=%d, want 2 and 2", count, gateway.closed)
	}
	for _, id := range []common.PollID{pollA.ID, pollB.ID} {
		got, _ := repo.FindPoll(context.Background(), id)
		if got.Status != PollClosed {
			t.Fatalf("poll %v status = %s, want CLOSED", id, got.Status)
		}
	}
}

func TestCancelForMatch_CancelsEveryOpenPollForTheMatch(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	repo := newInMemoryRepo()
	gateway := &stubGateway{}
	svc := NewService(repo, gateway, common.FixedClock(now))

	match := testMatch(now.Add(time.Hour))
	poll, err := svc.Create(context.Background(), match, common.ChatID{Value: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}

	count, err := svc.CancelForMatch(context.Background(), match.ID)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 || gateway.cancelled != 1 || gateway.closed != 0 {
		t.Fatalf("count=%d cancelled=%d closed=%d, want 1, 1, 0", count, gateway.cancelled, gateway.closed)
	}
	got, _ := repo.FindPoll(context.Background(), poll.ID)
	if got.Status != PollCancelled {
		t.Fatalf("poll status = %s, want CANCELLED", got.Status)
	}
}

// A gateway failure partway through a batch aborts the rest: the polls
// already processed keep their new status, and the ones not yet reached
// stay untouched for the next scheduler tick to retry.
// One poll's gateway failure must not stop the rest of the batch: the other
// poll for this match still gets cancelled, and the failure is still
// reported (joined) rather than silently swallowed.
func TestCancelForMatch_ContinuesPastAGatewayFailureAndJoinsTheError(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	repo := newInMemoryRepo()
	failure := errors.New("telegram unavailable")
	gateway := &stubGateway{failAfter: 1, failErr: failure}
	svc := NewService(repo, gateway, common.FixedClock(now))

	match := testMatch(now.Add(time.Hour))
	// Two chats, two separate polls for the same match.
	if _, err := svc.Create(context.Background(), match, common.ChatID{Value: -1}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := svc.Create(context.Background(), match, common.ChatID{Value: -2}, nil); err != nil {
		t.Fatal(err)
	}

	count, err := svc.CancelForMatch(context.Background(), match.ID)
	if !errors.Is(err, failure) {
		t.Fatalf("err = %v, want it to wrap %v", err, failure)
	}
	if count != 1 {
		t.Fatalf("count = %d, want 1 (the first poll fails, the second still gets processed)", count)
	}
}

func TestReschedule_MovesClosesAtWithoutTouchingTelegram(t *testing.T) {
	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	repo := newInMemoryRepo()
	gateway := &stubGateway{}
	svc := NewService(repo, gateway, common.FixedClock(now))

	match := testMatch(now.Add(time.Hour))
	poll, err := svc.Create(context.Background(), match, common.ChatID{Value: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}

	newClose := now.Add(3 * time.Hour)
	count, err := svc.Reschedule(context.Background(), match.ID, newClose)
	if err != nil {
		t.Fatal(err)
	}
	if count != 1 {
		t.Fatalf("count = %d, want 1", count)
	}
	if gateway.closed != 0 || gateway.cancelled != 0 {
		t.Fatalf("Reschedule must never touch the gateway, got closed=%d cancelled=%d", gateway.closed, gateway.cancelled)
	}
	got, _ := repo.FindPoll(context.Background(), poll.ID)
	if got.Status != PollOpen {
		t.Fatalf("poll status = %s, want it to stay OPEN", got.Status)
	}
	if !got.ClosesAt.Equal(newClose) {
		t.Fatalf("ClosesAt = %v, want %v", got.ClosesAt, newClose)
	}
}

type retrySendGateway struct {
	stubGateway
	calls   int
	failure error
}

func (g *retrySendGateway) Send(_ context.Context, _ Poll) (SentPoll, error) {
	g.calls++
	if g.failure != nil {
		return SentPoll{}, g.failure
	}
	return SentPoll{PollID: "retry-poll", MessageID: 42}, nil
}
func TestCreateRetriesDraftWithoutDuplicatingDeliveredPoll(t *testing.T) {
	now := time.Now().UTC()
	repo := newInMemoryRepo()
	gateway := &retrySendGateway{failure: errors.New("temporary error")}
	service := NewService(repo, gateway, common.FixedClock(now))
	match := testMatch(now.Add(time.Hour))
	chat := common.ChatID{Value: -100}
	if _, err := service.Create(context.Background(), match, chat, nil); err == nil {
		t.Fatal("expected failure")
	}
	draft, err := repo.FindByMatchAndChat(context.Background(), match.ID, chat)
	if err != nil || draft == nil || draft.TelegramPollID != nil {
		t.Fatalf("draft: %+v %v", draft, err)
	}
	gateway.failure = nil
	retried, created, err := service.Ensure(context.Background(), match, chat, nil)
	if err != nil || !created || retried.ID != draft.ID || retried.TelegramPollID == nil {
		t.Fatalf("retry: %+v %v %v", retried, created, err)
	}
	if _, created, err := service.Ensure(context.Background(), match, chat, nil); err != nil || created {
		t.Fatalf("repeat: %v %v", created, err)
	}
	if gateway.calls != 2 || len(repo.polls) != 1 {
		t.Fatalf("calls=%d polls=%d", gateway.calls, len(repo.polls))
	}
}
func TestDraftRetryRejectsChangedParticipants(t *testing.T) {
	now := time.Now().UTC()
	repo := newInMemoryRepo()
	gateway := &retrySendGateway{failure: errors.New("temporary error")}
	service := NewService(repo, gateway, common.FixedClock(now))
	match := testMatch(now.Add(time.Hour))
	chat := common.ChatID{Value: -100}
	if _, err := service.Create(context.Background(), match, chat, nil); err == nil {
		t.Fatal("expected failure")
	}
	changed := *match.FirstTeam
	changed.ID = common.NewTeamID()
	match.FirstTeam = &changed
	gateway.failure = nil
	if _, err := service.Create(context.Background(), match, chat, nil); err == nil {
		t.Fatal("changed participants must not reuse the draft")
	}
	if gateway.calls != 1 {
		t.Fatal("an inconsistent poll was sent")
	}
}

type businessObservation struct {
	operation, result string
	items             int
}
type businessRecorder struct{ observations []businessObservation }

func (r *businessRecorder) RecordBusiness(op, result string, _ time.Duration, items int) {
	r.observations = append(r.observations, businessObservation{op, result, items})
}
func TestVoteMetricsDistinguishIgnoredAndAccepted(t *testing.T) {
	repo := newInMemoryRepo()
	metrics := &businessRecorder{}
	now := time.Now().UTC()
	pollID := "poll"
	id := common.NewPollID()
	repo.polls[id] = Poll{ID: id, TelegramPollID: &pollID, Status: PollOpen, ClosesAt: now.Add(time.Hour), Options: []Option{{Index: 0}}}
	svc := NewService(repo, nil, common.SystemUTCClock())
	svc.Metrics = metrics
	for _, tc := range []struct {
		id      string
		options []int
		want    string
	}{
		{"unknown", []int{0}, "unknown_poll"}, {pollID, []int{99}, "invalid_option"}, {pollID, []int{0}, "accepted"}, {pollID, nil, "withdrawn"},
	} {
		if err := svc.RecordVote(context.Background(), tc.id, common.UserID{Value: 42}, tc.options, nil, "test"); err != nil {
			t.Fatal(err)
		}
		got := metrics.observations[len(metrics.observations)-1]
		if got.result != tc.want {
			t.Fatalf("got %s want %s", got.result, tc.want)
		}
		if (tc.want == "unknown_poll" || tc.want == "invalid_option") && got.items != 0 {
			t.Fatal("ignored vote counted")
		}
	}
}

func TestEnsureDeliveredPollSkipsPublication(t *testing.T) {
	now := time.Now().UTC()
	service := NewService(newInMemoryRepo(), &stubGateway{}, common.FixedClock(now))
	match := testMatch(now.Add(time.Hour))
	chat := common.ChatID{Value: -100}
	if _, err := service.Create(context.Background(), match, chat, nil); err != nil {
		t.Fatal(err)
	}
	service.PublicationAllowed = func(context.Context, competition.Match, common.ChatID) (bool, error) {
		t.Fatal("delivered poll checked publication again")
		return false, nil
	}
	if _, created, err := service.Ensure(context.Background(), match, chat, nil); err != nil || created {
		t.Fatalf("created=%v err=%v", created, err)
	}
}

func TestCloseDueFinalizesUnsentDraft(t *testing.T) {
	now := time.Now().UTC()
	repo := newInMemoryRepo()
	poll := Poll{ID: common.NewPollID(), Status: PollOpen, ClosesAt: now.Add(-time.Hour)}
	repo.polls[poll.ID] = poll
	service := NewService(repo, &stubGateway{failAfter: 1, failErr: ErrPollMissingTelegramMessage}, common.FixedClock(now))
	if count, err := service.CloseDue(context.Background(), now); err != nil || count != 1 {
		t.Fatalf("closed=%d err=%v", count, err)
	}
	if repo.polls[poll.ID].Status != PollClosed {
		t.Fatal("draft remained open")
	}
}

func TestCancelForMatch_CancelsClosedPollOnce(t *testing.T) {
	ctx := context.Background()
	now := time.Now()
	repo := newInMemoryRepo()
	gateway := &stubGateway{}
	svc := NewService(repo, gateway, common.FixedClock(now))
	match := testMatch(now.Add(time.Hour))
	poll, err := svc.Create(ctx, match, common.ChatID{Value: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := svc.CloseForRunningMatch(ctx, match.ID); err != nil {
		t.Fatal(err)
	}
	if n, err := svc.CancelForMatch(ctx, match.ID); err != nil || n != 1 {
		t.Fatalf("cancel closed: count=%d err=%v", n, err)
	}
	if n, err := svc.CancelForMatch(ctx, match.ID); err != nil || n != 0 {
		t.Fatalf("repeat cancel: count=%d err=%v", n, err)
	}
	got, _ := repo.FindPoll(ctx, poll.ID)
	if got.Status != PollCancelled || gateway.cancelled != 1 {
		t.Fatalf("status=%s cancellations=%d", got.Status, gateway.cancelled)
	}
}

func TestObserveClosedTracksTelegramWithoutCallingGateway(t *testing.T) {
	repo := newInMemoryRepo()
	id := common.NewPollID()
	telegramID := "closed-by-telegram"
	repo.polls[id] = Poll{ID: id, TelegramPollID: &telegramID, Status: PollOpen}
	service := NewService(repo, nil, common.SystemUTCClock())
	if err := service.ObserveClosed(context.Background(), telegramID); err != nil {
		t.Fatal(err)
	}
	if err := service.ObserveClosed(context.Background(), telegramID); err != nil {
		t.Fatal(err)
	}
	if repo.polls[id].Status != PollClosed {
		t.Fatal("Telegram closure was not persisted")
	}
	if err := service.ObserveClosed(context.Background(), "unknown"); err != nil {
		t.Fatal(err)
	}
}

func TestCloseGoneMessageKeepsPublication(t *testing.T) {
	now := time.Now()
	repo := newInMemoryRepo()
	gateway := &stubGateway{failAfter: 1, failErr: ErrPollMessageGone}
	svc := NewService(repo, gateway, common.FixedClock(now))
	match := testMatch(now.Add(time.Hour))
	chat := common.ChatID{Value: -1}
	p, err := svc.Create(t.Context(), match, chat, nil)
	if err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		n, err := svc.CloseForRunningMatch(t.Context(), match.ID)
		if err != nil || n != 1-i {
			t.Fatalf("closed %d: %v", n, err)
		}
	}
	saved := repo.polls[p.ID]
	if !saved.TelegramMessageMissing || saved.Status != PollClosed || saved.TelegramMessageID == nil || saved.TelegramPollID == nil || gateway.closed != 1 {
		t.Fatal("lost poll identity or retried stop")
	}
	if link, err := svc.PublishedPoll(t.Context(), match.ID, chat); err != nil || link != nil {
		t.Fatal("missing message linked")
	}
	if _, created, err := svc.Ensure(t.Context(), match, chat, nil); err != nil || created {
		t.Fatal("missing message republished")
	}
}
