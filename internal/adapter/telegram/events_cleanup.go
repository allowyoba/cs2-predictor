package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// subscribedEventsPageSize bounds the "my tournaments" picker so the
// navigation and cleanup action remain reachable without excessive scroll.
const subscribedEventsPageSize = 10

// splitByLiveness separates subscriptions whose tournament can still
// produce a poll from those whose can't. A subscription whose event is no
// longer in the catalog at all counts as finished: nothing will ever come
// of it either, and leaving it unclassified would make it unclearable.
func splitByLiveness(subs []subscription.EventSubscription, byID map[common.EventID]competition.Event, now time.Time) (live, finished []subscription.EventSubscription) {
	for _, s := range subs {
		event, ok := byID[s.EventID]
		if ok && event.IsSubscribable(now) {
			live = append(live, s)
			continue
		}
		finished = append(finished, s)
	}
	return live, finished
}

func cleanupPrefix(source int) string { return "tour:cleanup:" + strconv.Itoa(source) + ":" }

func routeCleanup(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	raw, action, ok := strings.Cut(strings.TrimPrefix(data, "tour:cleanup:"), ":")
	source, err := strconv.ParseUint(raw, 10, 31)
	if !ok || err != nil {
		return false, newValidationError("invalid cleanup source")
	}
	if stamp, apply := strings.CutPrefix(action, "ok"); apply && len(stamp) == 12 {
		return h.cleanupFinished(ctx, cb, target, settings, int(source), stamp)
	}
	page, err := strconv.ParseUint(action, 10, 31)
	if err != nil {
		return false, newValidationError("invalid cleanup page")
	}
	return false, h.cleanupMenu(ctx, target, settings, int(source), int(page))
}

// Compare subscriptions by identity and creation time, independent of display order.
func cleanupStamp(id common.ChatID, subs []subscription.EventSubscription, byID map[common.EventID]competition.Event) (string, error) {
	versions := make(map[string]any, len(subs))
	for _, sub := range subs {
		event := byID[sub.EventID]
		versions[sub.EventID.Value.String()] = []any{sub.SubscribedAt.UTC(), sub.Origin, event.Name, event.Game}
	}
	return confirmationStamp([]any{id.Value, versions})
}

func (h *UpdateHandler) finishedSubscriptions(ctx context.Context, chatID common.ChatID) ([]subscription.EventSubscription, map[common.EventID]competition.Event, error) {
	subs, err := h.Subscriptions.ManagedSubscriptions(ctx, chatID)
	if err != nil {
		return nil, nil, err
	}
	byID, err := h.eventsByID(ctx, subs)
	if err != nil {
		return nil, nil, err
	}
	_, finished := splitByLiveness(subs, byID, h.Clock.Now())
	return finished, byID, nil
}

type subscriptionPage struct {
	items            []subscription.EventSubscription
	nav              []InlineButton
	index, remaining int
}

func pageOfSubscriptions(subs []subscription.EventSubscription, page int, prefix string) subscriptionPage {
	pages := max(1, (len(subs)+subscribedEventsPageSize-1)/subscribedEventsPageSize)
	page = clampPage(page, pages)
	first := page * subscribedEventsPageSize
	last := min(len(subs), first+subscribedEventsPageSize)
	nav := paginationRow(page, pages, fmt.Sprintf("%d / %d", page+1, pages), func(to int) string { return prefix + strconv.Itoa(to) })
	return subscriptionPage{items: subs[first:last], nav: nav, index: page, remaining: len(subs) - last}
}

// A finished tournament no longer needs a second manager to stop its polls.
func (h *UpdateHandler) cleanupMenu(ctx context.Context, target replyTarget, settings chat.Settings, source, page int) error {
	finished, byID, err := h.finishedSubscriptions(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	back := []InlineButton{h.backButton(settings.Locale, "tour:list:"+strconv.Itoa(source))}
	if len(finished) == 0 {
		return h.respond(ctx, target, managedScreenContext(target, settings, h.Texts.Get("events.cleanup_none", settings.Locale)), &InlineKeyboard{InlineKeyboard: [][]InlineButton{back}})
	}

	// Grouped by game for the same reason the lists are: a confirmation is
	// only useful if you can see at a glance what you are about to remove.
	visible := pageOfSubscriptions(finished, page, cleanupPrefix(source))
	events := make([]competition.Event, 0, len(visible.items))
	for _, s := range visible.items {
		event, ok := byID[s.EventID]
		if !ok {
			event = competition.Event{ID: s.EventID, Name: s.EventID.Value.String()}
		}
		events = append(events, event)
	}
	names := h.gameSectionLines(events, settings.Locale, func(e competition.Event) string {
		return "• " + escapeHTML(truncate(e.Name, 40))
	})
	text := h.Texts.Get("events.cleanup_confirm", settings.Locale, len(finished)) + "\n\n" + strings.Join(names, "\n")
	var rows [][]InlineButton
	if len(visible.nav) > 0 {
		rows = append(rows, visible.nav)
	}
	stamp, err := cleanupStamp(settings.ChatID, finished, byID)
	if err != nil {
		return err
	}
	apply := button(h.Texts.Get("events.cleanup_apply", settings.Locale, len(finished)), cleanupPrefix(source)+"ok"+stamp)
	apply.Style = "danger"
	rows = append(rows, []InlineButton{apply}, back)
	kb := InlineKeyboard{InlineKeyboard: rows}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &kb)
}

func (h *UpdateHandler) cleanupFinished(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, source int, stamp string) (bool, error) {
	stale := false
	var removed []common.EventID
	var names map[common.EventID]competition.Event
	err := h.withActiveGroup(ctx, settings.ChatID, func(txCtx context.Context, current chat.Settings) error {
		settings = current
		finished, byID, err := h.finishedSubscriptions(txCtx, settings.ChatID)
		if err != nil {
			return err
		}
		currentStamp, err := cleanupStamp(settings.ChatID, finished, byID)
		if err != nil {
			return err
		}
		if currentStamp != stamp || len(finished) == 0 {
			stale = true
			return nil
		}
		names = byID
		removed, err = h.Subscriptions.ArchiveFinished(txCtx, settings.ChatID, finished)
		return err
	})
	if err != nil {
		return false, err
	}
	if stale {
		if err := h.toast(ctx, cb.ID, h.Texts.Get("events.cleanup_changed", settings.Locale)); err != nil {
			return false, err
		}
		return true, h.cleanupMenu(ctx, target, settings, source, 0)
	}
	for _, id := range removed {
		h.logAdminAction(ctx, settings.ChatID, &cb.From, "unsubscribe", names[id].Name)
	}
	if len(removed) > 0 {
		h.recordAdminAction("cleanup_finished", "applied")
	}
	if err := h.toast(ctx, cb.ID, h.Texts.Get("events.cleanup_done", settings.Locale, len(removed))); err != nil {
		return false, err
	}
	return true, h.subscribedEventsPage(ctx, target, settings, true, source)
}
