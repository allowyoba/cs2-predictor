package telegram

import (
	"context"

	"cs2predictor/internal/platform/common"
)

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
			{Command: "start", Description: "Open the home screen"},
			{Command: "menu", Description: "Open the home screen"},
			{Command: "teams", Description: "Favorite teams, group rank and reminder filters"},
			{Command: "league", Description: "This month’s league, divisions and archive"},
			{Command: "weekly", Description: "Weekly challenges and badges"},
			{Command: "records", Description: "Personal records and a card to share"},
			{Command: "duels", Description: "Challenge a group member or review your duels"},
			{Command: "today", Description: "Your open polls, results and rank today"},
			{Command: "stats", Description: "Your results by period"},
			{Command: "bets", Description: "Your predictions and results"},
			{Command: "settings", Description: "Your preferences and notifications"},
			{Command: "idea", Description: "Send feedback"},
			{Command: "paysupport", Description: "Payment and refund support"},
			{Command: "help", Description: "Help and command reference"},
		}
	}
	return []BotCommand{
		{Command: "start", Description: "Открыть главный экран"},
		{Command: "menu", Description: "Открыть главный экран"},
		{Command: "teams", Description: "Избранные команды, рейтинг и напоминания"},
		{Command: "league", Description: "Лига месяца, уровни и архив"},
		{Command: "weekly", Description: "Задания недели и значки"},
		{Command: "records", Description: "Личные рекорды и карточка для пересылки"},
		{Command: "duels", Description: "Вызвать на дуэль или посмотреть свои поединки"},
		{Command: "today", Description: "Открытые опросы, итоги дня и место в группе"},
		{Command: "stats", Description: "Ваши результаты по периодам"},
		{Command: "bets", Description: "Ваши прогнозы и результаты"},
		{Command: "settings", Description: "Личные настройки и уведомления"},
		{Command: "idea", Description: "Отправить предложение"},
		{Command: "paysupport", Description: "Помощь с оплатой и возвратами"},
		{Command: "help", Description: "Справка по возможностям и командам"},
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
