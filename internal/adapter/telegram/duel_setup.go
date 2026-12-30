package telegram

import (
	"context"
	"fmt"
	"math/bits"
	"strconv"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
)

func (d duelPanel) setup(ctx context.Context, group chat.Settings, a []string) error {
	back := d.backButton(d.locale, duelHome(group.ChatID, d.history))
	if d.BotUsername == "" {
		return d.show(ctx, d.txt("link_unavailable"), [][]InlineButton{{back}})
	}
	if a[0] == "make" && len(a) == 5 {
		return d.create(ctx, group, a)
	}
	scope := scoring.DuelScope(a[0])
	if scope != scoring.DuelDay && scope != scoring.DuelEvent && scope != scoring.DuelPicks {
		return scoring.ErrDuelUnavailable
	}
	options, err := d.repo.DuelOptions(ctx, group.ChatID, d.Clock.Now())
	if err != nil {
		return err
	}
	if len(options) == 0 {
		return d.show(ctx, d.txt("empty"), [][]InlineButton{{back}})
	}
	zone := chatZone(group)
	fingerprint := scoring.DuelFingerprint(options, zone)
	selected, err := duelCheckedOptions(a, scope, fingerprint, len(options))
	if err != nil {
		return err
	}
	header := bold(d.txt(a[0])) + " · " + escapeHTML(truncate(group.Title, 40)) + "\n" + d.txt("choose_"+a[0], escapeHTML(zone.String()))
	key := playerGroupKey(group.ChatID)
	create := fmt.Sprintf("vs:make:%s:%s:%s:", key, scope, fingerprint)
	rows := d.choices(scope, options, zone, selected, create, "vs:picks:"+key+":"+fingerprint+":")
	if selected > 0 {
		rows = append(rows, []InlineButton{button(d.txt("create", bits.OnesCount64(selected)), create+strconv.FormatUint(selected, 36))})
	}
	return d.show(ctx, header, append(rows, []InlineButton{back}))
}

func (d duelPanel) choices(scope scoring.DuelScope, options []scoring.DuelOption, zone *time.Location, selected uint64, create, toggle string) [][]InlineButton {
	var rows [][]InlineButton
	seen := map[string]bool{}
	for i, o := range options {
		date := o.ClosesAt.In(zone).Format("02.01 15:04")
		bit := uint64(1) << i
		cb := create + strconv.FormatUint(bit, 36)
		var label, identity string
		switch scope {
		case scoring.DuelDay:
			label = date[:5]
			identity = o.ClosesAt.In(zone).Format(time.DateOnly)
		case scoring.DuelEvent:
			label = truncate(o.Event, 42)
			identity = o.EventID.Value.String()
		case scoring.DuelPicks:
			prefix := "○ "
			if selected&bit != 0 {
				prefix = "✓ "
			}
			label = prefix + date + " · " + truncate(o.First, 15) + " — " + truncate(o.Second, 15)
			identity = o.Poll.Value.String()
			cb = toggle + strconv.FormatUint(selected^bit, 36)
		}
		if seen[identity] {
			continue
		}
		seen[identity] = true
		rows = append(rows, []InlineButton{button(label, cb)})
	}
	return rows
}

func (d duelPanel) create(ctx context.Context, group chat.Settings, a []string) error {
	mask, err := strconv.ParseUint(a[4], 36, 16)
	if err != nil {
		return scoring.ErrDuelUnavailable
	}
	selection := scoring.DuelSelection{Scope: scoring.DuelScope(a[2]), Fingerprint: a[3], Mask: uint16(mask)}
	id, err := d.repo.CreateDuel(ctx, group.ChatID, d.user, selection, d.Clock.Now())
	if err != nil {
		return err
	}
	return d.detail(ctx, group, id, 0)
}

func duelCheckedOptions(a []string, scope scoring.DuelScope, fingerprint string, n int) (uint64, error) {
	if len(a) == 2 {
		return 0, nil
	}
	if scope != scoring.DuelPicks || len(a) != 4 || a[2] != fingerprint {
		return 0, scoring.ErrDuelUnavailable
	}
	mask, err := strconv.ParseUint(a[3], 36, 16)
	if err != nil || mask>>n != 0 {
		return 0, scoring.ErrDuelUnavailable
	}
	return mask, nil
}
