package app

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"time"
)

func (s *CompetitionSynchronization) deliverFollowMatches(ctx context.Context, match competition.Match) (resultErr error) {
	start := time.Now()
	count := 0
	result := "success"
	defer func() {
		if resultErr != nil {
			result = "error"
		}
		if s.Metrics != nil {
			s.Metrics.RecordBusiness("follow_delivery", result, time.Since(start), count)
		}
	}()
	if s.FollowFeed == nil {
		result = "disabled"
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
		settings, err := publicationChat(ctx, s.Chats, sub.ChatID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if settings == nil || !settings.Active {
			continue
		}
		topic, err := publicationTopic(ctx, s.Chats, *settings, match.EventID)
		if err != nil {
			failures = append(failures, err)
			continue
		}
		_, created, err := s.Predictions.Ensure(ctx, match, sub.ChatID, topic)
		if err != nil {
			failures = append(failures, err)
		} else if created {
			count++
		}
	}
	return errors.Join(failures...)
}
