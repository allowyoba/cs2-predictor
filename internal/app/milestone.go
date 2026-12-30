package app

import (
	"context"
	"encoding/json"
	"log/slog"
	"sort"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// MilestoneService records chat achievements inside the scoring transaction.
type MilestoneService struct {
	Milestones scoring.MilestoneRepository
	Outbox     common.Outbox
	Gate       NotifyGate
	Clock      common.Clock
	Log        *slog.Logger
}

// Record checks the users whose correct totals changed.
func (s *MilestoneService) Record(ctx context.Context, chatID common.ChatID, names map[common.UserID]string,
	awards []scoring.Award) error {
	if s == nil || s.Milestones == nil {
		return nil
	}
	correct := map[common.UserID]bool{}
	for _, award := range awards {
		if award.Kind == scoring.AwardExactScore || award.Kind == scoring.AwardOutcome {
			correct[award.UserID] = true
		}
	}
	users := make([]common.UserID, 0, len(correct))
	for userID := range correct {
		users = append(users, userID)
	}
	sort.Slice(users, func(i, j int) bool { return users[i].Value < users[j].Value })
	for _, userID := range users {
		if err := s.RecordRound(ctx, chatID, userID, names[userID], scoring.MilestoneCorrect); err != nil {
			return err
		}
	}
	gained := map[common.UserID]int{}
	for _, award := range awards {
		if award.Kind == scoring.AwardExactScore {
			gained[award.UserID]++
		}
	}
	for userID, justGained := range gained {
		if err := s.recordOne(ctx, chatID, userID, names[userID], justGained); err != nil {
			s.Log.Warn("milestone check failed", "chatId", chatID.Value, "userId", userID.Value, "error", err)
		}
	}
	return nil
}

func (s *MilestoneService) recordOne(ctx context.Context, chatID common.ChatID, userID common.UserID,
	displayName string, justGained int) error {
	after, err := s.Milestones.ExactCount(ctx, chatID, userID)
	if err != nil {
		return err
	}
	milestone, crossed := scoring.CrossedMilestone(after-justGained, after)
	if !crossed {
		return nil
	}
	now := s.Clock.Now()
	// The journey is read before the claim, so the "previous milestone"
	// it looks for is the one before this — claiming first would make this
	// milestone its own predecessor and report a gap of zero days.
	journey, err := s.Milestones.MilestoneJourney(ctx, chatID, userID, milestone)
	if err != nil {
		return err
	}
	claimed, err := s.Milestones.ClaimMilestone(ctx, chatID, userID, milestone, now)
	if err != nil || !claimed {
		return err
	}
	// Claimed either way: the achievement is theirs whether or not the room
	// asked to hear about it, and it still belongs on their own shelf.
	wanted, err := s.Gate.ChatWants(ctx, chatID, common.ChatNotifyMilestones)
	if err != nil || !wanted {
		return err
	}

	// Both set here rather than trusted from the repository: the caller is
	// the one that knows which milestone this is and when it landed, and a
	// journey missing either would quietly report a rate of zero.
	journey.Milestone, journey.ReachedAt = milestone, now
	notification := common.MilestoneNotification{
		ChatID: chatID.Value, UserID: userID.Value, DisplayName: displayName,
		Milestone: milestone, Predictions: journey.Predictions, Events: journey.Events,
		AccuracyPercent: journey.AccuracyPercent(),
		Days:            journey.DaysTaken(), DaysSincePrevious: journey.DaysSincePrevious(),
	}
	payload, err := json.Marshal(notification)
	if err != nil {
		return err
	}
	aggregateID := chatID.String() + ":" + userID.String()
	_, err = s.Outbox.Enqueue(ctx, "MILESTONE", aggregateID, "telegram.milestone", string(payload))
	return err
}

func (s *MilestoneService) RecordRound(ctx context.Context, chatID common.ChatID, userID common.UserID, name, kind string) error {
	if s == nil {
		return nil
	}
	repo, ok := s.Milestones.(scoring.RoundMilestoneRepository)
	if !ok {
		return nil
	}
	milestone, err := repo.AdvanceMilestone(ctx, chatID, userID, kind, s.Clock.Now())
	if err != nil || milestone == 0 {
		return err
	}
	wanted, err := s.Gate.ChatWants(ctx, chatID, common.ChatNotifyMilestones)
	if err != nil || !wanted {
		return err
	}
	payload, err := json.Marshal(common.MilestoneNotification{ChatID: chatID.Value, UserID: userID.Value, DisplayName: name, Kind: kind, Milestone: milestone})
	if err != nil {
		return err
	}
	_, err = s.Outbox.Enqueue(ctx, "MILESTONE", chatID.String()+":"+userID.String(), "telegram.milestone", string(payload))
	return err
}
