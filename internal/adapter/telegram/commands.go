package telegram

import (
	"context"
	"strings"
	"unicode"

	"cybersport-predictor/internal/platform/common"
)

// Telegram may include the bot name in a command selected from the menu.
func (h *UpdateHandler) addressedText(raw string) (string, bool) {
	text := strings.TrimSpace(raw)
	if !strings.HasPrefix(text, "/") {
		return text, true
	}
	pos := strings.IndexFunc(text, unicode.IsSpace)
	if pos < 0 {
		pos = len(text)
	}
	command, bot, explicit := strings.Cut(text[:pos], "@")
	if explicit && (bot == "" || !strings.EqualFold(bot, h.BotUsername)) {
		return "", false
	}
	if pos == len(text) {
		return command, true
	}
	return command + " " + strings.TrimSpace(text[pos:]), true
}

// groupCommands/privateCommands are the "/" command hints Telegram shows
// while typing — see RegisterCommands. Kept as plain functions of locale
// rather than i18n bundle keys: Telegram's command list has its own
// constraints (plain text, ≤256 chars per description, no HTML) distinct
// from the chat message bundles, and changing one must never accidentally
// change the other.
func groupCommands(locale common.LocaleCode) []BotCommand {
	if locale == common.LocaleEN {
		return []BotCommand{
			{IsEphemeral: true, Command: "menu", Description: "Open the bot menu"},
			{Command: "stats", Description: "This group's leaderboard"},
			{IsEphemeral: true, Command: "help", Description: "Help and command reference"},
		}
	}
	return []BotCommand{
		{IsEphemeral: true, Command: "menu", Description: "Открыть меню бота"},
		{Command: "stats", Description: "Таблица лидеров этой группы"},
		{IsEphemeral: true, Command: "help", Description: "Справка по возможностям и командам"},
	}
}

func groupAdminCommands(locale common.LocaleCode) []BotCommand {
	if locale == common.LocaleEN {
		return []BotCommand{
			{IsEphemeral: true, Command: "menu", Description: "Open the bot menu"},
			{Command: "stats", Description: "This group's leaderboard"},
			{Command: "schedule", Description: "Show a shared list of open polls in this topic. Stop with /schedule off"},
			{Command: "survey_result", Description: "Recover results by replying to a closed settings poll"},
			{Command: "topic", Description: "Bind this forum topic to predictions"},
			{Command: "moderator", Description: "Appoint/remove a moderator (reply to them)"},
			{IsEphemeral: true, Command: "help", Description: "Command reference"},
		}
	}
	return []BotCommand{
		{IsEphemeral: true, Command: "menu", Description: "Открыть меню бота"},
		{Command: "stats", Description: "Таблица лидеров этой группы"},
		{Command: "schedule", Description: "Обновляемый список опросов в этой теме. Остановить — /schedule off"},
		{Command: "survey_result", Description: "Восстановить итоги ответом на закрытый опрос о настройках"},
		{Command: "topic", Description: "Привязать эту тему форума к прогнозам"},
		{Command: "moderator", Description: "Назначить/снять модератора (ответом на сообщение)"},
		{IsEphemeral: true, Command: "help", Description: "Справка по командам"},
	}
}

func privateCommands(locale common.LocaleCode) []BotCommand {
	if locale == common.LocaleEN {
		return []BotCommand{
			{Command: "menu", Description: "Open the main menu"},
			{Command: "today", Description: "Matches, your predictions and points today"},
			{Command: "stats", Description: "Results by period and chat"},
			{Command: "bets", Description: "Prediction history"},
			{Command: "teams", Description: "My teams and reminders"},
			{Command: "duels", Description: "Challenge a group member or review your duels"},
			{Command: "league", Description: "This month’s league, divisions and archive"},
			{Command: "weekly", Description: "Weekly challenges and badges"},
			{Command: "records", Description: "Personal records and a card to share"},
			{Command: "settings", Description: "Personal settings and notifications"},
			{Command: "help", Description: "How to play and earn points"},
			{Command: "idea", Description: "Suggest an improvement"},
			{Command: "paysupport", Description: "Payment and refund support"},
			{Command: "start", Description: "Return home"},
		}
	}
	return []BotCommand{
		{Command: "menu", Description: "Открыть главное меню"},
		{Command: "today", Description: "Матчи, мои прогнозы и очки за день"},
		{Command: "stats", Description: "Итоги по периодам и чатам"},
		{Command: "bets", Description: "История прогнозов"},
		{Command: "teams", Description: "Мои команды и напоминания"},
		{Command: "duels", Description: "Вызвать на дуэль или посмотреть свои поединки"},
		{Command: "league", Description: "Лига месяца, уровни и архив"},
		{Command: "weekly", Description: "Задания недели и значки"},
		{Command: "records", Description: "Личные рекорды и карточка для пересылки"},
		{Command: "settings", Description: "Личные настройки и уведомления"},
		{Command: "help", Description: "Как играть и получать очки"},
		{Command: "idea", Description: "Предложить улучшение"},
		{Command: "paysupport", Description: "Помощь с оплатой и возвратами"},
		{Command: "start", Description: "Вернуться на главный экран"},
	}
}

// RegisterCommands pushes the "/" command hints to Telegram for both chat
// kinds (group/private) and both client languages this bot understands.
// The empty language_code call is the fallback Telegram shows to a client
// in any language with no explicit entry — set to Russian, this project's
// primary locale (see README) — and is deliberately overwritten by neither
// a group's nor a user's own in-bot locale choice: Telegram only lets this
// vary by the *client's* language, which the bot doesn't control.
//
// Best-effort by design: called once at startup, a failure here means
// people briefly miss the autocomplete hints, not that the bot can't serve
// requests — callers should log a failure rather than treat it as fatal.
func RegisterCommands(ctx context.Context, client *Client) error {
	scopes := []struct {
		scope    botCommandScope
		commands func(common.LocaleCode) []BotCommand
	}{
		{scopeAllGroupChats, groupCommands},
		{scopeAllChatAdministrators, groupAdminCommands},
		{scopeAllPrivateChats, privateCommands},
	}
	languages := []struct {
		code   string
		locale common.LocaleCode
	}{
		{"", common.LocaleRU},
		{"ru", common.LocaleRU},
		{"en", common.LocaleEN},
	}
	for _, lang := range languages {
		if _, err := client.Call(ctx, "deleteMyCommands", map[string]any{
			"scope": botCommandScope{Type: "default"}, "language_code": lang.code,
		}); err != nil {
			return err
		}
	}
	for _, s := range scopes {
		for _, lang := range languages {
			if err := client.SetMyCommands(ctx, s.commands(lang.locale), s.scope, lang.code); err != nil {
				return err
			}
		}
	}
	return nil
}
