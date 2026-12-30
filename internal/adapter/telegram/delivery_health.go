package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

func (h *UpdateHandler) deliveryView(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode) error {
	if target.chatID.Value != user.Value || !h.isRootTeamMatchOperator(user) {
		return chat.ErrAccessDenied
	}
	keys := &InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(h.Texts.Get("delivery.issues", locale), "ops:delivery:list")},
		{button(h.Texts.Get("host.refresh", locale), "ops:delivery")},
		{h.backButton(locale, "ops:home")},
	}}
	if h.DeliveryHealth != nil {
		if sample, ok := h.DeliveryHealth.DeliveryHealth(); ok && h.Clock.Now().Sub(sample.At) <= 3*time.Minute {
			return h.respond(ctx, target, h.deliveryText(sample, locale), keys)
		}
	}
	return h.respond(ctx, target, h.Texts.Get("delivery.wait", locale), keys)
}

func (h *UpdateHandler) deliveryText(s common.DeliveryHealth, locale common.LocaleCode) string {
	fraction := "—"
	if s.Published > 0 {
		fraction = fmt.Sprintf("%.2f%%", 100*float64(s.Published-s.Late)/float64(s.Published))
		if locale.Language() == "ru" {
			fraction = strings.ReplaceAll(fraction, ".", ",")
		}
	}
	latency := func(seconds float64, n int) string {
		if n == 0 {
			return "—"
		}
		return h.Texts.Get("delivery.percentile", locale, fmt.Sprintf("%.0f", seconds), n)
	}
	return strings.Join([]string{
		bold(h.Texts.Get("delivery.title", locale)) + " · " + s.At.UTC().Format("02.01 15:04 UTC"), "",
		bold(h.Texts.Get("delivery.day", locale)),
		h.Texts.Get("delivery.published", locale, s.Published-s.Late, s.Published, fraction),
		h.Texts.Get("delivery.detection", locale, latency(s.DetectionP95, s.DetectionSamples)),
		h.Texts.Get("delivery.receipt", locale, latency(s.DeliveryP95, s.DeliverySamples)), "",
		bold(h.Texts.Get("delivery.now", locale)),
		h.Texts.Get("delivery.missing", locale, s.Missing, s.Overdue),
		h.Texts.Get("delivery.settlement", locale, s.Pending, int(s.OldestSeconds), s.Lost),
		h.Texts.Get("delivery.queue", locale, s.Ready, s.Held, s.Deferred, s.Retry),
		h.Texts.Get("delivery.confirmed", locale, s.Confirmed), "",
		h.Texts.Get("delivery.integrity", locale, s.Votes, s.MissingVotes, s.MismatchedVotes, s.AwardErrors, s.StuckVotes), "",
		bold(h.Texts.Get("delivery.manual", locale)),
		h.Texts.Get("delivery.review_counts", locale, s.Review, s.Archived, s.Uncertain),
	}, "\n")
}

type deliveryIssueReader interface {
	DeliveryIssues(context.Context, common.ChatID, int, int) ([]common.DeliveryIssue, error)
}

const deliveryIssuePage = 6

func deliveryPage(argument, stamp string) (int, bool) {
	if argument == "list" {
		return 0, true
	}
	group, part, ok := strings.Cut(argument, ":")
	page, err := strconv.ParseUint(part, 10, 16)
	return int(page), ok && group == stamp && err == nil
}

func (h *UpdateHandler) deliveryIssues(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, argument string) error {
	if target.chatID.Value != user.Value || !h.isRootTeamMatchOperator(user) || h.Authorization == nil {
		return chat.ErrAccessDenied
	}
	settings, managed, err := h.currentManagedChat(ctx, user)
	if err != nil {
		return err
	}
	reader, ok := h.DeadLetters.(deliveryIssueReader)
	if !managed || !ok {
		return h.respond(ctx, target, h.Texts.Get("delivery.choose", locale), &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, "ops:delivery")}}})
	}
	if scoped := callbackScopeFrom(ctx).chatID; scoped != nil && *scoped != settings.ChatID {
		return chat.ErrAccessDenied
	}
	stamp := strconv.FormatInt(settings.ChatID.Value, 36)
	page, valid := deliveryPage(argument, stamp)
	if !valid {
		return chat.ErrAccessDenied
	}
	issues, err := reader.DeliveryIssues(ctx, settings.ChatID, page*deliveryIssuePage, deliveryIssuePage+1)
	if err != nil {
		return err
	}
	return h.showDeliveryIssues(ctx, target, locale, settings, issues, page, stamp)
}

func (h *UpdateHandler) showDeliveryIssues(ctx context.Context, target replyTarget, locale common.LocaleCode, settings chat.Settings, issues []common.DeliveryIssue, page int, stamp string) error {
	lines := []string{bold(h.Texts.Get("delivery.manual", locale)) + " · " + escapeHTML(truncate(settings.Title, 80)), h.Texts.Get("delivery.read_only", locale)}
	var rows [][]InlineButton
	if len(issues) == 0 {
		lines = append(lines, "", h.Texts.Get("delivery.empty", locale))
	}
	for i, item := range issues[:min(len(issues), deliveryIssuePage)] {
		names := truncate(item.First, 28) + " — " + truncate(item.Second, 28)
		n := strconv.Itoa(i + 1)
		lines = append(lines, "", n+". "+bold(escapeHTML(names)), item.At.UTC().Format("02.01.06 15:04 UTC")+" · "+h.deliveryIssueReason(item.Reason, locale))
		if item.Link != "" {
			rows = append(rows, []InlineButton{urlButton(n+". "+names, item.Link)})
		}
	}
	var nav []InlineButton
	route := "ops:delivery:" + stamp + ":"
	if page > 0 {
		nav = append(nav, button("‹ "+strconv.Itoa(page), route+strconv.Itoa(page-1)))
	}
	if len(issues) > deliveryIssuePage {
		nav = append(nav, button(strconv.Itoa(page+2)+" ›", route+strconv.Itoa(page+1)))
	}
	if len(nav) > 0 {
		rows = append(rows, nav)
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "ops:delivery")})
	return h.respond(ctx, target, strings.Join(lines, "\n"), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) deliveryIssueReason(reason string, locale common.LocaleCode) string {
	switch reason {
	case "uncertain":
		return h.Texts.Get("delivery.uncertain", locale)
	case "archive":
		return h.Texts.Get("delivery.archive", locale)
	default:
		return h.Texts.Get("delivery.review", locale)
	}
}
