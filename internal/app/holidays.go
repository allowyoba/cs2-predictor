package app

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type HolidayScheduler struct {
	Chats interface {
		ListActive(context.Context) ([]chat.Settings, error)
	}
	Store    ScheduledReportStore
	Switches common.NotifySwitchboard
	Outbox   common.Outbox
	Lock     common.ClusterLock
	Clock    common.Clock
	RunTx    TxRunner
	Log      *slog.Logger
}

func (s *HolidayScheduler) Dispatch(ctx context.Context) {
	_, err := s.Lock.Execute(ctx, "cs2predictor:holiday-greetings", s.dispatch)
	if err != nil {
		s.Log.Error("holiday greeting scheduling failed", "reason", common.OperationalFailure(err))
	}
}

func (s *HolidayScheduler) dispatch(ctx context.Context) error {
	chats, err := s.Chats.ListActive(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, settings := range chats {
		if err := ctx.Err(); err != nil {
			return err
		}
		if !settings.Active {
			continue
		}
		local := s.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone))
		kind := common.HolidayOn(local)
		if kind == "" || local.Hour() < 10 {
			continue
		}
		if err := s.enqueue(ctx, common.HolidayGreeting{ChatID: settings.ChatID.Value, Kind: kind, Date: local.Format("2006-01-02")}); err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(failures...)
}

func (s *HolidayScheduler) enqueue(ctx context.Context, n common.HolidayGreeting) error {
	return s.RunTx(ctx, func(ctx context.Context) error {
		id := common.ChatID{Value: n.ChatID}
		on, err := (NotifyGate{Switches: s.Switches}).ChatWants(ctx, id, n.Kind)
		if err != nil || !on {
			return err
		}
		claimed, err := s.Store.Claim(ctx, id, "HOLIDAY", string(n.Kind)+":"+n.Date)
		if err != nil || !claimed {
			return err
		}
		raw, err := json.Marshal(n)
		if err != nil {
			return err
		}
		_, err = s.Outbox.Enqueue(ctx, "CHAT", strconv.FormatInt(n.ChatID, 10), common.HolidayGreetingEvent, string(raw))
		return err
	})
}
