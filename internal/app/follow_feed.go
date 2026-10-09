package app

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
)

func (s *CompetitionSynchronization) deliverFollowMatches(ctx context.Context, match competition.Match) error {
	if s.FollowFeed == nil {
		return nil
	}
	followers, err := s.FollowFeed.FollowersForMatch(ctx, match.ID)
	if err != nil {
		return err
	}
	sent := map[common.ChatID]bool{}
	for _, sub := range followers {
		if err := s.FollowFeed.RecordFollowMatch(ctx, sub, match.ID); err != nil {
			return err
		}
		if sent[sub.ChatID] {
			continue
		}
		sent[sub.ChatID] = true
		settings, err := s.Chats.Find(ctx, sub.ChatID)
		if err != nil {
			return err
		}
		if settings == nil || !settings.Active {
			continue
		}
		topic, err := s.Chats.EventTopic(ctx, sub.ChatID, match.EventID)
		if err != nil {
			return err
		}
		if topic == nil {
			topic = settings.DefaultTopicID
		}
		if _, err := s.Predictions.Create(ctx, match, sub.ChatID, topic); err != nil {
			s.Log.Warn("follow match poll failed", "chatId", sub.ChatID.Value, "matchId", match.ID.Value, "error", err)
		}
	}
	return nil
}
