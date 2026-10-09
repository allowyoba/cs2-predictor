package app

import (
	"context"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/platform/common"
	"errors"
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
	var failures []error
	for _, sub := range followers {
		if err := s.FollowFeed.RecordFollowMatch(ctx, sub, match.ID); err != nil {
			failures = append(failures, err)
			continue
		}
		if sent[sub.ChatID] {
			continue
		}
		sent[sub.ChatID] = true
		settings, err := s.Chats.Find(ctx, sub.ChatID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if settings == nil || !settings.Active {
			continue
		}
		topic, err := s.Chats.EventTopic(ctx, sub.ChatID, match.EventID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if topic == nil {
			topic = settings.DefaultTopicID
		}
		if _, err := s.Predictions.Create(ctx, match, sub.ChatID, topic); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}
