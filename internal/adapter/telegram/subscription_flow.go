package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"slices"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// Adding and removing a chat's tournament subscriptions, including the
// two-manager confirmation dance that guards a removal.

// --- subscribe / unsubscribe / event-topic ---

//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func (h *UpdateHandler) subscribe(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, idStr string) (bool, error) {
	id, err := uuid.Parse(idStr)
	if err != nil {
		return false, newValidationError("invalid event id")
	}
	eventID := common.EventID{Value: id}
	event, err := h.Catalog.FindEvent(ctx, eventID)
	if err != nil {
		return false, err
	}
	if event == nil {
		return false, nil
	}
	if !event.IsSubscribable(h.Clock.Now()) {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("events.finished", settings.Locale))
	}
	current, err := h.Subscriptions.Subscriptions(ctx, settings.ChatID)
	if err != nil {
		return false, err
	}
	for _, existing := range current {
		if existing.EventID == eventID {
			return true, h.toast(ctx, cb.ID, h.Texts.Get("events.already_added", settings.Locale))
		}
	}

	sub := subscription.EventSubscription{ChatID: settings.ChatID, EventID: eventID, SubscribedAt: h.Clock.Now(), Active: true}
	if _, err := h.Subscriptions.Subscribe(ctx, sub); err != nil {
		return false, err
	}
	h.logAdminAction(ctx, settings.ChatID, &cb.From, "subscribe", event.Name)

	topic, err := h.Chats.EventTopic(ctx, settings.ChatID, eventID)
	if err != nil {
		return false, err
	}
	if topic == nil {
		topic = settings.DefaultTopicID
	}
	if topic == nil && cb.Message != nil {
		topic = cb.Message.MessageThreadID
	}

	matches, err := h.Catalog.FindUnstartedMatches(ctx, eventID)
	if err != nil {
		return false, err
	}
	sent := 0
	for _, m := range matches {
		_, created, err := h.Predictions.Ensure(ctx, m, settings.ChatID, topic)
		if err != nil {
			loggerFrom(ctx, h.Log).Warn("poll creation failed")
			continue
		}
		if created {
			sent++
		}
	}

	text := h.Texts.Get("events.subscribed", settings.Locale, escapeHTML(event.Name))
	if sent > 0 {
		text += "\n" + h.Texts.Get("events.polls_created", settings.Locale, sent)
	} else {
		text += "\n" + h.Texts.Get("events.polls_later", settings.Locale)
	}
	// Adding tournaments comes in runs. "Add another" returns to a list
	// that already excludes what was just added, instead of leaving the
	// person to navigate back from the main menu for each one.
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("events.add_another", settings.Locale), "tour:add")},
		{button(h.Texts.Get("events.mine", settings.Locale), "tour:list")},
	}}
	return false, h.respond(ctx, target, text, &kb)
}

func currentSubscription(ctx context.Context, repo subscription.Repository, id common.ChatID, eventID common.EventID) (*subscription.EventSubscription, error) {
	subs, err := repo.Subscriptions(ctx, id)
	if err != nil {
		return nil, err
	}
	for _, sub := range subs {
		if sub.ChatID == id && sub.EventID == eventID {
			return &sub, nil
		}
	}
	return nil, nil
}

func (h *UpdateHandler) subscribedEvent(ctx context.Context, id common.ChatID, eventID common.EventID) (*competition.Event, error) {
	sub, err := currentSubscription(ctx, h.Subscriptions, id, eventID)
	if err != nil {
		return nil, err
	}
	if sub != nil {
		event, err := h.Catalog.FindEvent(ctx, eventID)
		if err != nil || event != nil {
			return event, err
		}
	}
	return nil, newValidationError("subscription unavailable")
}

// Only active managers with the required permission and an open DM can approve.
func (h *UpdateHandler) approvers(ctx context.Context, p chat.PendingApproval) (reachable, others []common.UserID, err error) {
	others, err = h.Authorization.OtherApprovers(ctx, p.ChatID, p.RequestedBy, p.Kind)
	if err != nil {
		return nil, nil, err
	}
	reachable, err = h.Chats.FilterDMReachable(ctx, others)
	return reachable, others, err
}

// Reopening a pending request must not extend its lifetime or notify people twice.
func (h *UpdateHandler) requestApproval(ctx context.Context, p chat.PendingApproval, name, requester string) (chat.PendingApproval, bool, error) {
	reachable, others, err := h.approvers(ctx, p)
	if err != nil {
		return p, false, err
	}
	err = h.withActiveGroup(ctx, p.ChatID, func(txCtx context.Context, current chat.Settings) error {
		p.CreatedAt = h.Clock.Now()
		open, err := h.PendingApprovals.OpenFor(txCtx, p)
		if err != nil {
			return err
		}
		if open != nil {
			currentTarget, err := approvalTargetCurrent(txCtx, h.Subscriptions, *open, current)
			if err != nil {
				return err
			}
			if currentTarget && (open.RequestedBy == p.RequestedBy || slices.Contains(others, open.RequestedBy)) {
				p = *open
				return nil
			}
			// A new subscription or a change of manager requires fresh consent.
			if _, err := h.PendingApprovals.Resolve(txCtx, open.ID, p.CreatedAt); err != nil {
				return err
			}
		}
		available, err := approvalTargetCurrent(txCtx, h.Subscriptions, p, current)
		if err != nil {
			return err
		}
		if !available {
			return newValidationError("approval target unavailable")
		}
		p.ID = common.NewRequestID()
		p.ExpiresAt = p.CreatedAt.Add(chat.PendingApprovalTTL)
		p.SelfConfirmable = len(reachable) == 0
		if err := h.PendingApprovals.Create(txCtx, p); err != nil {
			return err
		}
		return h.enqueueConfirmationRequests(txCtx, p.Kind, reachable, current, name, p.ID, requester)
	})
	return p, len(others) > 0, err
}

func (h *UpdateHandler) existingRequest(ctx context.Context, cb *CallbackQuery, locale common.LocaleCode) (bool, error) {
	return true, h.toast(ctx, cb.ID, h.Texts.Get("events.approval_exists", locale))
}

func (h *UpdateHandler) unsubscribe(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, idStr string) (bool, error) {
	actor := common.UserID{Value: cb.From.ID}
	id, err := uuid.Parse(idStr)
	if err != nil {
		return false, newValidationError("invalid event id")
	}
	eventID := common.EventID{Value: id}
	event, err := h.subscribedEvent(ctx, settings.ChatID, eventID)
	if err != nil {
		return false, err
	}
	name := event.Name

	pending, others, err := h.requestApproval(ctx, chat.PendingApproval{Kind: chat.ApprovalUnsubscribe, ChatID: settings.ChatID, EventID: &eventID, RequestedBy: actor}, name, cb.From.DisplayName())
	if err != nil {
		return false, err
	}
	if pending.RequestedBy != actor {
		return h.existingRequest(ctx, cb, settings.Locale)
	}
	token := pending.ID.String()
	var text string
	var kb InlineKeyboard
	if pending.SelfConfirmable {
		explanation := h.Texts.Get("events.unsubscribe_self", settings.Locale)
		if others {
			explanation = h.Texts.Get("events.unsubscribe_unreachable", settings.Locale)
		}
		text = h.Texts.Get("events.unsubscribe_request", settings.Locale, bold(escapeHTML(name)), explanation)
		kb = InlineKeyboard{InlineKeyboard: [][]InlineButton{
			{button(h.Texts.Get("events.unsubscribe_confirm", settings.Locale), "unsubok:"+token)},
			{button(h.Texts.Get("events.unsubscribe_withdraw", settings.Locale), "unsubreject:"+token)},
			{h.backButton(settings.Locale, "tour:list")},
		}}
	} else {
		text = h.Texts.Get("events.unsubscribe_pending", settings.Locale, bold(escapeHTML(name)))
		// Withdrawing is the requester's own reject: it resolves the request
		// so the buttons already sitting in other managers' DMs stop being
		// live decisions, instead of leaving them to expire in a day.
		kb = InlineKeyboard{InlineKeyboard: [][]InlineButton{
			{button(h.Texts.Get("events.unsubscribe_withdraw", settings.Locale), "unsubreject:"+token)},
			{h.backButton(settings.Locale, "tour:list")},
		}}
	}
	return false, h.respond(ctx, target, text, &kb)
}

// enqueueConfirmationRequests hands one confirmation request per manager to
// the outbox. Delivery (and the "this person turned out to be unreachable
// after all" bookkeeping) belongs to UnsubscribeConfirmationPublisher; all
// this does is record who should be asked, inside the caller's transaction.
func (h *UpdateHandler) enqueueConfirmationRequests(ctx context.Context, kind chat.ApprovalKind, recipients []common.UserID, settings chat.Settings, eventName string, requestID common.RequestID, requester string) error {
	if h.Outbox == nil && len(recipients) > 0 {
		return errors.New("approval delivery unavailable")
	}
	for _, userID := range recipients {
		payload, err := json.Marshal(common.UnsubscribeConfirmationNotification{
			UserID: userID.Value, RequestID: requestID.String(),
			ChatTitle: settings.Title, EventName: eventName, Kind: string(kind),
			Requester: requester, Locale: string(settings.Locale),
		})
		if err != nil {
			return err
		}
		if _, err := h.Outbox.Enqueue(ctx, "chat", settings.ChatID.String(), "telegram.unsubscribe-confirmation", string(payload)); err != nil {
			return err
		}
	}
	return nil
}

func (h *UpdateHandler) approvalExit(locale common.LocaleCode, kind chat.ApprovalKind) *InlineKeyboard {
	label, action := "events.mine", "tour:list"
	if kind == chat.ApprovalDisableGame {
		label, action = "settings.games", "cfg:games"
	}
	return &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(h.Texts.Get(label, locale), action)}}}
}

func (h *UpdateHandler) confirmUnsubscribe(ctx context.Context, cb *CallbackQuery, requestIDStr string) (bool, error) {
	actor := common.UserID{Value: cb.From.ID}
	pending, settings, err := h.pendingAction(ctx, cb, requestIDStr)
	if err != nil {
		return false, err
	}
	if pending == nil {
		return h.expiredApproval(ctx, cb)
	}
	if pending.SelfConfirmable && actor == pending.RequestedBy {
		reachable, _, err := h.approvers(ctx, *pending)
		if err != nil {
			return false, err
		}
		if len(reachable) > 0 {
			return true, h.toast(ctx, cb.ID, h.Texts.Get("events.approver_available", settings.Locale))
		}
	}
	if !pending.SelfConfirmable && actor == pending.RequestedBy {
		h.recordAdminAction("unsubscribe", "needs_second")
		return true, h.toast(ctx, cb.ID, h.Texts.Get("events.unsubscribe_need_second", settings.Locale))
	}
	settings, err = h.decideApproval(ctx, *pending, true)
	if err != nil {
		return false, err
	}
	if settings == nil {
		return h.expiredApproval(ctx, cb)
	}
	if cb.Message.Chat.Type == "private" {
		ctx = withCallbackScope(ctx, chatScope(pending.ChatID))
	}
	if pending.Kind == chat.ApprovalDisableGame {
		return h.gameDisabled(ctx, cb, *pending, *settings)
	}
	return h.unsubscribed(ctx, cb, *pending, *settings)
}

func (h *UpdateHandler) unsubscribed(ctx context.Context, cb *CallbackQuery, pending chat.PendingApproval, settings chat.Settings) (bool, error) {
	actor := common.UserID{Value: cb.From.ID}
	h.recordAdminAction("unsubscribe", "confirmed")
	name := h.eventNameOrID(ctx, *pending.EventID)
	h.logAdminAction(ctx, pending.ChatID, &cb.From, "unsubscribe", name)
	// One minimal group-side notice for the completed removal, and — when
	// someone other than the requester did the confirming — a heads-up back
	// to their own DM so their "waiting" screen doesn't just go stale.
	if err := h.sendText(ctx, pending.ChatID, h.Texts.Get("events.unsubscribed_announcement", settings.Locale, bold(escapeHTML(name))), settings.DefaultTopicID); err != nil {
		loggerFrom(ctx, h.Log).Warn("unsubscribe group announcement failed")
	}
	if actor != pending.RequestedBy {
		text := h.Texts.Get("events.unsubscribe_request_confirmed", settings.Locale, bold(escapeHTML(name)), escapeHTML(cb.From.DisplayName()))
		if err := h.sendText(ctx, common.ChatID{Value: pending.RequestedBy.Value}, text, nil); err != nil {
			loggerFrom(ctx, h.Log).Warn("unsubscribe requester notice failed")
		}
	}
	if err := h.toast(ctx, cb.ID, "✅ "+h.Texts.Get("events.unsubscribe", settings.Locale)); err != nil {
		return false, err
	}
	target := editTargetFromCallback(cb, common.ChatID{Value: cb.Message.Chat.ID})
	if err := h.respond(ctx, target, h.Texts.Get("events.unsubscribe_confirmed_by_you", settings.Locale, bold(escapeHTML(name))), h.approvalExit(settings.Locale, pending.Kind)); err != nil {
		return true, err
	}
	return true, nil
}

// rejectionWording answers what a rejected request is called, what it was
// about, and which screen text fits — every guarded action shares one
// rejection path, and "the removal of ⟨nothing⟩ was rejected" is what a
// game request would otherwise read as. An empty screen key means the
// default (unsubscribe) wording stands.
func (h *UpdateHandler) rejectionWording(ctx context.Context, pending chat.PendingApproval,
	settings chat.Settings, withdrawn bool) (metric, name, screenKey string) {
	if pending.Kind == chat.ApprovalDisableGame {
		name = h.Texts.Get(gameLabelKey(competition.GameCode(pending.Subject)), settings.Locale)
		screenKey = "games.disable_rejected_by_you"
		if withdrawn {
			screenKey = "games.disable_withdrawn_by_you"
		}
		return "disable_game", name, screenKey
	}
	if pending.EventID != nil {
		name = h.eventNameOrID(ctx, *pending.EventID)
	}
	return "unsubscribe", name, ""
}

// notifyRequesterRejected tells whoever asked that somebody else said no —
// their screen is otherwise left waiting on an answer that already came.
func (h *UpdateHandler) notifyRequesterRejected(ctx context.Context, pending chat.PendingApproval,
	settings chat.Settings, name, rejectedBy string) {
	key := "events.unsubscribe_request_rejected"
	if pending.Kind == chat.ApprovalDisableGame {
		key = "games.disable_request_rejected"
	}
	text := h.Texts.Get(key, settings.Locale, bold(escapeHTML(name)), escapeHTML(rejectedBy))
	if err := h.sendText(ctx, common.ChatID{Value: pending.RequestedBy.Value}, text, nil); err != nil {
		loggerFrom(ctx, h.Log).Warn("approval requester notice failed")
	}
}

func (h *UpdateHandler) rejectUnsubscribe(ctx context.Context, cb *CallbackQuery, requestIDStr string) (bool, error) {
	actor := common.UserID{Value: cb.From.ID}
	pending, _, err := h.pendingAction(ctx, cb, requestIDStr)
	if err != nil {
		return false, err
	}
	if pending == nil {
		return h.expiredApproval(ctx, cb)
	}
	settings, err := h.decideApproval(ctx, *pending, false)
	if err != nil {
		return false, err
	}
	if settings == nil {
		return h.expiredApproval(ctx, cb)
	}
	if cb.Message.Chat.Type == "private" {
		ctx = withCallbackScope(ctx, chatScope(pending.ChatID))
	}
	// The requester resolving their own request is a withdrawal, not a
	// rejection: same effect on the record, different thing to say about it.
	withdrawn := actor == pending.RequestedBy
	action, toastKey, screenKey := "rejected", "events.unsubscribe_rejected_toast", "events.unsubscribe_rejected_by_you"
	if withdrawn {
		action, toastKey, screenKey = "withdrawn", "events.unsubscribe_withdrawn_toast", "events.unsubscribe_withdrawn_by_you"
	}
	metric, name, kindScreenKey := h.rejectionWording(ctx, *pending, *settings, withdrawn)
	if kindScreenKey != "" {
		screenKey = kindScreenKey
	}
	h.recordAdminAction(metric, action)
	if !withdrawn {
		h.notifyRequesterRejected(ctx, *pending, *settings, name, cb.From.DisplayName())
	} else if !pending.SelfConfirmable {
		h.notifyWithdrawn(ctx, pending, settings, name)
	}

	if err := h.toast(ctx, cb.ID, "🚫 "+h.Texts.Get(toastKey, settings.Locale)); err != nil {
		return false, err
	}
	target := editTargetFromCallback(cb, common.ChatID{Value: cb.Message.Chat.ID})
	if err := h.respond(ctx, target, h.Texts.Get(screenKey, settings.Locale, bold(escapeHTML(name))), h.approvalExit(settings.Locale, pending.Kind)); err != nil {
		return true, err
	}
	return true, nil
}

// notifyWithdrawn tells the managers who were asked to decide that there is
// no longer anything to decide, so the confirm/reject buttons sitting in
// their DMs stop reading as live. Best effort throughout: the request is
// already resolved, and a manager who misses this notice only ever sees the
// "expired" toast if they tap anyway.
func (h *UpdateHandler) notifyWithdrawn(ctx context.Context, pending *chat.PendingApproval, settings *chat.Settings, eventName string) {
	reachable, _, err := h.approvers(ctx, *pending)
	if err != nil {
		loggerFrom(ctx, h.Log).Warn("withdrawal notice recipients failed")
		return
	}
	key := "events.unsubscribe_request_withdrawn"
	if pending.Kind == chat.ApprovalDisableGame {
		key = "games.disable_withdrawal"
	}
	text := h.Texts.Get(key, settings.Locale, bold(escapeHTML(eventName)), escapeHTML(settings.Title))
	for _, userID := range reachable {
		if err := h.sendText(ctx, common.ChatID(userID), text, nil); err != nil {
			loggerFrom(ctx, h.Log).Warn("withdrawal notice failed")
		}
	}
}

func (h *UpdateHandler) eventNameOrID(ctx context.Context, eventID common.EventID) string {
	event, err := h.Catalog.FindEvent(ctx, eventID)
	if err != nil || event == nil {
		return eventID.Value.String()
	}
	return event.Name
}

func (h *UpdateHandler) setEventTopic(ctx context.Context, cb *CallbackQuery, settings chat.Settings, idStr string) (bool, error) {
	id, err := uuid.Parse(idStr)
	if err != nil {
		return false, newValidationError("invalid event id")
	}
	if p := surfaceFrom(ctx); p != nil && p.menu != nil {
		raw, err := json.Marshal(map[string]any{"text": h.Texts.Get("settings.topic_prompt", settings.Locale), "topic_binding": true, "topic_event_id": idStr, "chat_context": settings.ChatID.Value})
		p.menu.Messages = append(p.menu.Messages, raw)
		return false, err
	}
	if cb.Message == nil || cb.Message.MessageThreadID == nil {
		return false, newValidationError("use inside a topic")
	}
	if *cb.Message.MessageThreadID <= 0 || cb.Message.Chat.ID != settings.ChatID.Value {
		return false, chat.ErrAccessDenied
	}
	if _, err := h.changeEventTopic(ctx, settings.ChatID, common.EventID{Value: id}, *cb.Message.MessageThreadID, &cb.From); err != nil {
		return false, err
	}
	return true, h.toast(ctx, cb.ID, "✅ "+h.Texts.Get("events.topic", settings.Locale))
}
