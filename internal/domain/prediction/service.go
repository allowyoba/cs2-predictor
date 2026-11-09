package prediction

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

type Service struct {
	// PublicationAllowed is optional; false defers creation until a later sync.
	PublicationAllowed func(context.Context, competition.Match, common.ChatID) (bool, error)
	DeliveryLock       common.ClusterLock
	Metrics            common.BusinessObserver
	Odds               OddsPreparer
	repo               Repository
	gateway            Gateway
	clock              common.Clock
}

func NewService(repo Repository, gateway Gateway, clock common.Clock) *Service {
	return &Service{repo: repo, gateway: gateway, clock: clock}
}

// ChatParticipants passes through to the repository — exposed on Service so
// callers that only hold a *Service (the telegram adapter's moderator
// assignment screen) can list "the people who play here" without depending
// on the full Repository interface.
func (s *Service) ChatParticipants(ctx context.Context, chatID common.ChatID, since time.Time) ([]common.UserID, error) {
	return s.repo.ChatParticipants(ctx, chatID, since)
}

// Create reuses delivered polls and retries unsent drafts.
func (s *Service) Create(ctx context.Context, match competition.Match, chatID common.ChatID, topicID *int64) (Poll, error) {
	poll, _, err := s.Ensure(ctx, match, chatID, topicID)
	return poll, err
}

// Ensure reports whether this call delivered a new poll.
func (s *Service) Ensure(ctx context.Context, match competition.Match, chatID common.ChatID, topicID *int64) (resultPoll Poll, created bool, resultErr error) {
	start := time.Now()
	defer s.observeEnsure(start, &created, &resultErr)
	if !match.ParticipantsKnown() {
		return Poll{}, false, fmt.Errorf("both participants must be known")
	}
	if match.ScheduledAt == nil || !match.ScheduledAt.After(s.clock.Now()) {
		return Poll{}, false, fmt.Errorf("match must be scheduled in the future")
	}
	// Delivered polls need neither a delivery lock nor publication checks.
	if existing, err := s.repo.FindByMatchAndChat(ctx, match.ID, chatID); err != nil {
		return Poll{}, false, err
	} else if existing != nil && (existing.TelegramPollID != nil || existing.Status != PollOpen) {
		return *existing, false, nil
	}
	if s.DeliveryLock == nil {
		return s.ensure(ctx, match, chatID, topicID)
	}
	_, err := s.DeliveryLock.Execute(ctx, "cs2predictor:poll:"+match.ID.Value.String()+":"+chatID.String(), func(ctx context.Context) error {
		resultPoll, created, resultErr = s.ensure(ctx, match, chatID, topicID)
		return resultErr
	})
	return resultPoll, created, err
}

func (s *Service) ensure(ctx context.Context, match competition.Match, chatID common.ChatID, topicID *int64) (resultPoll Poll, created bool, resultErr error) {
	if !match.ParticipantsKnown() {
		return Poll{}, false, fmt.Errorf("both participants must be known")
	}
	now := s.clock.Now()
	if match.ScheduledAt == nil || !match.ScheduledAt.After(now) {
		return Poll{}, false, fmt.Errorf("match must be scheduled in the future")
	}

	if s.PublicationAllowed != nil {
		allowed, err := s.PublicationAllowed(ctx, match, chatID)
		if err != nil || !allowed {
			return Poll{}, false, err
		}
	}

	return s.ensureAllowed(ctx, match, chatID, topicID)
}

func (s *Service) ensureAllowed(ctx context.Context, match competition.Match, chatID common.ChatID, topicID *int64) (Poll, bool, error) {
	if existing, err := s.repo.FindByMatchAndChat(ctx, match.ID, chatID); err != nil {
		return Poll{}, false, err
	} else if existing != nil {
		if existing.TelegramPollID != nil || existing.Status != PollOpen {
			return *existing, false, nil
		}
		if !retryMatches(*existing, match) {
			return Poll{}, false, fmt.Errorf("unsent poll participants or format changed")
		}
		delivered, err := s.send(ctx, *existing)
		return delivered, err == nil, err
	}

	scores := match.Format.PossibleScores()
	if len(scores) < 2 || len(scores) > 12 {
		return Poll{}, false, fmt.Errorf("telegram polls support between 2 and 12 options")
	}

	options := make([]Option, len(scores))
	for i, score := range scores {
		options[i] = Option{Index: i, Score: score}
	}

	draft := Poll{
		ID:       common.NewPollID(),
		ChatID:   chatID,
		MatchID:  match.ID,
		TopicID:  topicID,
		Options:  options,
		Status:   PollOpen,
		ClosesAt: *match.ScheduledAt,
		// ParticipantsKnown (checked above) guarantees both are non-nil —
		// this is the exact match snapshot gateway.Send below renders the
		// poll's question and options from, so anchoring here is anchoring
		// to what the poll says, not to whatever the match record
		// happens to say later.
		FirstTeamID:  match.FirstTeam.ID,
		SecondTeamID: match.SecondTeam.ID,
	}

	if planner, ok := s.Odds.(OddsPolicyPreparer); ok {
		plan, err := planner.PreparePolicy(ctx, match, chatID)
		if err != nil || plan.Defer {
			return Poll{}, false, err
		}
		draft.OddsMode, draft.Odds, draft.OddsFinal = plan.Mode, plan.Snapshot, plan.Final
	} else if s.Odds != nil {
		var err error
		draft.Odds, err = s.Odds.PrepareOdds(ctx, match, chatID)
		if err != nil {
			return Poll{}, false, err
		}
	}
	stored, err := s.repo.SavePoll(ctx, draft)
	if err != nil {
		return Poll{}, false, err
	}

	delivered, err := s.send(ctx, stored)
	return delivered, err == nil, err
}

func (s *Service) send(ctx context.Context, stored Poll) (Poll, error) {
	sent, err := s.gateway.Send(ctx, stored)
	if err != nil {
		return Poll{}, err
	}
	stored.TelegramPollID = &sent.PollID
	stored.TelegramMessageID = &sent.MessageID
	stored.TopicID = sent.TopicID
	return s.repo.SavePoll(ctx, stored)
}
func retryMatches(p Poll, m competition.Match) bool {
	if (p.FirstTeamID != (common.TeamID{}) && p.FirstTeamID != m.FirstTeam.ID) || (p.SecondTeamID != (common.TeamID{}) && p.SecondTeamID != m.SecondTeam.ID) {
		return false
	}
	scores := m.Format.PossibleScores()
	if len(scores) != len(p.Options) {
		return false
	}
	for i, score := range scores {
		if p.Options[i].Score != score {
			return false
		}
	}
	return true
}

// RecordVote applies a Telegram poll_answer update. optionIds with anything
// other than exactly one valid option index is treated as a withdrawal
// (Telegram sends an empty list when the user retracts their vote); a
// single invalid index is silently dropped, leaving any prior vote intact.
// Both "poll not found" and "poll not open / already past closesAt" are
// silent no-ops.
func (s *Service) RecordVote(ctx context.Context, telegramPollID string, userID common.UserID, optionIDs []int, username *string, displayName string) (resultErr error) {
	start := time.Now()
	result := "accepted"
	defer func() {
		if resultErr != nil {
			result = "error"
		}
		count := 0
		if result == "accepted" || result == "withdrawn" {
			count = 1
		}
		s.observe("vote", result, start, count)
	}()
	poll, err := s.repo.FindByTelegramPollID(ctx, telegramPollID)
	if err != nil {
		return err
	}
	if poll == nil {
		result = "unknown_poll"
		return nil
	}
	now := s.clock.Now()
	if poll.Status != PollOpen || !now.Before(poll.ClosesAt) {
		result = "closed"
		return nil
	}

	if len(optionIDs) != 1 {
		result = "withdrawn"
		return s.repo.RemoveVote(ctx, poll.ID, userID)
	}

	option := optionIDs[0]
	valid := false
	for _, o := range poll.Options {
		if o.Index == option {
			valid = true
			break
		}
	}
	if !valid {
		result = "invalid_option"
		return nil
	}

	return s.repo.SaveVote(ctx, Vote{
		PollID:      poll.ID,
		UserID:      userID,
		OptionIndex: option,
		Username:    username,
		DisplayName: displayName,
		VotedAt:     now,
	})
}

// CloseDue closes every OPEN poll whose ClosesAt has passed, returning how
// many were processed. Idempotent: calling it again immediately afterward
// processes zero, since the repository no longer reports them as open+due.
// One poll's gateway failure doesn't stop the rest of this batch from
// being attempted — each poll is independent, and OpenPollsDue will report
// whichever ones are still open+due again on the next run — but every
// failure is preserved (joined) in the returned error so the caller still
// learns something went wrong rather than a silently partial run.
func (s *Service) CloseDue(ctx context.Context, at time.Time) (handled int, resultErr error) {
	start := time.Now()
	defer func() {
		result := "success"
		if resultErr != nil {
			result = "error"
		}
		s.observe("poll_close_due", result, start, handled)
	}()
	due, err := s.repo.OpenPollsDue(ctx, at)
	if err != nil {
		return 0, err
	}
	count := 0
	var errs []error
	for _, poll := range due {
		if err := s.close(ctx, poll); err != nil {
			errs = append(errs, fmt.Errorf("poll %s: %w", poll.ID.Value, err))
			continue
		}
		count++
	}
	return count, errors.Join(errs...)
}

// close only marks the poll CLOSED in the repository if the gateway call
// succeeded.
func (s *Service) close(ctx context.Context, poll Poll) error {
	if err := s.gateway.Close(ctx, poll); err != nil && !errors.Is(err, ErrPollMissingTelegramMessage) {
		return err
	}
	poll.Status = PollClosed
	_, err := s.repo.SavePoll(ctx, poll)
	return err
}

func (s *Service) CloseForRunningMatch(ctx context.Context, matchID common.MatchID) (int, error) {
	return s.closeMatching(ctx, matchID, PollClosed)
}

func (s *Service) CancelForMatch(ctx context.Context, matchID common.MatchID) (int, error) {
	return s.closeMatching(ctx, matchID, PollCancelled)
}

// closeMatching applies the same gateway-then-persist pattern as close():
// one poll's failure (gateway or persist) doesn't stop the rest of this
// batch from being attempted — see CloseDue's doc comment for why — with
// every failure preserved (joined) in the returned error.
func (s *Service) closeMatching(ctx context.Context, matchID common.MatchID, status PollStatus) (handled int, resultErr error) {
	start := time.Now()
	defer func() {
		result := "success"
		if resultErr != nil {
			result = "error"
		}
		s.observe("poll_close_match", result, start, handled)
	}()
	var polls []Poll
	var err error
	if status == PollCancelled {
		// A match can be cancelled after voting has already closed.
		polls, err = s.repo.PollsForMatch(ctx, matchID)
	} else {
		polls, err = s.repo.OpenPollsForMatch(ctx, matchID)
	}
	if err != nil {
		return 0, err
	}
	count := 0
	var errs []error
	for _, poll := range polls {
		if poll.Status == PollCancelled {
			continue
		}
		var gatewayErr error
		if status == PollCancelled {
			gatewayErr = s.gateway.Cancel(ctx, poll)
		} else {
			gatewayErr = s.gateway.Close(ctx, poll)
		}
		if gatewayErr != nil && !errors.Is(gatewayErr, ErrPollMissingTelegramMessage) {
			errs = append(errs, fmt.Errorf("poll %s: %w", poll.ID.Value, gatewayErr))
			continue
		}
		poll.Status = status
		if _, err := s.repo.SavePoll(ctx, poll); err != nil {
			errs = append(errs, fmt.Errorf("poll %s: %w", poll.ID.Value, err))
			continue
		}
		count++
	}
	return count, errors.Join(errs...)
}

// Reschedule updates only ClosesAt on every open poll for the match, keeping
// it OPEN and never touching Telegram — used when a match's scheduled time
// moves (POSTPONED handling) instead of cancelling the poll outright.
func (s *Service) Reschedule(ctx context.Context, matchID common.MatchID, closesAt time.Time) (handled int, resultErr error) {
	start := time.Now()
	defer func() {
		result := "success"
		if resultErr != nil {
			result = "error"
		}
		s.observe("poll_reschedule", result, start, handled)
	}()
	polls, err := s.repo.OpenPollsForMatch(ctx, matchID)
	if err != nil {
		return 0, err
	}
	count := 0
	for _, poll := range polls {
		poll.ClosesAt = closesAt
		if _, err := s.repo.SavePoll(ctx, poll); err != nil {
			return count, err
		}
		count++
	}
	return count, nil
}

func (s *Service) observe(op, result string, start time.Time, count int) {
	if s.Metrics != nil {
		s.Metrics.RecordBusiness(op, result, time.Since(start), count)
	}
}

func (s *Service) observeEnsure(start time.Time, created *bool, resultErr *error) {
	result := "reused"
	if *created {
		result = "created"
	}
	if *resultErr != nil {
		result = "error"
	}
	count := 0
	if *created {
		count = 1
	}
	s.observe("poll_ensure", result, start, count)
}

// PublishedPoll returns the message backing a match in this chat, if sent.
func (s *Service) PublishedPoll(ctx context.Context, matchID common.MatchID, chatID common.ChatID) (*Poll, error) {
	poll, err := s.repo.FindByMatchAndChat(ctx, matchID, chatID)
	if err != nil {
		return nil, err
	}
	if poll == nil || poll.TelegramMessageID == nil || poll.Status == PollCancelled {
		return nil, nil
	}
	return poll, nil
}

// ObserveClosed records Telegram's own closure before the periodic sweep.
func (s *Service) ObserveClosed(ctx context.Context, telegramPollID string) error {
	poll, err := s.repo.FindByTelegramPollID(ctx, telegramPollID)
	if err != nil {
		return err
	}
	if poll == nil || poll.Status != PollOpen {
		return nil
	}
	poll.Status = PollClosed
	_, err = s.repo.SavePoll(ctx, *poll)
	return err
}
