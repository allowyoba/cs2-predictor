package telegram

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

type topicPollReader interface {
	TopicPolls(context.Context, common.ChatID, time.Time, int64) ([]scoring.PendingPoll, error)
}

func (h *UpdateHandler) scheduleCommand(raw string) bool {
	text, ok := h.addressedText(raw)
	return ok && (text == "/schedule" || strings.HasPrefix(text, "/schedule "))
}

func (h *UpdateHandler) manageSchedule(ctx context.Context, msg *Message, s chat.Settings, text string) error {
	if msg.From == nil || !isGroupChat(msg.Chat) || !s.Active || msg.EphemeralMessageID != nil || s.ChatID.Value != msg.Chat.ID {
		return chat.ErrAccessDenied
	}
	user := common.UserID{Value: msg.From.ID}
	if err := h.requirePermission(ctx, s.ChatID, user, chat.PermissionManageGroupSettings); err != nil {
		return err
	}
	fields := strings.Fields(text)
	off := len(fields) == 2 && fields[1] == "off"
	if len(fields) != 1 && !off {
		return h.sendText(ctx, s.ChatID, h.Texts.Get("schedule.usage", s.Locale), msg.MessageThreadID)
	}
	key := postTarget(s.ChatID.Value, msg.MessageThreadID, "topic-schedule")
	err := h.updateSchedule(ctx, common.TopicSchedule{PublishedPost: key}, true, off)
	if errors.Is(err, errScheduleBusy) {
		return h.sendText(ctx, s.ChatID, h.Texts.Get("schedule.busy", s.Locale), msg.MessageThreadID)
	}
	if err == nil {
		h.logAdminAction(ctx, s.ChatID, msg.From, "schedule", strconv.FormatBool(!off))
	}
	return err
}

func (h *UpdateHandler) refreshSchedule(ctx context.Context, cb *CallbackQuery, s chat.Settings) (bool, error) {
	if cb.Message == nil || !isGroupChat(cb.Message.Chat) || cb.Message.Chat.ID != s.ChatID.Value || cb.Message.MessageID <= 0 || surfaceFrom(ctx) != nil {
		return false, chat.ErrAccessDenied
	}
	key := postTarget(s.ChatID.Value, cb.Message.MessageThreadID, "topic-schedule")
	key.MessageID = cb.Message.MessageID
	err := h.updateSchedule(ctx, common.TopicSchedule{PublishedPost: key}, false, false)
	if errors.Is(err, errScheduleBusy) {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("schedule.busy", s.Locale))
	}
	if errors.Is(err, errScheduleExpired) {
		return true, h.expiredButton(ctx, cb.ID, s.Locale)
	}
	if err != nil {
		return false, err
	}
	return true, h.toast(ctx, cb.ID, h.Texts.Get("schedule.current", s.Locale))
}

var errScheduleBusy = errors.New("schedule busy")
var errScheduleExpired = errors.New("schedule no longer active")

func (h *UpdateHandler) RefreshSchedules(ctx context.Context) {
	if h.Schedules == nil {
		return
	}
	due, err := h.Schedules.DueTopicSchedules(ctx, h.Clock.Now())
	if err != nil {
		h.Log.WarnContext(ctx, "schedule check failed", "reason", common.OperationalFailure(err))
		return
	}
	for _, b := range due {
		if ctx.Err() != nil {
			return
		}
		if b.LeaseUntil == nil {
			continue
		}
		if err := h.updateSchedule(ctx, b, false, false); err != nil && !errors.Is(err, errScheduleExpired) && !errors.Is(err, errScheduleBusy) {
			h.Log.WarnContext(ctx, "schedule refresh failed", "reason", common.OperationalFailure(err))
		}
	}
}

func (h *UpdateHandler) updateSchedule(ctx context.Context, key common.TopicSchedule, manage, off bool) error {
	if h.Schedules == nil || h.ScheduleLock == nil || key.ChatID >= 0 || key.TopicID < 0 {
		return chat.ErrAccessDenied
	}
	if key.LeaseUntil != nil {
		remaining := key.LeaseUntil.Sub(h.Clock.Now())
		if remaining <= 0 {
			return errScheduleExpired
		}
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, remaining)
		defer cancel()
	}
	name := fmt.Sprintf("cs2predictor:topic-schedule:%d:%d", key.ChatID, key.TopicID)
	acquired, err := h.ScheduleLock.Execute(ctx, name, func(ctx context.Context) error { return h.applySchedule(ctx, key, manage, off) })
	if err == nil && !acquired {
		return errScheduleBusy
	}
	return err
}

func currentSchedule(board, key common.TopicSchedule) bool {
	if !board.Enabled || key.MessageID <= 0 || board.MessageID != key.MessageID {
		return false
	}
	return key.LeaseUntil == nil || (board.LeaseUntil != nil && board.LeaseUntil.Equal(*key.LeaseUntil))
}

func (h *UpdateHandler) applySchedule(ctx context.Context, key common.TopicSchedule, manage, off bool) error {
	b, err := h.Schedules.TopicSchedule(ctx, key.ChatID, key.TopicID)
	if err != nil {
		return err
	}
	if b.ChatID != key.ChatID || b.TopicID != key.TopicID {
		return chat.ErrAccessDenied
	}
	if !manage && !currentSchedule(b, key) {
		return errScheduleExpired
	}
	// Explicit admin commands and callbacks do not borrow the background lease.
	b.LeaseUntil = key.LeaseUntil
	if off && !b.Enabled {
		return nil
	}
	s, err := h.Chats.Find(ctx, common.ChatID{Value: b.ChatID})
	if err != nil {
		return err
	}
	if s == nil || !s.Active || s.ChatID.Value != key.ChatID {
		return errScheduleExpired
	}
	return h.writeSchedule(ctx, b, *s, manage, off)
}

func (h *UpdateHandler) writeSchedule(ctx context.Context, b common.TopicSchedule, s chat.Settings, manage, off bool) error {
	reader, ok := h.Scoring.(topicPollReader)
	if !ok {
		return errors.New("schedule reader unavailable")
	}
	var items []scoring.PendingPoll
	if !off {
		var err error
		items, err = reader.TopicPolls(ctx, s.ChatID, h.Clock.Now(), b.TopicID)
		if err != nil {
			return err
		}
	}
	payload, scene := h.scheduleBody(s, b.TopicID, items, off)
	digest, err := h.scheduleDigest(ctx, s.ChatID, payload)
	if err != nil {
		return err
	}
	if b.Digest == digest && b.Enabled == !off && !manage {
		return nil
	}
	ctx = richContext(ctx, []any{richParagraph(stringValue(payload["text"]))})
	ctx = withCard(ctx, h.Cards, s.ChatID, scene)
	if err := h.deliverSchedule(ctx, &b, payload, manage, off); err != nil {
		if errors.Is(err, errScheduleExpired) && b.MessageID > 0 {
			return h.Schedules.SaveTopicSchedule(ctx, b, h.Clock.Now())
		}
		return err
	}
	b.Enabled, b.Digest = !off, digest
	return h.Schedules.SaveTopicSchedule(ctx, b, h.Clock.Now())
}

func (h *UpdateHandler) scheduleDigest(ctx context.Context, id common.ChatID, payload map[string]any) (string, error) {
	var motion, visual bool
	if prefs, ok := h.Chats.(common.NotifySwitchboard); ok {
		settings, err := prefs.NotifySettings(ctx, common.ScopeChat, id.Value)
		if err != nil {
			return "", err
		}
		motion = common.ChatNotificationEnabled(settings, common.ChatWidgetMotion)
		visual = common.ChatNotificationEnabled(settings, common.ChatVisualCards)
	}
	raw, err := json.Marshal([]any{payload, visual, motion})
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%x", sha256.Sum256(raw)), nil
}

const scheduleLimit = 6

func (h *UpdateHandler) scheduleBody(s chat.Settings, topic int64, items []scoring.PendingPoll, off bool) (map[string]any, matchcard.Scene) {
	locale := s.Locale
	zone := chatZone(s)
	title := h.Texts.Get("schedule.title", locale)
	scene := matchcard.Scene{Kind: "schedule", Header: h.Texts.Get("schedule.deadlines", locale, zone.String()), Footer: title, English: locale.Language() == "en"}
	lines := []string{bold(title) + "\n" + escapeHTML(scene.Header)}
	rows := [][]InlineButton{}
	for _, item := range items {
		if off || item.ChatID != s.ChatID || !item.ClosesAt.After(h.Clock.Now()) || postTarget(item.ChatID.Value, item.TopicID, "").TopicID != topic {
			continue
		}
		if len(scene.Scores) == scheduleLimit {
			lines = append(lines, h.Texts.Get("schedule.more", locale))
			break
		}
		at := item.ClosesAt.In(zone)
		when := at.Format("02.01 15:04")
		scene.Scores = append(scene.Scores, matchcard.ScoreRow{First: item.First, Second: item.Second, Score: at.Format("15:04"), Date: at.Format("02.01")})
		name := truncate(item.First, 28) + " — " + truncate(item.Second, 28)
		lines = append(lines, code(when)+"  "+escapeHTML(name))
		if link := common.TelegramMessageURL(s.ChatID.Value, &item.MessageID, item.TopicID); link != "" {
			rows = append(rows, []InlineButton{urlButton(h.Texts.Get("upcoming.vote_until", locale, when, truncate(item.First, 12), truncate(item.Second, 12)), link)})
		}
	}
	if len(scene.Scores) == 0 {
		scene.Footer = h.Texts.Get("schedule.empty", locale)
		if off {
			scene.Footer = h.Texts.Get("schedule.stopped", locale)
		}
		lines = append(lines, scene.Footer)
	}
	if !off {
		actions := []InlineButton{button(h.Texts.Get("schedule.refresh", locale), "schedule:refresh")}
		if link, ok := h.statsDeepLink(s.ChatID); ok {
			actions = append(actions, urlButton(h.Texts.Get("menu.stats", locale), link))
		}
		rows = append(rows, actions)
		if links := h.privateGroupLinks(s); len(links) != 0 {
			rows = append(rows, links)
		}
	}
	payload := map[string]any{"chat_id": s.ChatID.Value, "text": strings.Join(lines, "\n"), "parse_mode": "HTML", "reply_markup": InlineKeyboard{InlineKeyboard: rows}, "disable_notification": true}
	if topic > 0 {
		payload["message_thread_id"] = topic
	}
	return payload, scene
}

func (h *UpdateHandler) deliverSchedule(ctx context.Context, b *common.TopicSchedule, payload map[string]any, manage, off bool) error {
	if b.MessageID > 0 {
		editErr := editPublishedPost(ctx, h.Client, payload, &b.PublishedPost)
		var api *APIError
		switch {
		case editErr == nil, errors.As(editErr, &api) && api.IsNotModified():
		case api != nil && (api.IsEditUnavailable() || api.IsTopicUnavailable()):
			if !manage || off {
				b.Enabled = false
				b.Digest = ""
				return errScheduleExpired
			}
			b.MessageID = 0
		default:
			return editErr
		}
	}
	if b.MessageID == 0 {
		if !manage || off {
			return errScheduleExpired
		}
		// Never fall back to another topic or create a replacement in the background.
		raw, err := h.Client.Call(ctx, "sendMessage", payload)
		if err != nil {
			return err
		}
		var sent postResponse
		if json.Unmarshal(raw, &sent) != nil || sent.MessageID <= 0 {
			return errors.New("missing schedule message id")
		}
		b.MessageID, b.Media = sent.MessageID, sent.mediaKind()
	}
	return nil
}
