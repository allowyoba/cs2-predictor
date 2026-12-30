package app

import (
	"context"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func TestHolidaySchedulerUsesLocalDateHourAndIndependentOptIns(t *testing.T) {
	for _, tc := range []struct {
		name, at, zone string
		on             common.ChatNotificationKind
		inactive       bool
		want           int
	}{
		{name: "new year", at: "2027-01-01T07:00:00Z", on: common.ChatHolidayNewYear, want: 1},
		{name: "before morning", at: "2027-01-01T06:59:59Z", on: common.ChatHolidayNewYear},
		{name: "default off", at: "2027-01-01T07:00:00Z"},
		{name: "another holiday enabled", at: "2027-01-01T07:00:00Z", on: common.ChatHolidayChristmas},
		{name: "christmas", at: "2027-01-07T07:00:00Z", on: common.ChatHolidayChristmas, want: 1},
		{name: "victory day", at: "2027-05-09T07:00:00Z", on: common.ChatHolidayVictoryDay, want: 1},
		{name: "ordinary day", at: "2027-05-10T07:00:00Z", on: common.ChatHolidayVictoryDay},
		{name: "local date ahead of UTC", at: "2026-12-31T23:00:00Z", zone: "Pacific/Auckland", on: common.ChatHolidayNewYear, want: 1},
		{name: "local date behind UTC", at: "2027-01-01T07:00:00Z", zone: "America/Los_Angeles", on: common.ChatHolidayNewYear},
		{name: "inactive", at: "2027-01-01T07:00:00Z", on: common.ChatHolidayNewYear, inactive: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			at, err := time.Parse(time.RFC3339, tc.at)
			if err != nil {
				t.Fatal(err)
			}
			zone := tc.zone
			if zone == "" {
				zone = "Europe/Moscow"
			}
			outbox := &fakeSyncOutbox{}
			s := &HolidayScheduler{
				Chats: &eveChats{settings: []chat.Settings{{ChatID: common.ChatID{Value: -1}, Active: !tc.inactive, Timezone: zone}}},
				Store: newEveStore(), Switches: onlyKind{kind: string(tc.on)}, Outbox: outbox, Clock: fixedClock{now: at}, RunTx: identityTx,
			}
			for range 2 {
				if err := s.dispatch(context.Background()); err != nil {
					t.Fatal(err)
				}
			}
			if len(outbox.enqueued) != tc.want {
				t.Fatalf("queued %d messages; want %d", len(outbox.enqueued), tc.want)
			}
			if tc.want > 0 && outbox.enqueued[0].eventType != common.HolidayGreetingEvent {
				t.Fatalf("unexpected event: %+v", outbox.enqueued[0])
			}
		})
	}
}
