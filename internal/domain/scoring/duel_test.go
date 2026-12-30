package scoring

import (
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/platform/common"
)

func TestDuelPlanCalendarAndOutdatedKeyboard(t *testing.T) {
	zone, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.March, 29, 0, 0, 0, 0, zone)
	now := start.Add(-time.Hour)
	tournament := common.NewEventID()
	options := []DuelOption{
		{Poll: common.NewPollID(), EventID: tournament, ClosesAt: start.Add(time.Hour)},
		{Poll: common.NewPollID(), EventID: common.NewEventID(), ClosesAt: start.Add(22 * time.Hour)},
		{Poll: common.NewPollID(), EventID: tournament, ClosesAt: start.AddDate(0, 0, 1)},
	}
	selection := DuelSelection{Scope: DuelDay, Mask: 1, Fingerprint: DuelFingerprint(options, zone)}
	day, err := selection.Plan(options, zone, now)
	if err != nil || len(day.Polls) != 2 || !day.Expires.Equal(options[0].ClosesAt) || day.End.Sub(day.Start) != 23*time.Hour {
		t.Fatal("local day or expiry")
	}
	selection.Scope = DuelEvent
	event, err := selection.Plan(options, zone, now)
	if err != nil || len(event.Polls) != 2 || event.Polls[1] != options[2].Poll {
		t.Fatal("event mix")
	}
	selection.Mask = 3
	if _, err := selection.Plan(options, zone, now); !errors.Is(err, ErrDuelUnavailable) {
		t.Fatal("two anchors")
	}
	selection.Scope = DuelPicks
	selected, err := selection.Plan(options, zone, now)
	if err != nil || len(selected.Polls) != 2 || selected.Polls[1] != options[1].Poll {
		t.Fatal("manual selection")
	}
	for _, mask := range []uint16{0, 8, 1 << 15} {
		selection.Mask = mask
		if _, err := selection.Plan(options, zone, now); !errors.Is(err, ErrDuelUnavailable) {
			t.Fatal("invalid selection accepted")
		}
	}
	selection.Mask = 1
	options[0], options[1] = options[1], options[0]
	if _, err := selection.Plan(options, zone, now); !errors.Is(err, ErrDuelUnavailable) {
		t.Fatal("ordered list changed")
	}
}
