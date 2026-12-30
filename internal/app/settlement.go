package app

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// TxRunner runs fn atomically — every repository call made through the ctx
// passed to fn commits or rolls back together. Implemented by
// postgres.RunInTx and wired in at composition time, keeping this package
// decoupled from the specific adapter.
type TxRunner func(ctx context.Context, fn func(ctx context.Context) error) error

// ResultSettlementService computes and publishes per-poll match results,
// guarded by a per-poll idempotency check (a result hash stored via
// SettlementRepository) and the transactional-outbox pattern (award
// replacement + outbox enqueue +
// settlement mark all commit together via TxRunner).
type ResultSettlementService struct {
	Metrics     *Metrics
	MajorFinal  scoring.MajorFinalStore
	predictions prediction.Repository
	scoringRepo scoring.Repository
	settlements scoring.SettlementRepository
	scoringSvc  *scoring.Service
	outbox      common.Outbox
	clock       common.Clock
	runTx       TxRunner
	// audience and chatTitles power the opt-in personal result recap. Both
	// are optional: left nil, settlement behaves exactly as before and no
	// recaps are enqueued.
	audience   common.NotificationAudience
	chatTitles ChatTitleLookup
	log        *slog.Logger
	// milestones congratulates whoever just passed a round number of
	// exactly-right predictions. Optional: left nil, settlement behaves
	// exactly as it did before.
	milestones *MilestoneService
}

// ChatTitleLookup names a chat for a message sent outside it — a recap
// lands in a private conversation, where "IEM Katowice" alone doesn't say
// which of the reader's groups it came from.
type ChatTitleLookup func(ctx context.Context, chatID common.ChatID) string

// WithRecaps enables the opt-in personal result recap. Kept as an option
// rather than a constructor parameter so every existing caller (and every
// test that only cares about settlement) stays untouched.
func (s *ResultSettlementService) WithRecaps(audience common.NotificationAudience, titles ChatTitleLookup, log *slog.Logger) *ResultSettlementService {
	s.audience, s.chatTitles, s.log = audience, titles, log
	return s
}

// WithMilestones enables the exact-score congratulations, on the same
// opt-in terms as WithRecaps.
func (s *ResultSettlementService) WithMilestones(milestones *MilestoneService) *ResultSettlementService {
	s.milestones = milestones
	return s
}

func NewResultSettlementService(predictions prediction.Repository, scoringRepo scoring.Repository, settlements scoring.SettlementRepository,
	scoringSvc *scoring.Service, outbox common.Outbox, clock common.Clock, runTx TxRunner) *ResultSettlementService {
	return &ResultSettlementService{
		predictions: predictions, scoringRepo: scoringRepo, settlements: settlements,
		scoringSvc: scoringSvc, outbox: outbox, clock: clock, runTx: runTx,
	}
}

var errPollStillOpen = errors.New("settlement awaiting poll closure")

// Settle processes every poll for match, skipping any poll whose stored
// result hash already matches this score (so re-processing an unchanged
// final score is a no-op, while a corrected score — a different hash —
// re-triggers settlement). Returns how many polls were settled.
func (s *ResultSettlementService) Settle(ctx context.Context, event competition.Event, match competition.Match) (handled int, resultErr error) {
	start := time.Now()
	result := "success"
	defer func() {
		if resultErr != nil {
			result = "error"
		}
		if s.Metrics != nil {
			s.Metrics.RecordBusiness("settlement", result, time.Since(start), handled)
		}
	}()
	if match.Score == nil || match.Status != competition.MatchFinished {
		result = "skipped"
		return 0, nil
	}

	polls, err := s.predictions.PollsForMatch(ctx, match.ID)
	if err != nil {
		return 0, err
	}

	count := 0
	var failures []error
	for _, poll := range polls {
		if poll.Status == prediction.PollCancelled {
			continue
		}
		aligned, ok, err := s.alignSettlementMatch(ctx, match, poll)
		if err != nil {
			failures = append(failures, fmt.Errorf("poll %s team order: %w", poll.ID.Value, err))
			continue
		}
		if !ok {
			if poll.TelegramMessageID != nil {
				failures = append(failures, fmt.Errorf("poll %s: published teams do not match result teams for match %s; verify provider team IDs", poll.ID.Value, match.ID.Value))
			}
			continue
		}
		hash := settlementHash(aligned)
		if poll.BotManagedDeadline {
			hash = fmt.Sprintf("%x", sha256.Sum256([]byte(hash+":"+voteCutoff(aligned, poll).UTC().Format(time.RFC3339Nano))))
		}
		changed, err := s.settleChangedPoll(ctx, event, aligned, poll, scoring.SettlementResult{Hash: hash, ExactPoints: poll.PointsMode.ExactAward(aligned.Format)})
		if err != nil {
			failures = append(failures, fmt.Errorf("poll %s: %w", poll.ID.Value, err))
			continue
		}
		if changed {
			count++
		}
	}
	return count, errors.Join(failures...)
}

type settlementTeamAliases interface {
	AlignVerifiedTeamAliases(context.Context, competition.Match, common.TeamID, common.TeamID) (competition.Match, bool, error)
	RebindVerifiedTeamAliases(context.Context, prediction.Poll, competition.Match) error
}

func (s *ResultSettlementService) alignSettlementMatch(ctx context.Context, match competition.Match, poll prediction.Poll) (competition.Match, bool, error) {
	if poll.FirstTeamID == (common.TeamID{}) || poll.SecondTeamID == (common.TeamID{}) {
		return match, true, nil
	}
	aligned, ok := match.InTeamOrder(poll.FirstTeamID, poll.SecondTeamID)
	if ok {
		return aligned, true, nil
	}
	if aliases, supported := s.settlements.(settlementTeamAliases); supported {
		return aliases.AlignVerifiedTeamAliases(ctx, match, poll.FirstTeamID, poll.SecondTeamID)
	}
	return match, false, nil
}

func settlementHash(match competition.Match) string {
	hash := match.Score.String()
	if len(match.Maps) > 0 {
		raw, _ := json.Marshal(match.Maps)
		hash += fmt.Sprintf(":%x", sha256.Sum256(raw))
	}
	return hash
}

func voteCutoff(match competition.Match, poll prediction.Poll) time.Time {
	if match.ActualStartedAt != nil && match.ActualStartedAt.Before(poll.ClosesAt) {
		return *match.ActualStartedAt
	}
	return poll.ClosesAt
}

func (s *ResultSettlementService) restoreVotesAtCutoff(ctx context.Context, match competition.Match, poll prediction.Poll) error {
	if repo, ok := s.predictions.(interface {
		RestoreVotesAtCutoff(context.Context, common.PollID, time.Time) error
	}); ok && poll.BotManagedDeadline {
		return repo.RestoreVotesAtCutoff(ctx, poll.ID, voteCutoff(match, poll))
	}
	return nil
}

func (s *ResultSettlementService) rebindSettlementPollTeams(ctx context.Context, poll *prediction.Poll, match competition.Match) error {
	if poll.FirstTeamID == (common.TeamID{}) || poll.SecondTeamID == (common.TeamID{}) ||
		(poll.FirstTeamID == match.FirstTeam.ID && poll.SecondTeamID == match.SecondTeam.ID) {
		return nil
	}
	aliases, ok := s.settlements.(settlementTeamAliases)
	if !ok {
		return errors.New("verified poll team rebinding unavailable")
	}
	if err := aliases.RebindVerifiedTeamAliases(ctx, *poll, match); err != nil {
		return err
	}
	poll.FirstTeamID, poll.SecondTeamID = match.FirstTeam.ID, match.SecondTeam.ID
	return nil
}

func (s *ResultSettlementService) closedPollSettlementCurrent(ctx context.Context, match competition.Match, poll prediction.Poll, result scoring.SettlementResult) (bool, error) {
	if poll.Status != prediction.PollClosed || match.FirstTeam == nil || match.SecondTeam == nil ||
		poll.FirstTeamID != match.FirstTeam.ID || poll.SecondTeamID != match.SecondTeam.ID {
		return false, nil
	}
	if repo, ok := s.settlements.(interface {
		ClosedPollSettlementCurrent(context.Context, prediction.Poll, scoring.SettlementResult) (bool, error)
	}); ok {
		return repo.ClosedPollSettlementCurrent(ctx, poll, result)
	}
	return false, nil
}

func (s *ResultSettlementService) settleChangedPoll(ctx context.Context, event competition.Event, match competition.Match, poll prediction.Poll, result scoring.SettlementResult) (bool, error) {
	current, err := s.closedPollSettlementCurrent(ctx, match, poll, result)
	if current || err != nil {
		return false, err
	}
	var changed bool
	err = s.runTx(ctx, func(txCtx context.Context) error {
		if locks, ok := s.settlements.(interface {
			LockPollSettlement(context.Context, common.PollID) error
		}); ok {
			if err := locks.LockPollSettlement(txCtx, poll.ID); err != nil {
				return err
			}
		}
		if repo, ok := s.predictions.(interface {
			HasPendingEarlyVotes(context.Context, common.PollID) (bool, error)
		}); ok {
			pending, err := repo.HasPendingEarlyVotes(txCtx, poll.ID)
			if err != nil {
				return err
			}
			if pending {
				return prediction.ErrEarlyVoteReplay
			}
		}
		// Retain the retry without blocking settlement in other chats.
		if poll.Status == prediction.PollOpen {
			return errPollStillOpen
		}
		if err := s.rebindSettlementPollTeams(txCtx, &poll, match); err != nil {
			return err
		}
		previous, exists, err := s.settlements.Result(txCtx, poll.ID)
		if err != nil || (exists && previous == result) {
			return err
		}
		changed = true
		return s.settleOne(txCtx, event, match, poll, result, exists)
	})
	return changed, err
}

// teamBadge reduces a team to what the result message needs to decorate its
// name; nothing for a match whose team isn't known yet.
func teamBadge(team *competition.Team) common.TeamBadge {
	if team == nil {
		return common.TeamBadge{}
	}
	return common.TeamBadge{TeamID: team.ID.Value.String(), Location: team.Location, HLTVLocation: team.HLTVLocation}
}

func (s *ResultSettlementService) settleOne(ctx context.Context, event competition.Event, match competition.Match, poll prediction.Poll, result scoring.SettlementResult, revising bool) error {
	majorFinal, err := majorFinalEnabled(ctx, s.MajorFinal, poll.ChatID, event.ID)
	if err != nil {
		return err
	}
	before, finalBefore, err := s.matchBoardsBefore(ctx, poll.ChatID, event.ID, majorFinal)
	if err != nil {
		return err
	}

	previousAwards, err := s.pollAwardPoints(ctx, poll.ID)
	if err != nil {
		return err
	}
	if err := s.restoreVotesAtCutoff(ctx, match, poll); err != nil {
		return err
	}
	awards, votes, err := s.scoringSvc.SettleWithVotes(ctx, event, match, poll)
	if err != nil {
		return err
	}
	deltas := map[common.UserID]int{}
	for _, a := range awards {
		deltas[a.UserID] = a.Points
	}

	if err := s.settlements.MarkSettled(ctx, poll.ID, result, s.clock.Now()); err != nil {
		return err
	}

	boardStart := time.Now()
	after, err := s.scoringRepo.Leaderboard(ctx, poll.ChatID, scoring.ForEvent(event.ID))
	s.observeSettlementBoard("settlement_board_after", boardStart, err)
	if err != nil {
		return err
	}

	baseline, corrected, err := s.matchResultBaseline(ctx, poll.ID, before, finalBefore, previousAwards, revising)
	if err != nil {
		return err
	}
	standings := resultStandings(after, baseline.Standings, baseline.Awards, deltas)
	var finalAfter []scoring.UserStanding
	if majorFinal {
		boardStart = time.Now()
		finalAfter, err = s.scoringRepo.Leaderboard(ctx, poll.ChatID, scoring.ForMajorFinal(event.ID))
		s.observeSettlementBoard("settlement_final_board_after", boardStart, err)
		if err != nil {
			return err
		}
	}
	finalStandings := resultStandings(finalAfter, baseline.FinalStandings, nil, nil)

	if err := s.enqueueMatchResult(ctx, event, match, poll, standings, finalStandings, majorFinal, baseline, corrected, summarizePredictions(poll, votes, *match.Score)); err != nil {
		return err
	}
	if err := s.enqueueRecaps(ctx, poll, match, event, votes, deltas); err != nil {
		return err
	}
	// Inside the same transaction as the awards that caused it: a
	// congratulation for a settlement that rolled back would be a
	// congratulation for predictions nobody has.
	if err := s.milestones.Record(ctx, poll.ChatID, displayNames(after), awards); err != nil {
		return err
	}
	return nil
}

func summarizePredictions(poll prediction.Poll, votes []prediction.Vote, score competition.MatchScore) *common.PredictionSummary {
	summary := &common.PredictionSummary{}
	byOption := make(map[int]competition.MatchScore, len(poll.Options))
	for _, o := range poll.Options {
		byOption[o.Index] = o.Score
	}
	for _, vote := range votes {
		predicted, ok := byOption[vote.OptionIndex]
		if !ok {
			continue
		}
		summary.Votes++
		if predicted.Outcome() == score.Outcome() {
			summary.Correct++
		}
		if predicted == score {
			summary.Exact++
		}
	}
	return summary
}

func (s *ResultSettlementService) enqueueMatchResult(ctx context.Context, event competition.Event, match competition.Match, poll prediction.Poll, standings, finalStandings []common.StandingNotification, majorFinal bool, baseline *common.MatchResultBaseline, corrected bool, summary *common.PredictionSummary) error {
	var firstName, secondName string
	if match.FirstTeam != nil {
		firstName = match.FirstTeam.Name
	}
	if match.SecondTeam != nil {
		secondName = match.SecondTeam.Name
	}
	notification := common.MatchResultNotification{
		Baseline: baseline, Corrected: corrected, Summary: summary,
		ChatID: poll.ChatID.Value, TopicID: poll.TopicID, ReplyToMessageID: poll.TelegramMessageID,
		EventID: event.ID.Value.String(), EventName: event.Name, Stage: match.Stage, Format: match.Format.Label(),
		FirstTeam: firstName, SecondTeam: secondName, Score: match.Score.String(), Standings: standings, MajorFinal: majorFinal, FinalStandings: finalStandings, MapScores: mapScoreLines(match.Maps),
		Game: string(event.Game), FirstSide: teamBadge(match.FirstTeam), SecondSide: teamBadge(match.SecondTeam),
	}
	if err := s.enrichAIResult(ctx, poll, event.ID, &notification); err != nil {
		return err
	}
	payload, err := json.Marshal(notification)
	if err != nil {
		return err
	}
	_, err = s.outbox.Enqueue(ctx, "MATCH_POLL", poll.ID.Value.String(), "telegram.match-result", string(payload))
	return err
}

func (s *ResultSettlementService) matchResultBaseline(ctx context.Context, pollID common.PollID,
	before, finalBefore []scoring.UserStanding, awards map[common.UserID]int, revising bool) (*common.MatchResultBaseline, bool, error) {
	if store, ok := s.outbox.(interface {
		DiscardPendingMatchResults(context.Context, common.PollID) (*common.MatchResultBaseline, error)
	}); ok && revising {
		baseline, err := store.DiscardPendingMatchResults(ctx, pollID)
		if err != nil || baseline != nil {
			return baseline, false, err
		}
	}
	byUser := make(map[int64]int, len(awards))
	for user, points := range awards {
		byUser[user.Value] = points
	}
	return &common.MatchResultBaseline{
		Awards: byUser, Standings: standingsByUser(before), FinalStandings: standingsByUser(finalBefore),
	}, revising, nil
}

func standingsByUser(standings []scoring.UserStanding) map[int64]common.ResultStandingBaseline {
	out := make(map[int64]common.ResultStandingBaseline, len(standings))
	for _, standing := range standings {
		out[standing.UserID.Value] = common.ResultStandingBaseline{Rank: standing.Rank, Points: standing.Points}
	}
	return out
}

func resultStandings(after []scoring.UserStanding, before map[int64]common.ResultStandingBaseline,
	previousAwards map[int64]int, currentAwards map[common.UserID]int,
) []common.StandingNotification {
	standings := make([]common.StandingNotification, 0, len(after))
	for _, st := range after {
		var previousRank *int
		delta := st.Points
		if b, ok := before[st.UserID.Value]; ok {
			r := b.Rank
			previousRank = &r
			delta -= b.Points
		}
		if previousAwards != nil {
			delta = currentAwards[st.UserID] - previousAwards[st.UserID.Value]
		}
		standings = append(standings, common.StandingNotification{
			AI: st.AI, UserID: st.UserID.Value, DisplayName: st.DisplayName, Rank: st.Rank,
			PreviousRank: previousRank, Points: st.Points, PointsDelta: delta,
			ExactPredictions: st.ExactPredictions, CorrectPredictions: st.CorrectPredictions, Predictions: st.Predictions,
		})
	}

	return standings
}

func (s *ResultSettlementService) pollAwardPoints(ctx context.Context, poll common.PollID) (map[common.UserID]int, error) {
	if awards, ok := s.scoringRepo.(interface {
		PollAwardPoints(context.Context, common.PollID) (map[common.UserID]int, error)
	}); ok {
		return awards.PollAwardPoints(ctx, poll)
	}
	return nil, nil
}

// A recap also goes to opted-in voters who earned no award.
func (s *ResultSettlementService) enqueueRecaps(ctx context.Context, poll prediction.Poll, match competition.Match,
	event competition.Event, votes []prediction.Vote, deltas map[common.UserID]int) error {
	if s.audience == nil || len(votes) == 0 {
		return nil
	}
	candidates := make([]common.UserID, 0, len(votes))
	for _, v := range votes {
		candidates = append(candidates, v.UserID)
	}
	recipients, err := s.audience.Recipients(ctx, common.NotifyResultRecaps, candidates)
	if err != nil {
		// A recap is a courtesy; failing to work out who wants one must not
		// roll back the settlement it describes.
		s.logf("recap recipients lookup failed", "pollId", poll.ID.Value, "error", err)
		return nil
	}
	if len(recipients) == 0 {
		return nil
	}
	wants := make(map[common.UserID]bool, len(recipients))
	for _, id := range recipients {
		wants[id] = true
	}

	chatTitle := ""
	if s.chatTitles != nil {
		chatTitle = s.chatTitles(ctx, poll.ChatID)
	}
	score := match.Score.String()
	payloads := make([]string, 0, len(recipients))
	firstName, secondName := "", ""
	if match.FirstTeam != nil {
		firstName = match.FirstTeam.Name
	}
	if match.SecondTeam != nil {
		secondName = match.SecondTeam.Name
	}
	byIndex := map[int]string{}
	for _, option := range poll.Options {
		byIndex[option.Index] = option.Score.String()
	}

	for _, vote := range votes {
		if !wants[vote.UserID] {
			continue
		}
		payload, err := json.Marshal(common.ResultRecapNotification{
			UserID: vote.UserID.Value, ChatTitle: chatTitle, EventName: event.Name,
			FirstTeam: firstName, SecondTeam: secondName,
			Score: score, Predicted: byIndex[vote.OptionIndex], Points: deltas[vote.UserID],
		})
		if err != nil {
			return err
		}
		payloads = append(payloads, string(payload))
	}
	return enqueuePollMessages(ctx, s.outbox, poll.ID, "telegram.result-recap", payloads)
}

func (s *ResultSettlementService) logf(msg string, args ...any) {
	if s.log != nil {
		s.log.Warn(msg, args...)
	}
}

// displayNames indexes a leaderboard by user, so a message about one person
// can name them without a lookup of its own.
func displayNames(standings []scoring.UserStanding) map[common.UserID]string {
	names := make(map[common.UserID]string, len(standings))
	for _, st := range standings {
		names[st.UserID] = st.DisplayName
	}
	return names
}

func mapScoreLines(maps []competition.MapScore) []string {
	var out []string
	for _, m := range maps {
		out = append(out, fmt.Sprintf("%d. %s %d:%d", m.Position, m.Name, m.First, m.Second))
	}
	return out
}
