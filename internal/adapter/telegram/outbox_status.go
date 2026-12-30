package telegram

import (
	"context"
	"strings"

	"cybersport-predictor/internal/platform/common"
)

// The undelivered-messages panel: what the transactional outbox gave up on,
// and the one button that puts it back in the queue.
//
// A message that exhausts its retries stops being selected for delivery and
// is never mentioned again — the chat that should have received a poll, a
// recap or a moderator invitation never does. This screen is the
// only place that state is visible to a human, and replaying is a
// deliberate act rather than something the dispatcher does on its own: the
// usual cause is a failure that has to be fixed first (a chat the bot was
// removed from, a topic that no longer exists), and an automatic retry
// loop would just burn the budget again.

func (h *UpdateHandler) outboxStatusView(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	back := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, "ops:home")}}}
	if !h.isRootTeamMatchOperator(userID) {
		common.DenyNavigation(ctx)
		return h.respond(ctx, target, h.Texts.Get("error.forbidden", locale), back)
	}
	if h.DeadLetters == nil {
		return h.respond(ctx, target, h.Texts.Get("outbox.unavailable", locale), back)
	}
	groups, err := h.DeadLetters.DeadLetters(ctx)
	if err != nil {
		return err
	}
	if len(groups) == 0 {
		return h.respond(ctx, target, bold(h.Texts.Get("outbox.title", locale))+"\n\n"+
			h.Texts.Get("outbox.empty", locale), back)
	}

	total, uncertain := 0, 0
	lines := make([]string, 0, len(groups))
	for _, g := range groups {
		total += g.Count
		uncertain += g.Unconfirmed
		line := "• " + code(escapeHTML(g.EventType)) + " — " + bold(itoa(g.Count))
		if g.LastError != "" {
			line += "\n  " + italic(escapeHTML(common.FailureCategory(g.LastError)))
		}
		lines = append(lines, line)
	}
	if uncertain > 0 {
		lines = append(lines, "", h.Texts.Get("outbox.survey_review", locale, uncertain))
	}
	text := bold(h.Texts.Get("outbox.title", locale)) + "\n\n" +
		h.Texts.Get("outbox.summary", locale, total) + "\n\n" + strings.Join(lines, "\n")
	if uncertain == total {
		return h.respond(ctx, target, text, back)
	}
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("outbox.replay", locale), "ops:outbox:confirm")},
		{h.backButton(locale, "ops:home")},
	}}
	return h.respond(ctx, target, text, kb)
}

func (h *UpdateHandler) confirmOutboxReplay(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	if !h.isRootTeamMatchOperator(userID) {
		return h.refuse(ctx, target, locale, "ops:home")
	}
	if h.DeadLetters == nil {
		return h.outboxStatusView(ctx, target, userID, locale)
	}
	count, revision, err := h.DeadLetters.ReplayPreview(ctx)
	if err != nil {
		return err
	}
	if count == 0 {
		return h.outboxStatusView(ctx, target, userID, locale)
	}
	replay := button(h.Texts.Get("outbox.replay", locale), "ops:retry:"+revision)
	replay.Style = "danger"
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{replay},
		{h.backButton(locale, "ops:outbox")},
	}}
	return h.respond(ctx, target, h.Texts.Get("outbox.confirm", locale, count), kb)
}

func (h *UpdateHandler) replayDeadLetters(ctx context.Context, cb *CallbackQuery, target replyTarget, userID common.UserID, locale common.LocaleCode, revision string) error {
	if !h.isRootTeamMatchOperator(userID) {
		return h.refuse(ctx, target, locale, "ops:home")
	}
	if h.DeadLetters == nil {
		back := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, "ops:home")}}}
		return h.respond(ctx, target, h.Texts.Get("outbox.unavailable", locale), back)
	}
	released, err := h.DeadLetters.ReplayReviewed(ctx, revision)
	if err != nil {
		return err
	}
	notice := h.Texts.Get("outbox.changed", locale)
	if released > 0 {
		notice = "✅ " + h.Texts.Get("outbox.replayed", locale, released)
	}
	if err := h.toast(ctx, cb.ID, notice); err != nil {
		return err
	}
	return h.outboxStatusView(ctx, target, userID, locale)
}

// itoa keeps this file's one number-to-text conversion local, matching the
// rest of the package's habit of not reaching for strconv in view code.
func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var digits []byte
	for n > 0 {
		digits = append([]byte{byte('0' + n%10)}, digits...)
		n /= 10
	}
	return string(digits)
}
