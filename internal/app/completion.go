package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
)

type eventRecapStore interface {
	SaveEventRecap(context.Context, common.EventID, common.ChatID, []byte) error
	EventRecap(context.Context, common.EventID, common.ChatID) ([]byte, error)
	EnqueueEventRecapReplay(context.Context, common.EventID, common.ChatID, string, []byte) error
}

// EventCompletionService awards medals and prepares a recap for finished tournaments.
type EventCompletionService struct {
	Milestones   *MilestoneService
	MajorFinal   scoring.MajorFinalStore
	Metrics      *Metrics
	PollAudience interface {
		PolledChats(context.Context, common.EventID) ([]common.ChatID, error)
	}
	Odds          scoring.OddsLeaderboard
	catalog       competition.Catalog
	subscriptions subscription.Repository
	chats         chat.Repository
	scoringRepo   scoring.Repository
	// specials backs the nominations attached to the recap. Optional: a
	// deployment without it still gets standings, just no awards.
	specials scoring.EventSpecialsRepository
	outbox   common.Outbox
	// audience filters the personal recaps by who asked for them; nil
	// turns that half of the feature off entirely.
	audience common.NotificationAudience
	// gate answers whether the chat asked for tournament recaps at all.
	gate  NotifyGate
	clock common.Clock
	runTx TxRunner
	log   *slog.Logger
}

func NewEventCompletionService(catalog competition.Catalog, subscriptions subscription.Repository, chats chat.Repository,
	scoringRepo scoring.Repository, specials scoring.EventSpecialsRepository, outbox common.Outbox,
	clock common.Clock, runTx TxRunner, log *slog.Logger) *EventCompletionService {
	return &EventCompletionService{
		catalog: catalog, subscriptions: subscriptions, chats: chats,
		scoringRepo: scoringRepo, specials: specials, outbox: outbox, clock: clock, runTx: runTx, log: log,
	}
}

// WithSwitches supplies the preference store every proactive message is
// checked against. Without one nothing goes out, which is the default
// rather than a failure mode.
func (s *EventCompletionService) WithSwitches(switches common.NotifySwitchboard) *EventCompletionService {
	s.gate = NotifyGate{Switches: switches}
	return s
}

// WithPersonalRecaps enables the DM half of the tournament recap, mirroring
// ResultSettlementService.WithRecaps: the audience port decides who asked
// for it, and without one the chat recap is all that goes out.
func (s *EventCompletionService) WithPersonalRecaps(audience common.NotificationAudience) *EventCompletionService {
	s.audience = audience
	return s
}

var terminalMatchStatuses = map[competition.MatchStatus]bool{
	competition.MatchFinished:  true,
	competition.MatchCancelled: true,
	competition.MatchForfeit:   true,
}

func (s *EventCompletionService) matchSnapshotReady(ctx context.Context, id common.EventID) (bool, error) {
	if store, ok := s.catalog.(interface {
		MatchSnapshotIncomplete(context.Context, common.EventID) (bool, error)
	}); ok {
		incomplete, err := store.MatchSnapshotIncomplete(ctx, id)
		if err != nil || incomplete {
			return false, err
		}
	}
	matches, err := s.catalog.FindMatches(ctx, id)
	if err != nil {
		return false, err
	}
	if len(matches) == 0 {
		return false, nil
	}
	for _, m := range matches {
		if !terminalMatchStatuses[m.Status] {
			return false, nil
		}
	}
	return true, nil
}

// Complete defers (does nothing) until every match in event has reached a
// terminal state (FINISHED/CANCELLED/FORFEIT) — event completion only fires
// once, not per-match.
func (s *EventCompletionService) Complete(ctx context.Context, event competition.Event) error {
	ready, err := s.matchSnapshotReady(ctx, event.ID)
	if err != nil || !ready {
		return err
	}

	chatIDs, err := s.subscriptions.SubscribedChats(ctx, event.ID)
	if err != nil {
		return err
	}
	if s.PollAudience != nil {
		ids, err := s.PollAudience.PolledChats(ctx, event.ID)
		if err != nil {
			return err
		}
		seen := map[common.ChatID]bool{}
		for _, id := range chatIDs {
			seen[id] = true
		}
		for _, id := range ids {
			if !seen[id] {
				chatIDs = append(chatIDs, id)
				seen[id] = true
			}
		}
	}
	// One chat's completion failing (a transient DB blip, or a chat whose
	// data is in a bad state) must not stop every other subscribed chat's
	// completion from running — same per-item resilience as
	// CompetitionSynchronization's announceBigEvent/fanOutNewPolls. Each
	// chat is independent and individually idempotency-guarded (the
	// EventCompletion check in completeForChat), so a retried next run
	// safely picks up wherever this one left off.
	var failures []error
	for _, chatID := range chatIDs {
		if err := s.completeForChat(ctx, event, chatID); err != nil {
			if s.log != nil {
				s.log.Error("event completion failed for one chat, continuing with the rest",
					"chatId", chatID.Value, "eventId", event.ID.Value, "error", err)
			}
			failures = append(failures, fmt.Errorf("chat %d: %w", chatID.Value, err))
		}
	}
	return errors.Join(failures...)
}

type eventSettlementReadiness interface {
	EventSettlementsReady(context.Context, common.ChatID, common.EventID) (bool, error)
}

// completeForChat's entire body runs inside one transaction, starting with
// LockEventCompletion as its very first statement: DiscoverEvents and
// SynchronizeMatches are two different scheduled jobs, guarded by two
// different cluster locks, that can both reach event completion for the
// same event around the same time. Without a lock scoped to this exact
// (chat, event) pair, both could read EventCompletion before either
// had written it, both see "not completed yet", and both award medals and
// enqueue an "event finished" notification. The lock forces the second
// caller to wait for the first transaction to commit (or roll back) before
// it re-reads the hash itself — by then it observes the first caller's
// write and takes the idempotency no-op path below instead.
func (s *EventCompletionService) completeForChat(ctx context.Context, event competition.Event, chatID common.ChatID) (resultErr error) {
	start := time.Now()
	result := "success"
	defer s.observeCompletion(start, &result, &resultErr)
	return s.runTx(ctx, func(txCtx context.Context) error {
		if err := s.scoringRepo.LockEventCompletion(txCtx, chatID, event.ID); err != nil {
			return err
		}

		if store, ok := s.scoringRepo.(eventSettlementReadiness); ok {
			ready, err := store.EventSettlementsReady(txCtx, chatID, event.ID)
			if err != nil || !ready {
				result = "pending"
				return err
			}
		}

		standings, oddsStandings, err := s.completionBoards(txCtx, chatID, event.ID)
		if err != nil {
			return err
		}

		final, pending, err := s.finalCompletionBoard(txCtx, event, chatID)
		if err != nil {
			return err
		}
		if pending {
			return nil
		}
		current := completionDigests(standings, oddsStandings, final)
		existing, ok, err := s.scoringRepo.EventCompletion(txCtx, chatID, event.ID)
		if err != nil {
			return err
		}
		if ok && existing == current {
			result = "unchanged"
			return nil
		}
		if ok && existing.StatsHash == "" && completionHashMatches(existing.ResultHash, current.ResultHash) {
			result = "unchanged"
			return s.upgradeCompletionRecap(txCtx, event, chatID, standings, oddsStandings, final, current)
		}

		return s.updateCompletion(txCtx, event, chatID, standings, oddsStandings, final, current, ok)
	})
}

func (s *EventCompletionService) updateCompletion(txCtx context.Context, event competition.Event, chatID common.ChatID,
	standings, oddsStandings, final []scoring.UserStanding, current scoring.EventCompletion, previouslyCompleted bool) error {
	if previouslyCompleted {
		if err := s.discardPendingRecaps(txCtx, event.ID, chatID); err != nil {
			return err
		}
	}
	if final != nil {
		if err := s.MajorFinal.ReplaceFinalMVPs(txCtx, chatID, event.ID, finalMVPs(final)); err != nil {
			return err
		}
	}

	if !anyPredictions(standings) && !anyPredictions(oddsStandings) {
		return s.completeWithoutPredictions(txCtx, chatID, event.ID, current, previouslyCompleted)
	}

	if err := s.scoringRepo.AwardMedals(txCtx, chatID, event.ID, standings, s.clock.Now()); err != nil {
		return err
	}

	if err := s.recordGoldMilestones(txCtx, chatID, standings); err != nil {
		return err
	}

	return s.saveCompletionRecap(txCtx, event, chatID, standings, oddsStandings, final, current)
}

func (s *EventCompletionService) completeWithoutPredictions(ctx context.Context, chatID common.ChatID, eventID common.EventID, current scoring.EventCompletion, previouslyCompleted bool) error {
	now := s.clock.Now()
	if previouslyCompleted {
		if err := s.scoringRepo.AwardMedals(ctx, chatID, eventID, nil, now); err != nil {
			return err
		}
	}
	if err := s.scoringRepo.MarkEventCompleted(ctx, chatID, eventID, current, now); err != nil {
		return err
	}
	if store, ok := s.outbox.(eventRecapStore); ok {
		return store.SaveEventRecap(ctx, eventID, chatID, nil)
	}
	return nil
}

func (s *EventCompletionService) upgradeCompletionRecap(ctx context.Context, event competition.Event, chatID common.ChatID,
	standings, odds, final []scoring.UserStanding, current scoring.EventCompletion) error {
	if !anyPredictions(standings) && !anyPredictions(odds) {
		if err := s.discardPendingRecaps(ctx, event.ID, chatID); err != nil {
			return err
		}
		return s.completeWithoutPredictions(ctx, chatID, event.ID, current, true)
	}
	if store, ok := s.outbox.(eventRecapStore); ok {
		payload, _, err := s.chatRecap(ctx, event, chatID, standings, odds, final)
		if err != nil {
			return err
		}
		if err := store.SaveEventRecap(ctx, event.ID, chatID, payload); err != nil {
			return err
		}
	}
	return s.scoringRepo.MarkEventCompleted(ctx, chatID, event.ID, current, s.clock.Now())
}

func (s *EventCompletionService) discardPendingRecaps(ctx context.Context, eventID common.EventID, chatID common.ChatID) error {
	if store, ok := s.outbox.(interface {
		DiscardPendingEventRecaps(context.Context, common.EventID, common.ChatID) error
	}); ok {
		return store.DiscardPendingEventRecaps(ctx, eventID, chatID)
	}
	return nil
}

func (s *EventCompletionService) saveCompletionRecap(txCtx context.Context, event competition.Event, chatID common.ChatID,
	standings, oddsStandings, final []scoring.UserStanding, current scoring.EventCompletion) error {
	payload, awards, err := s.chatRecap(txCtx, event, chatID, standings, oddsStandings, final)
	if err != nil {
		return err
	}
	if err := s.enqueueChatRecap(txCtx, event, chatID, payload); err != nil {
		return err
	}
	if err := s.fanOutPersonalRecaps(txCtx, event, chatID, standings, awards); err != nil {
		return err
	}

	if err := s.scoringRepo.MarkEventCompleted(txCtx, chatID, event.ID, current, s.clock.Now()); err != nil {
		return err
	}
	if store, ok := s.outbox.(eventRecapStore); ok {
		return store.SaveEventRecap(txCtx, event.ID, chatID, payload)
	}
	return nil
}

// ReplayChatRecap queues a saved recap once for each event, chat and operation.
func (s *EventCompletionService) ReplayChatRecap(ctx context.Context, eventID common.EventID, chatID common.ChatID, operation string, preview bool) (string, error) {
	if strings.TrimSpace(operation) != operation || len(operation) == 0 || len(operation) > 100 {
		return "", fmt.Errorf("operation must contain 1–100 characters without surrounding whitespace")
	}
	store, ok := s.outbox.(eventRecapStore)
	if !ok {
		return "", fmt.Errorf("event recap storage is unavailable")
	}
	var payload []byte
	err := s.runTx(ctx, func(txCtx context.Context) error {
		if err := s.scoringRepo.LockEventCompletion(txCtx, chatID, eventID); err != nil {
			return err
		}
		settings, err := s.chats.Find(txCtx, chatID)
		if err != nil {
			return err
		}
		if settings == nil || !settings.Active {
			return fmt.Errorf("chat is inactive")
		}
		payload, err = store.EventRecap(txCtx, eventID, chatID)
		if err != nil {
			return err
		}
		if len(payload) == 0 {
			return fmt.Errorf("no saved recap for this chat and event")
		}
		if preview {
			return nil
		}
		return store.EnqueueEventRecapReplay(txCtx, eventID, chatID, operation, payload)
	})
	return string(payload), err
}

func (s *EventCompletionService) chatRecap(txCtx context.Context, event competition.Event, chatID common.ChatID,
	standings, oddsStandings, final []scoring.UserStanding) ([]byte, []scoring.EventAward, error) {
	topicID, err := s.completionTopic(txCtx, chatID, event.ID)
	if err != nil {
		return nil, nil, err
	}

	notificationStandings := make([]common.StandingNotification, len(standings))
	for i, st := range standings {
		notificationStandings[i] = common.StandingNotification{
			AI: st.AI, UserID: st.UserID.Value, DisplayName: st.DisplayName, Rank: st.Rank,
			Medal:        common.EventMedalSymbol(st.Rank),
			PreviousRank: nil, Points: st.Points, PointsDelta: 0,
			ExactPredictions: st.ExactPredictions, CorrectPredictions: st.CorrectPredictions, Predictions: st.Predictions,
		}
	}
	awards := s.awards(txCtx, chatID, event.ID, standings)
	awardNotifications := make([]common.EventAwardNotification, 0, len(awards))
	for _, a := range awards {
		awardNotifications = append(awardNotifications, common.EventAwardNotification{
			Kind: a.Kind, DisplayName: a.DisplayName, Value: a.Value, Detail: a.Detail,
		})
	}
	notification := common.EventFinishedNotification{
		ChatID: chatID.Value, TopicID: topicID, EventID: event.ID.Value.String(), EventName: event.Name, MedalsVerified: true, MajorFinal: final != nil,
		Standings: notificationStandings, Awards: awardNotifications,
		OddsStandings:  oddsNotifications(oddsStandings),
		FinalStandings: resultStandings(final, standingsByUser(final), nil, nil),
	}
	for _, row := range notification.FinalStandings {
		if row.Rank == 1 && row.Points > 0 {
			notification.FinalMVPs = append(notification.FinalMVPs, row)
		}
	}
	payload, err := json.Marshal(notification)
	return payload, awards, err
}

// enqueueChatRecap posts the tournament's leaderboard to the room, if the
// room asked for it. Opt-in like everything else the bot posts unprompted;
// the personal notes are a separate decision, made by each person for
// their own DM.
func (s *EventCompletionService) enqueueChatRecap(ctx context.Context, event competition.Event, chatID common.ChatID, payload []byte) error {
	wanted, err := s.gate.ChatWants(ctx, chatID, common.ChatNotifyEventFinished)
	if err != nil || !wanted {
		return err
	}
	_, err = s.outbox.Enqueue(ctx, "EVENT", event.ID.Value.String(), "telegram.event-finished", string(payload))
	return err
}

// fanOutPersonalRecaps DMs each participant their own half of the recap:
// where they finished, out of how many, and what they got right. The chat
// gets a leaderboard, which is everyone's result and nobody's in
// particular.
//
// Each chat commits its tournament recaps together for safe retries.
func (s *EventCompletionService) fanOutPersonalRecaps(ctx context.Context, event competition.Event, chatID common.ChatID,
	standings []scoring.UserStanding, awards []scoring.EventAward) error {
	if s.audience == nil || len(standings) == 0 {
		return nil
	}
	players := participantsAmong(standings)
	if len(players) == 0 {
		return nil
	}
	recipients, err := s.audience.Recipients(ctx, common.NotifyEventRecaps, players)
	if err != nil {
		return fmt.Errorf("load personal recap recipients: %w", err)
	}
	if len(recipients) == 0 {
		return nil
	}
	wants := make(map[common.UserID]bool, len(recipients))
	for _, id := range recipients {
		wants[id] = true
	}
	awardByUser := make(map[common.UserID]string, len(awards))
	for _, a := range awards {
		awardByUser[a.UserID] = a.Kind
	}
	chatTitle := ""
	settings, err := s.chats.Find(ctx, chatID)
	if err != nil {
		return fmt.Errorf("load personal recap chat title: %w", err)
	}
	if settings != nil {
		chatTitle = settings.Title
	}

	for _, st := range standings {
		if st.Predictions == 0 || !wants[st.UserID] {
			continue
		}
		if err := s.enqueuePersonalRecap(ctx, event, chatID, common.EventRecapNotification{
			UserID: st.UserID.Value, ChatTitle: chatTitle, EventName: event.Name,
			Rank: st.Rank, Participants: len(players), Points: st.Points,
			Predictions: st.Predictions, ExactPredictions: st.ExactPredictions,
			CorrectPredictions: st.CorrectPredictions, Award: awardByUser[st.UserID],
		}); err != nil {
			return fmt.Errorf("queue personal recap for %d: %w", st.UserID.Value, err)
		}
	}
	return nil
}

// participantsAmong lists everybody who predicted something —
// the people a personal recap can be about, and the "out of how many" a
// placing is measured against.
func participantsAmong(standings []scoring.UserStanding) []common.UserID {
	players := make([]common.UserID, 0, len(standings))
	for _, st := range standings {
		if st.Predictions > 0 {
			players = append(players, st.UserID)
		}
	}
	return players
}

func (s *EventCompletionService) enqueuePersonalRecap(ctx context.Context, event competition.Event, chatID common.ChatID, n common.EventRecapNotification) error {
	payload, err := json.Marshal(n)
	if err != nil {
		return err
	}
	aggregateID := event.ID.Value.String() + ":" + chatID.String()
	_, err = s.outbox.Enqueue(ctx, "EVENT_CHAT", aggregateID, "telegram.event-recap-personal", string(payload))
	return err
}

// awards picks this tournament's nominations. Best effort: a recap without
// its nominations is still a recap, whereas failing the whole completion —
// and with it the medals — over a decorative section wouldn't be.
func (s *EventCompletionService) awards(ctx context.Context, chatID common.ChatID, eventID common.EventID,
	standings []scoring.UserStanding) []scoring.EventAward {
	if s.specials == nil {
		return nil
	}
	specials, err := s.specials.EventSpecials(ctx, chatID, eventID)
	if err != nil {
		s.log.Error("event awards lookup failed", "chatId", chatID.Value, "eventId", eventID.Value, "error", err)
		return nil
	}
	return scoring.PickEventAwards(standings, specials, scoring.DefaultAwardsShown)
}

// anyPredictions reports whether anybody in the chat predicted
// anything in this tournament. Standings can be non-empty without it — a
// member can appear with a zero count — so the votes are counted rather
// than the rows.
func anyPredictions(standings []scoring.UserStanding) bool {
	for _, s := range standings {
		if s.Predictions > 0 {
			return true
		}
	}
	return false
}

func completionDigests(standings, odds, final []scoring.UserStanding) scoring.EventCompletion {
	legacy := completionBoard(standings, false)
	if len(odds) > 0 {
		legacy += ":" + completionBoard(odds, false)
	}
	legacy = standingsDigest(legacy)
	if final != nil {
		legacy = standingsDigest(legacy + ":" + completionBoard(final, false))
	}
	return scoring.EventCompletion{
		ResultHash: legacy,
		StatsHash: standingsDigest(completionBoard(standings, true) + "/" +
			completionBoard(odds, true) + "/" + completionBoard(final, true)),
	}
}

func completionBoard(standings []scoring.UserStanding, detailed bool) string {
	parts := make([]string, len(standings))
	for i, s := range standings {
		if detailed {
			parts[i] = fmt.Sprintf("%d:%d:%d:%d:%d:%d", s.UserID.Value, s.Rank, s.Points,
				s.ExactPredictions, s.CorrectPredictions, s.Predictions)
		} else {
			parts[i] = fmt.Sprintf("%d:%d:%d", s.UserID.Value, s.Rank, s.Points)
		}
	}
	return strings.Join(parts, "|")
}

func standingsDigest(serialized string) string {
	return fmt.Sprintf("sha256:%x", sha256.Sum256([]byte(serialized)))
}

func completionHashMatches(previous, current string) bool {
	// Historical completions stored the serialized standings directly.
	return previous == current || standingsDigest(previous) == current
}

func oddsNotifications(standings []scoring.UserStanding) []common.StandingNotification {
	var out []common.StandingNotification
	for _, st := range standings {
		out = append(out, common.StandingNotification{UserID: st.UserID.Value, DisplayName: st.DisplayName, Rank: st.Rank, Points: st.Points, ExactPredictions: st.ExactPredictions, CorrectPredictions: st.ExactPredictions, Predictions: st.Predictions})
	}
	return out
}

func (s *EventCompletionService) completionBoards(ctx context.Context, chat common.ChatID, event common.EventID) ([]scoring.UserStanding, []scoring.UserStanding, error) {
	standings, err := s.scoringRepo.Leaderboard(ctx, chat, scoring.ForEvent(event))
	if err != nil {
		return nil, nil, err
	}
	var odds []scoring.UserStanding
	if s.Odds != nil {
		odds, err = s.Odds.OddsLeaderboard(ctx, chat, event)
		if err != nil {
			return nil, nil, err
		}
	}
	return standings, odds, nil
}

func (s *EventCompletionService) observeCompletion(start time.Time, result *string, resultErr *error) {
	count := 1
	if *resultErr != nil {
		*result = "error"
		count = 0
	}
	if *result == "unchanged" {
		count = 0
	}
	if s.Metrics != nil {
		s.Metrics.RecordBusiness("completion", *result, time.Since(start), count)
	}
}

func (s *EventCompletionService) recordGoldMilestones(ctx context.Context, chatID common.ChatID, standings []scoring.UserStanding) error {
	if s.Milestones == nil {
		return nil
	}
	winners := append([]scoring.UserStanding(nil), standings...)
	sort.Slice(winners, func(i, j int) bool { return winners[i].UserID.Value < winners[j].UserID.Value })
	for _, standing := range winners {
		if standing.Rank == 1 {
			if err := s.Milestones.RecordRound(ctx, chatID, standing.UserID, standing.DisplayName, scoring.MilestoneGold); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s *EventCompletionService) completionTopic(ctx context.Context, chatID common.ChatID, eventID common.EventID) (*int64, error) {
	topic, err := s.chats.EventTopic(ctx, chatID, eventID)
	if err != nil || topic != nil {
		return topic, err
	}
	settings, err := s.chats.Find(ctx, chatID)
	if err != nil || settings == nil {
		return nil, err
	}
	return settings.DefaultTopicID, nil
}
