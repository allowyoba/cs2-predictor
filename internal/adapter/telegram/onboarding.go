package telegram

import (
	"context"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

// First run.
//
// A bot added to a group used to say nothing at all: the chat row was
// created by whoever typed first, and until somebody went looking through
// the settings for the games list, nothing ever happened. That is a
// product that looks broken for as long as nobody guesses.
//
// So the bot greets the room the moment it is added, says in one line what
// it is for, and offers the single step that unblocks everything else.
// Each step announces the next one when it completes — see
// setGameEnabled — and none of them is repeated once it is done.

// welcomeNewChat creates the chat's row and posts the first step. Called
// when the bot's own membership turns into "present" and the chat has no
// row yet, which is exactly once per group in practice.
func (h *UpdateHandler) welcomeNewChat(ctx context.Context, update *ChatMemberUpdated) error {
	chatID := common.ChatID{Value: update.Chat.ID}
	title := "Telegram chat"
	if update.Chat.Title != nil {
		title = *update.Chat.Title
	}
	settings := chat.Settings{
		ChatID: chatID, Title: title, Locale: common.LocaleRU,
		Timezone: chat.DefaultTimezone, Active: false,
	}
	saved, err := chat.ChangeSettings(ctx, h.Chats, settings, func(next *chat.Settings) bool {
		next.Active = true
		return true
	})
	if err != nil {
		return err
	}
	return h.sendOnboardingStep(ctx, saved, "onboarding.welcome", "games_", "settings.games")
}

func (h *UpdateHandler) sendOnboardingStep(ctx context.Context, s chat.Settings, textKey, prefix, buttonKey string) error {
	text := h.Texts.Get(textKey, s.Locale)
	var kb *InlineKeyboard
	if link, ok := h.groupStartLink(s.ChatID, prefix); ok {
		rows := [][]InlineButton{{urlButton(h.Texts.Get(buttonKey, s.Locale)+" ↗", link)}}
		if prefix == "games_" {
			setup, _ := h.groupStartLink(s.ChatID, "setup_")
			rows = append(rows, []InlineButton{urlButton(h.Texts.Get("setup.title", s.Locale)+" ↗", setup)})
		}
		guide, _ := h.groupStartLink(s.ChatID, "guide_")
		rows = append(rows, []InlineButton{urlButton(h.Texts.Get("menu.help", s.Locale)+" ↗", guide)})
		kb = &InlineKeyboard{InlineKeyboard: rows}
	} else {
		text += "\n\n" + h.Texts.Get("onboarding.private", s.Locale)
	}
	if err := h.respond(ctx, sendTarget(s.ChatID, s.DefaultTopicID), text, kb); err != nil {
		loggerFrom(ctx, h.Log).Warn("onboarding message failed", "step", textKey)
	}
	return nil
}

func (h *UpdateHandler) openGroupStep(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, id common.ChatID, step string) error {
	ctx = h.Authorization.WithMenuMembership(ctx, user)
	s, err := h.readableGroup(ctx, id, user)
	if err != nil {
		return err
	}
	if s == nil {
		return h.unavailableGroup(ctx, target, locale)
	}
	ctx = withCallbackScope(ctx, chatScope(id))
	if step == "guide" {
		return h.helpView(ctx, target, locale, "g:home", false)
	}
	switch step {
	case "games":
		err = h.requirePermission(ctx, id, user, chat.PermissionManageGroupSettings)
	case "events":
		err = h.requirePermission(ctx, id, user, chat.PermissionManageEvents)
	case "setup":
		err = h.requireTelegramAdmin(ctx, id, user)
	default:
		return chat.ErrAccessDenied
	}
	if chat.IsAccessDenied(err) {
		return h.personalMenuNotice(ctx, target, locale, h.Texts.Get("dm.admin_denied", locale))
	}
	if err != nil {
		return err
	}
	switch step {
	case "games":
		return h.gamesView(ctx, target, *s)
	case "events":
		return h.eventAddMenu(ctx, target, *s)
	default:
		return h.pickSetup(ctx, target, *s, 0, 0)
	}
}

// onboardingNeedsTournament reports whether this chat has just finished
// picking its first game and has nothing to follow yet — the moment to
// point at the tournament list rather than leave the room waiting for
// polls that can't come.
func (h *UpdateHandler) onboardingNeedsTournament(ctx context.Context, settings chat.Settings) bool {
	if len(settings.EnabledGames) != 1 {
		return false
	}
	subs, err := h.Subscriptions.Subscriptions(ctx, settings.ChatID)
	if err != nil {
		loggerFrom(ctx, h.Log).Warn("onboarding subscription lookup failed")
		return false
	}
	return len(subs) == 0
}
