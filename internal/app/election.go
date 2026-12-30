package app

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type ElectionGateway interface {
	PresentElection(context.Context, chat.Settings, election.Ballot)
	OpenElection(context.Context, chat.Settings, election.Ballot) (string, int64, error)
	CloseElection(context.Context, election.Ballot) ([]int, error)
	UnpinElection(context.Context, election.Ballot)
}

type ElectionService struct {
	Chats    chat.Repository
	Active   chat.ActiveChatLister
	Scoring  scoring.Repository
	Store    election.Store
	Switches common.NotifySwitchboard
	Gateway  ElectionGateway
	Clock    common.Clock
	Lock     common.ClusterLock
	Outbox   common.Outbox
	RunTx    TxRunner
	Log      *slog.Logger
}

func (s *ElectionService) Dispatch(ctx context.Context) {
	_, err := s.Lock.Execute(ctx, "cs2predictor:annual-election", func(ctx context.Context) error { return s.dispatch(ctx) })
	if err != nil {
		s.Log.Error("annual election dispatch failed", "reason", common.OperationalFailure(err))
	}
}
func (s *ElectionService) dispatch(ctx context.Context) error {
	chats, err := s.Active.ListActive(ctx)
	if err != nil {
		return err
	}
	for _, settings := range chats {
		if settings.ChatID.Value >= 0 {
			continue
		}
		now := s.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone))
		// January 2 gives the previous year's final settlements a recovery day.
		if now.Month() != time.January || now.Day() < 2 || now.Day() > 7 || (now.Day() == 2 && now.Hour() < 12) {
			continue
		}
		if err := s.prepare(ctx, settings, now.Year()-1); err != nil {
			s.Log.Error("prepare annual election", "reason", common.OperationalFailure(err))
		}
	}
	pending, err := s.Store.Pending(ctx)
	if err != nil {
		return err
	}
	for _, b := range pending {
		if err := s.advance(ctx, b); err != nil {
			s.Log.Error("advance annual election", "year", b.Year, "round", b.Round, "reason", common.OperationalFailure(err))
		}
	}
	return nil
}
func (s *ElectionService) prepare(ctx context.Context, settings chat.Settings, year int) error {
	enabled, err := election.Enabled(ctx, s.Switches, settings.ChatID.Value)
	if err != nil || !enabled {
		return err
	}
	b, err := s.Store.Find(ctx, settings.ChatID.Value, year, 1)
	if err != nil || b != nil {
		return err
	}
	rows, err := s.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForYear(year))
	if err != nil {
		return err
	}
	candidates := election.Ranking(rows, settings.ChatID.Value, year)
	b = &election.Ballot{ChatID: settings.ChatID.Value, Year: year, Round: 1, Candidates: candidates, TopicID: settings.DefaultTopicID, Deadline: s.Clock.Now()}
	if len(candidates) < 3 {
		b.Finished = true
	} else {
		b.Candidates = candidates[:3]
		for i := len(b.Candidates) - 1; i > 0; i-- {
			draw, err := rand.Int(rand.Reader, big.NewInt(int64(i+1)))
			if err != nil {
				return err
			}
			j := int(draw.Int64())
			b.Candidates[i], b.Candidates[j] = b.Candidates[j], b.Candidates[i]
		}
	}
	_, err = s.Store.Create(ctx, *b)
	return err
}
func (s *ElectionService) advance(ctx context.Context, b election.Ballot) error {
	if b.Finished {
		return nil
	}
	settings, err := s.Chats.Find(ctx, common.ChatID{Value: b.ChatID})
	if err != nil || settings == nil {
		return err
	}
	if b.PollID == "" {
		return s.open(ctx, *settings, b)
	}
	if !b.Closed {
		if s.Clock.Now().Before(b.Deadline) {
			return nil
		}
		counts, err := s.Gateway.CloseElection(ctx, b)
		if err != nil {
			return err
		}
		if len(counts) != len(b.Candidates) {
			return fmt.Errorf("invalid election counts")
		}
		b.Counts = counts
		b.Closed = true
		if saved, err := s.Store.CloseBallot(ctx, b.PollID, counts); err != nil || !saved {
			return err
		}
	}
	return s.finish(ctx, b)
}

func (s *ElectionService) finish(ctx context.Context, b election.Ballot) error {
	leaders := election.Leaders(b)
	return s.RunTx(ctx, func(tx context.Context) error {
		if len(leaders) == 1 {
			winner := leaders[0].UserID
			b.WinnerID = &winner
		}
		// A tied runoff has no winner; the recap reports the tie explicitly.
		finished, err := s.Store.Finish(tx, b)
		if err != nil || !finished {
			return err
		}
		if len(leaders) > 1 && b.Round == 1 {
			next := election.Ballot{ChatID: b.ChatID, Year: b.Year, Round: 2, Candidates: leaders, TopicID: b.TopicID, Deadline: s.Clock.Now()}
			if _, err := s.Store.Create(tx, next); err != nil {
				return err
			}
		}
		payload, err := json.Marshal(b)
		if err != nil {
			return err
		}
		_, err = s.Outbox.Enqueue(tx, "TELEGRAM_CHAT", fmt.Sprintf("%d:player-year:%d:%d", b.ChatID, b.Year, b.Round), "telegram.player-year", string(payload))
		return err
	})
}

func (s *ElectionService) open(ctx context.Context, settings chat.Settings, b election.Ballot) error {
	localNow := s.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone))
	if b.Round == 1 && (localNow.Year() != b.Year+1 || localNow.Month() != time.January || localNow.Day() > 7) {
		_, err := s.Store.Finish(ctx, b)
		return err
	}

	if !settings.Active {
		return nil
	}
	enabled, err := election.Enabled(ctx, s.Switches, b.ChatID)
	if err != nil {
		return err
	}
	if !enabled && b.Round == 1 {
		return nil
	}
	if _, quiet := settings.QuietUntil(s.Clock.Now()); quiet && !settings.QuietSilent {
		return nil
	}
	duration := 72 * time.Hour
	if b.Round == 2 {
		duration = 24 * time.Hour
	}
	b.Deadline = s.Clock.Now().Add(duration)
	return s.sendBallot(ctx, settings, b)
}

func (s *ElectionService) sendBallot(ctx context.Context, settings chat.Settings, b election.Ballot) error {
	token, err := s.Store.ClaimSend(ctx, b)
	if err != nil || token == "" {
		return err
	}
	b.PollID, b.MessageID, err = s.Gateway.OpenElection(ctx, settings, b)
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if errors.Is(err, election.ErrNotSent) {
		return errors.Join(err, s.Store.ReleaseSend(saveCtx, b, token))
	}
	if err != nil {
		return err
	}
	if b.PollID == "" || b.MessageID <= 0 {
		return errors.New("election receipt missing")
	}
	if err = s.Store.Sent(saveCtx, b, token); err != nil {
		return err
	}
	s.Gateway.PresentElection(ctx, settings, b)
	return nil
}
