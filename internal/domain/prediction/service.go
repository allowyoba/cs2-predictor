package prediction

import (
	"context"
	"errors"
	"fmt"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

type Service struct {
	RequestPublication func(context.Context, competition.Match, common.ChatID, *int64) error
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
	} else if existing != nil && (existing.TelegramPollID != nil || existing.TelegramMessageID != nil || existing.Status != PollOpen) {
		return *existing, false, nil
	}
	if s.DeliveryLock == nil {
		return s.ensure(ctx, match, chatID, topicID)
	}
	held, err := s.DeliveryLock.Execute(ctx, "cs2predictor:poll:"+match.ID.Value.String()+":"+chatID.String(), func(ctx context.Context) error {
		resultPoll, created, resultErr = s.ensure(ctx, match, chatID, topicID)
		return resultErr
	})
	if !held && err == nil && common.IsQueuedDelivery(ctx) {
		return Poll{}, false, errors.New("poll publication busy")
	}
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

	if s.RequestPublication != nil {
		return Poll{}, false, s.RequestPublication(ctx, match, chatID, topicID)
	}
	return s.ensureAllowed(ctx, match, chatID, topicID)
}

func (s *Service) ensureAllowed(ctx context.Context, match competition.Match, chatID common.ChatID, topicID *int64) (Poll, bool, error) {
	if existing, err := s.repo.FindByMatchAndChat(ctx, match.ID, chatID); err != nil {
		return Poll{}, false, err
	} else if existing != nil {
		if existing.TelegramPollID != nil || existing.TelegramMessageID != nil || existing.Status != PollOpen {
			return *existing, false, nil
		}
		delivered, err := s.send(ctx, *existing, &match, topicID)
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

	delivered, err := s.send(ctx, stored, nil, topicID)
	return delivered, err == nil, err
}

func (s *Service) send(ctx context.Context, stored Poll, retry *competition.Match, topicID *int64) (delivered Poll, err error) {
	err = s.withCurrentPoll(ctx, stored.ID, func(ctx context.Context, poll Poll) error {
		if poll.Status != PollOpen || poll.TelegramPollID != nil || poll.TelegramMessageID != nil {
			return errors.New("poll is no longer available for publication")
		}
		if retry != nil {
			if err := s.refreshDraft(ctx, &poll, *retry, topicID); err != nil {
				return err
			}
		}
		if !s.clock.Now().Before(poll.ClosesAt) {
			return errors.New("poll is no longer available for publication")
		}
		allowed, err := s.matchAllowsVoting(ctx, poll, s.clock.Now())
		if err != nil {
			return err
		}
		if !allowed {
			return errors.New("match is no longer open for voting")
		}
		if err := s.prepareInstant(ctx, &poll); err != nil {
			return err
		}
		poll.BotManagedDeadline = true
		sent, err := s.gateway.Send(ctx, poll)
		if err != nil {
			return err
		}
		poll.TelegramPollID = &sent.PollID
		poll.TelegramMessageID = &sent.MessageID
		if len(sent.OptionPersistentIDs) == len(poll.Options) {
			for i, id := range sent.OptionPersistentIDs {
				poll.Options[i].PersistentID = id
			}
		}
		poll.TopicID = sent.TopicID
		delivered, err = s.repo.SavePoll(ctx, poll)
		if err != nil {
			return err
		}
		s.replayAfterPublication(ctx, delivered)
		return nil
	})
	return delivered, err
}

func (s *Service) refreshDraft(ctx context.Context, poll *Poll, match competition.Match, topic *int64) error {
	if !retryMatches(*poll, match) || match.ScheduledAt == nil {
		return errors.New("poll draft no longer matches fixture")
	}
	if repo, ok := s.repo.(interface {
		RefreshPollDraft(context.Context, common.PollID, time.Time, *int64) (competition.PointsMode, error)
	}); ok {
		mode, err := repo.RefreshPollDraft(ctx, poll.ID, *match.ScheduledAt, topic)
		if err != nil {
			return err
		}
		poll.PointsMode = mode
	}
	poll.ClosesAt = *match.ScheduledAt
	poll.TopicID = topic
	return nil
}

type pollStateRepository interface {
	WithPollLock(context.Context, common.PollID, func(context.Context) error) error
	MatchAllowsVoting(context.Context, common.MatchID, time.Time) (bool, error)
	TrackVote(context.Context, common.PollID, common.UserID, *int, time.Time) error
}

func (s *Service) withCurrentPoll(ctx context.Context, id common.PollID, action func(context.Context, Poll) error) error {
	run := func(ctx context.Context) error {
		poll, err := s.repo.FindPoll(ctx, id)
		if err != nil || poll == nil {
			return err
		}
		return action(ctx, *poll)
	}
	if repo, ok := s.repo.(pollStateRepository); ok {
		return repo.WithPollLock(ctx, id, run)
	}
	return run(ctx)
}

func (s *Service) matchAllowsVoting(ctx context.Context, poll Poll, at time.Time) (bool, error) {
	if repo, ok := s.repo.(pollStateRepository); ok {
		return repo.MatchAllowsVoting(ctx, poll.MatchID, at)
	}
	return true, nil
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

// RecordVote accepts legacy numeric choices. An empty choice withdraws the vote.
func (s *Service) RecordVote(ctx context.Context, telegramPollID string, userID common.UserID, optionIDs []int, username *string, displayName string) error {
	return s.recordVote(ctx, telegramPollID, TelegramVote{
		UserID: userID, OptionIDs: optionIDs, Username: username, DisplayName: displayName, ReceivedAt: s.clock.Now(),
	}, false)
}

func (s *Service) RecordTelegramVote(ctx context.Context, telegramPollID string, vote TelegramVote) error {
	return s.recordVote(ctx, telegramPollID, vote, true)
}

type telegramVoteOrderRepository interface {
	AcceptTelegramVote(context.Context, common.PollID, common.UserID, int64) (bool, error)
}

func (s *Service) recordVote(ctx context.Context, telegramPollID string, vote TelegramVote, ordered bool) (resultErr error) {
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
	if !vote.validChoice() {
		result = "invalid_option"
		return nil
	}
	poll, err := s.repo.FindByTelegramPollID(ctx, telegramPollID)
	if err != nil {
		return err
	}
	if poll == nil && ordered {
		if repo, ok := s.repo.(earlyTelegramVoteRepository); ok {
			buffered, err := repo.BufferEarlyVote(ctx, telegramPollID, vote)
			if err != nil {
				return err
			}
			if buffered {
				result = "buffered"
				return nil
			}
			poll, err = s.repo.FindByTelegramPollID(ctx, telegramPollID)
			if err != nil {
				return err
			}
		}
	}
	if poll == nil {
		result = "unknown_poll"
		return nil
	}
	return s.withCurrentPoll(ctx, poll.ID, func(ctx context.Context, poll Poll) error {
		if err := s.applyEarlyVotes(ctx, poll); err != nil {
			return err
		}
		return s.applyReceivedVote(ctx, poll, vote, &result, ordered)
	})
}

type delayedVoteRepository interface {
	EarlyVoteAllowed(context.Context, common.MatchID, time.Time) (bool, error)
	QueueVoteRecount(context.Context, common.PollID) error
}

func (s *Service) applyReceivedVote(ctx context.Context, poll Poll, vote TelegramVote, result *string, ordered bool) error {
	at := vote.ReceivedAt
	if poll.Status == PollCancelled || !at.Before(poll.ClosesAt) {
		*result = "closed"
		return nil
	}
	if poll.Status == PollOpen {
		allowed, err := s.matchAllowsVoting(ctx, poll, at)
		if err != nil {
			return err
		}
		if allowed {
			return s.applyVote(ctx, poll, vote, result, ordered)
		}
	}

	repo, ok := s.repo.(delayedVoteRepository)
	if !ok || !ordered || !poll.BotManagedDeadline {
		*result = "closed"
		return nil
	}
	allowed, err := repo.EarlyVoteAllowed(ctx, poll.MatchID, at)
	if err != nil || !allowed {
		*result = "closed"
		return err
	}
	if err := s.applyVote(ctx, poll, vote, result, ordered); err != nil {
		return err
	}
	if *result == "accepted" || *result == "withdrawn" {
		return repo.QueueVoteRecount(ctx, poll.ID)
	}
	return nil
}

func (s *Service) applyVote(ctx context.Context, poll Poll, vote TelegramVote, result *string, ordered bool) error {
	option, valid := vote.optionIndex(poll.Options)
	if !valid {
		*result = "invalid_option"
		return nil
	}
	if ordered {
		if repo, ok := s.repo.(telegramVoteOrderRepository); ok {
			accepted, err := repo.AcceptTelegramVote(ctx, poll.ID, vote.UserID, vote.UpdateID)
			if err != nil || !accepted {
				*result = "stale_update"
				return err
			}
		}
	}
	if option == nil {
		*result = "withdrawn"
		if err := s.repo.RemoveVote(ctx, poll.ID, vote.UserID); err != nil {
			return err
		}
	} else if err := s.repo.SaveVote(ctx, Vote{
		PollID:      poll.ID,
		UserID:      vote.UserID,
		OptionIndex: *option,
		Username:    vote.Username,
		DisplayName: vote.DisplayName,
		VotedAt:     vote.ReceivedAt,
	}); err != nil {
		return err
	}
	return s.trackVote(ctx, poll, vote.UserID, option, vote.ReceivedAt)
}

func (s *Service) trackVote(ctx context.Context, poll Poll, user common.UserID, option *int, at time.Time) error {
	if repo, ok := s.repo.(pollStateRepository); ok && poll.BotManagedDeadline {
		return repo.TrackVote(ctx, poll.ID, user, option, at)
	}
	return nil
}

// CloseDue closes every OPEN poll whose ClosesAt has passed, returning how
// many were processed. Idempotent: calling it again immediately afterward
// processes zero, since the repository no longer reports them as open+due.
// One poll's gateway failure doesn't stop the rest of this batch from
// being attempted — each poll is independent, and OpenPollIDsDue will report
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
	due, err := s.repo.OpenPollIDsDue(ctx, at)
	if err != nil {
		return 0, err
	}
	count := 0
	var errs []error
	for _, id := range due {
		if err := ctx.Err(); err != nil {
			return count, errors.Join(append(errs, err)...)
		}
		err := s.withCurrentPoll(ctx, id, func(ctx context.Context, current Poll) error {
			if current.Status != PollOpen || current.ClosesAt.After(at) {
				return nil
			}
			if err := s.closeAs(ctx, current, PollClosed); err != nil {
				return err
			}
			count++
			return nil
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("poll %s: %w", id.Value, err))
		}
	}
	return count, errors.Join(errs...)
}

// ErrEarlyVoteReplay leaves a poll unclosed until its buffered votes can be applied.
var ErrEarlyVoteReplay = errors.New("could not replay early Telegram votes")

// closeAs persists the state after Telegram confirms closure.
func (s *Service) closeAs(ctx context.Context, poll Poll, status PollStatus) error {
	action := s.gateway.Close
	if status == PollCancelled {
		action = s.gateway.Cancel
	} else if err := s.applyEarlyVotes(ctx, poll); err != nil {
		return errors.Join(ErrEarlyVoteReplay, err)
	}
	if err := action(ctx, poll); errors.Is(err, ErrPollMessageGone) {
		poll.TelegramMessageMissing = true
	} else if err != nil && !errors.Is(err, ErrPollMissingTelegramMessage) {
		return err
	}
	poll.Status = status
	_, err := s.repo.SavePoll(ctx, poll)
	return err
}

// DeliverClosure runs inside the delivery transaction after its ownership check.
func (s *Service) DeliverClosure(ctx context.Context, id common.PollID, target PollStatus) error {
	return s.withCurrentPoll(ctx, id, func(ctx context.Context, current Poll) error {
		if current.Status == PollCancelled || current.Status == target {
			return nil
		}
		return s.closeAs(ctx, current, target)
	})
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
	// Cancellation also applies to polls that already closed.
	ids, err := s.repo.PollIDsForMatchClosure(ctx, matchID, status == PollCancelled)
	if err != nil {
		return 0, err
	}
	count := 0
	var errs []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return count, errors.Join(append(errs, err)...)
		}
		err := s.withCurrentPoll(ctx, id, func(ctx context.Context, current Poll) error {
			if current.Status == PollCancelled || (current.Status == PollClosed && status == PollClosed) {
				return nil
			}
			if err := s.closeAs(ctx, current, status); err != nil {
				return err
			}
			count++
			return nil
		})
		if err != nil {
			errs = append(errs, fmt.Errorf("poll %s: %w", id.Value, err))
		}
	}
	return count, errors.Join(errs...)
}

// Reschedule moves the deadline of eligible open polls without replacing them.
func (s *Service) Reschedule(ctx context.Context, matchID common.MatchID, closesAt time.Time) (handled int, resultErr error) {
	start := time.Now()
	defer func() {
		result := "success"
		if resultErr != nil {
			result = "error"
		}
		s.observe("poll_reschedule", result, start, handled)
	}()
	if closesAt.IsZero() {
		return 0, nil
	}
	ids, err := s.repo.PollIDsForReschedule(ctx, matchID, closesAt, s.clock.Now())
	if err != nil {
		return 0, err
	}
	count := 0
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return count, err
		}
		err := s.withCurrentPoll(ctx, id, func(ctx context.Context, current Poll) error {
			if !canReschedule(current, closesAt, s.clock.Now()) {
				return nil
			}
			current.ClosesAt = closesAt
			if _, err := s.repo.SavePoll(ctx, current); err != nil {
				return err
			}
			count++
			return nil
		})
		if err != nil {
			return count, err
		}
	}
	return count, nil
}

func canReschedule(poll Poll, closesAt, now time.Time) bool {
	if poll.Status != PollOpen || closesAt.IsZero() || closesAt.Equal(poll.ClosesAt) {
		return false
	}
	// Published legacy polls have their deadline embedded in Telegram.
	delivered := poll.TelegramPollID != nil || poll.TelegramMessageID != nil
	if delivered && !poll.BotManagedDeadline {
		return false
	}
	// Once voting has expired, advancing the deadline would reopen it.
	return !delivered || now.Before(poll.ClosesAt)
}

func (s *Service) observe(op, result string, start time.Time, count int) {
	if s.Metrics != nil {
		s.Metrics.RecordBusiness(op, result, time.Since(start), count)
	}
}

var ErrPollUnconfirmed = errors.New("match poll delivery unconfirmed")

func (s *Service) observeEnsure(start time.Time, created *bool, resultErr *error) {
	result := "reused"
	if *created {
		result = "created"
	}
	if *resultErr != nil {
		result = "error"
		if errors.Is(*resultErr, ErrPollUnconfirmed) {
			result = "unconfirmed"
		}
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
	if poll == nil || poll.TelegramMessageMissing || poll.TelegramMessageID == nil || poll.Status == PollCancelled {
		return nil, nil
	}
	return poll, nil
}

type PublishedPollLink struct {
	FirstTeamID, SecondTeamID common.TeamID
	MatchID                   common.MatchID
	Status                    PollStatus
	ClosesAt                  time.Time
	MessageID                 *int64
	TopicID                   *int64
}

// LinkedMatch keeps closed polls readable but hides stale voting links.
func (p PublishedPollLink) LinkedMatch(m competition.Match) (competition.Match, bool) {
	if p.MatchID != m.ID || p.Status == PollCancelled {
		return m, false
	}
	if p.Status == PollOpen && (m.ScheduledAt == nil || !p.ClosesAt.Equal(*m.ScheduledAt)) {
		return m, false
	}
	if p.FirstTeamID == (common.TeamID{}) && p.SecondTeamID == (common.TeamID{}) {
		return m, true
	}
	return m.InTeamOrder(p.FirstTeamID, p.SecondTeamID)
}

func (s *Service) PublishedPollLinks(ctx context.Context, matchIDs []common.MatchID, chatID common.ChatID) (map[common.MatchID]PublishedPollLink, error) {
	out := make(map[common.MatchID]PublishedPollLink, len(matchIDs))
	if repo, ok := s.repo.(interface {
		PublishedPollLinksForChat(context.Context, []common.MatchID, common.ChatID) ([]PublishedPollLink, error)
	}); ok {
		polls, err := repo.PublishedPollLinksForChat(ctx, matchIDs, chatID)
		if err != nil {
			return nil, err
		}
		for _, poll := range polls {
			out[poll.MatchID] = poll
		}
		return out, nil
	}
	for _, id := range matchIDs {
		poll, err := s.PublishedPoll(ctx, id, chatID)
		if err != nil {
			return nil, err
		}
		if poll != nil {
			out[id] = PublishedPollLink{
				MatchID: id, Status: poll.Status, ClosesAt: poll.ClosesAt,
				MessageID: poll.TelegramMessageID, TopicID: poll.TopicID,
				FirstTeamID: poll.FirstTeamID, SecondTeamID: poll.SecondTeamID,
			}
		}
	}
	return out, nil
}

// ObserveClosed records Telegram's own closure before the periodic sweep.
func (s *Service) ObserveClosed(ctx context.Context, telegramPollID string) error {
	poll, err := s.repo.FindByTelegramPollID(ctx, telegramPollID)
	if err != nil {
		return err
	}
	if poll == nil {
		return nil
	}
	return s.withCurrentPoll(ctx, poll.ID, func(ctx context.Context, poll Poll) error {
		if poll.Status != PollOpen {
			return nil
		}
		if err := s.applyEarlyVotes(ctx, poll); err != nil {
			return err
		}
		poll.Status = PollClosed
		_, err := s.repo.SavePoll(ctx, poll)
		return err
	})
}

func (s *Service) prepareInstant(ctx context.Context, poll *Poll) error {
	if poll.OddsMode == OddsInstant {
		if planner, ok := s.Odds.(interface {
			PrepareInstant(context.Context, Poll) (*OddsSnapshot, error)
		}); ok {
			var err error
			poll.Odds, err = planner.PrepareInstant(ctx, *poll)
			if err != nil {
				return err
			}
		}
	}
	return nil
}
