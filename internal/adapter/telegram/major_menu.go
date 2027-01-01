package telegram

import (
	"context"
	"encoding/base64"
	"errors"

	"strconv"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type majorAction struct {
	event  common.EventID
	page   int
	choice string
}

func (a majorAction) route(prefix string) string {
	return "mf:" + prefix + ":" + a.choice + ":" + base64.RawURLEncoding.EncodeToString(a.event.Value[:]) + ":" + strconv.FormatInt(int64(a.page), 36)
}

func parseMajorAction(data string) (majorAction, error) {
	parts := strings.Split(data, ":")
	invalid := newValidationError("invalid final stage action")
	if len(parts) != 5 {
		return majorAction{}, invalid
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[3])
	if err != nil {
		return majorAction{}, invalid
	}
	id, err := uuid.FromBytes(raw)
	page, parseErr := strconv.ParseUint(parts[4], 36, 20)
	if err != nil || id == uuid.Nil || parseErr != nil {
		return majorAction{}, invalid
	}
	return majorAction{common.EventID{Value: id}, int(page), parts[2]}, nil
}

var majorChoices = map[string]string{
	"on": "major.enable", "off": "major.disable",
	"0": "major.compact", "1": "major.full_lists", "2": "major.final_focus",
}

func routeMajorChange(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	route, stamp, _ := strings.Cut(data, ".")
	a, err := parseMajorAction(route)
	if err != nil {
		return false, err
	}
	key, ok := majorChoices[a.choice]
	if !ok {
		return false, newValidationError("invalid final stage choice")
	}
	event, err := h.subscribedEvent(ctx, s.ChatID, a.event)
	if err != nil {
		return false, err
	}
	if !majorFinalEligible(event) || !event.IsSubscribable(h.Clock.Now()) {
		return true, h.expiredButton(ctx, cb.ID, s.Locale)
	}
	if strings.HasPrefix(data, "mf:p:") {
		return h.previewFinalStage(ctx, cb.ID, target, s, a, key, event.Name)
	}
	err = chat.WithSettingsTransaction(ctx, h.Chats, s.ChatID, func(tx context.Context) error { return h.applyMajorChoice(tx, s.ChatID, a, stamp) })
	if errors.Is(err, errFinalWindowChanged) {
		return h.previewFinalStage(ctx, cb.ID, target, s, a, key, event.Name)
	}
	if err != nil {
		return false, err
	}
	return false, h.eventDetailsPage(ctx, target, s, a.event, true, a.page)
}

var errFinalWindowChanged = errors.New("final stage window changed")

func windowStamp(w scoring.FinalStageWindow) string {
	// Pack the displayed scope and deadline within Telegram's callback limit.
	scope := int64(w.Matches) * 2
	if w.StageThree {
		scope++
	}
	return strconv.FormatInt(w.Deadline.Unix()<<20|scope, 36)
}

func (h *UpdateHandler) previewFinalStage(ctx context.Context, callback string, target replyTarget, s chat.Settings, a majorAction, key, name string) (bool, error) {
	confirm := a.route("a")
	note := "major.layout_note"
	if a.choice == "on" || a.choice == "off" {
		note = key + "_note"
	}
	description := h.Texts.Get(note, s.Locale)
	if a.choice == "on" {
		window, err := h.finalStageWindow(ctx, a.event)
		if err != nil {
			return false, err
		}
		if !window.Deadline.After(h.Clock.Now()) {
			return true, h.expiredButton(ctx, callback, s.Locale)
		}
		confirm += "." + windowStamp(window)
		scope := ternary(window.StageThree, "major.scope_three", "major.scope_playoffs")
		description = h.Texts.Get("major.enable_note", s.Locale, h.Texts.Get(scope, s.Locale), window.Matches, window.Deadline.In(chatZone(s)).Format("02.01.2006 15:04 MST"))
	}
	text := bold(escapeHTML(name)) + "\n" + h.Texts.Get(key, s.Locale) + "\n\n" + description
	rows := [][]InlineButton{{button(h.Texts.Get("odds.apply", s.Locale), confirm)}, {h.backButton(s.Locale, tournamentDetailsRoute(a.event, true, a.page))}}
	return false, h.respond(ctx, target, managedScreenContext(target, s, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) applyMajorChoice(ctx context.Context, id common.ChatID, a majorAction, stamp string) error {
	store, ok := h.Chats.(scoring.MajorFinalStore)
	if !ok {
		return chat.ErrAccessDenied
	}
	on, err := store.MajorFinalEnabled(ctx, id, a.event)
	if err != nil {
		return err
	}
	if a.choice == "on" || a.choice == "off" {
		enabled := a.choice == "on"
		if enabled == on {
			return nil
		}
		if enabled {
			window, err := h.finalStageWindow(ctx, a.event)
			if err != nil {
				return err
			}
			if !window.Deadline.After(h.Clock.Now()) || stamp != windowStamp(window) {
				return errFinalWindowChanged
			}
		}
		return store.SetMajorFinalEnabled(ctx, id, a.event, enabled)
	}
	return h.applyFinalLayout(ctx, id, a, on)
}

func (h *UpdateHandler) applyFinalLayout(ctx context.Context, id common.ChatID, a majorAction, on bool) error {
	layouts, ok := h.Chats.(scoring.MajorFinalFormatStore)
	if !ok || !on {
		return chat.ErrAccessDenied
	}
	current, err := layouts.MajorFinalLayout(ctx, id, a.event)
	if err != nil {
		return err
	}
	value, _ := strconv.Atoi(a.choice)
	layout := scoring.MajorFinalLayout(value)
	if current == layout {
		return nil
	}
	changed, err := layouts.SetMajorFinalLayout(ctx, id, a.event, layout)
	if err == nil && !changed {
		return chat.ErrAccessDenied
	}
	return err
}

func majorBoardRoute(back string, page int) string {
	origin := "r"
	tail := strings.TrimPrefix(back, "rank:p:e:")
	if strings.HasPrefix(back, "tour:") {
		origin, tail, _ = strings.Cut(strings.TrimPrefix(back, "tour:"), ":")
	}
	id, rest, more := strings.Cut(tail, ":")
	if parsed, err := uuid.Parse(id); err == nil {
		id = base64.RawURLEncoding.EncodeToString(parsed[:])
		if origin == "r" {
			origin = "e"
		}
	}
	if more {
		id += ":" + rest
	}
	return "rank:j" + origin + strconv.FormatInt(int64(page), 36) + ":" + id
}

func parseMajorBoard(data string) (common.EventID, int, string, error) {
	raw, tail, ok := strings.Cut(strings.TrimPrefix(data, "rank:j"), ":")
	invalid := newValidationError("invalid final stage board")
	if !ok || len(raw) < 2 {
		return common.EventID{}, 0, "", invalid
	}
	page, err := strconv.ParseUint(raw[1:], 36, 20)
	if err != nil {
		return common.EventID{}, 0, "", invalid
	}
	token, rest, more := strings.Cut(tail, ":")
	bytes, err := base64.RawURLEncoding.Strict().DecodeString(token)
	if err != nil || len(bytes) != 16 {
		return common.EventID{}, 0, "", invalid
	}
	id := common.EventID{Value: uuid.UUID(bytes)}
	if raw[0] == 'v' || raw[0] == 'm' {
		var source uint64
		if more {
			source, err = strconv.ParseUint(rest, 36, 20)
			if err != nil {
				return common.EventID{}, 0, "", invalid
			}
		}
		return id, int(page), tournamentDetailsRoute(id, raw[0] == 'm', int(source)), nil
	}
	if raw[0] == 'e' {
		tail = compactUUID(id.Value) + ":" + rest
	} else if raw[0] != 'r' {
		return common.EventID{}, 0, "", invalid
	}
	back := "rank:p:e:" + tail
	_, err = parseRankingPage(back)
	return id, int(page), back, err
}
