package telegram

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/domain/subscription"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
	"cs2predictor/internal/platform/widget"
)

// The tournament screens: the main menu, browsing the catalog, what this
// chat is subscribed to, and what is coming up.

// --- menu renderers ---
//
// Every renderer below takes a replyTarget rather than inferring where to
// reply from settings: a /command has nothing on screen yet (sendTarget),
// while a button tap edits the message that carried it in place
// (editTargetFromCallback) — see routeCallback's doc comment for why only
// some screens work this way.

// Shared group keyboards have no single viewer. Private panels can omit unavailable actions.
type panelControls struct {
	admin    bool
	events   bool
	matches  bool
	settings bool
	stats    bool
}

func (h *UpdateHandler) visibleControls(ctx context.Context, target replyTarget, id common.ChatID) (panelControls, error) {
	if target.chatID.Value <= 0 || id.Value >= 0 {
		return panelControls{admin: true, events: true, matches: true, settings: true, stats: true}, nil
	}
	grants, admin, err := h.Authorization.MenuPermissions(ctx, id, common.UserID(target.chatID))
	if err != nil {
		return panelControls{}, err
	}
	return panelControls{admin: admin, events: chat.HasPermission(grants, chat.PermissionManageEvents),
		matches: chat.HasPermission(grants, chat.PermissionManageMatches), settings: chat.HasPermission(grants, chat.PermissionManageGroupSettings),
		stats: chat.HasPermission(grants, chat.PermissionViewStats)}, nil
}

func (h *UpdateHandler) groupNavigation(locale common.LocaleCode) []InlineButton {
	return []InlineButton{button(h.Texts.Get("menu.upcoming", locale), "menu:upcoming"), button(h.Texts.Get("menu.stats", locale), "menu:stats")}
}

func (h *UpdateHandler) menu(ctx context.Context, target replyTarget, settings chat.Settings, dmContext bool) error {
	locale := settings.Locale
	var rows [][]InlineButton
	controls, err := h.visibleControls(ctx, target, settings.ChatID)
	if err != nil {
		return err
	}
	switch {
	case dmContext:
		rows = [][]InlineButton{
			h.groupNavigation(locale),
			{button(h.Texts.Get("menu.events", locale), "menu:events")},
		}
		if controls.matches {
			rows = append(rows, []InlineButton{button(h.Texts.Get("targets.menu_entry", locale), "menu:targets")})
		}
		rows = append(rows,
			[]InlineButton{button(h.Texts.Get("menu.settings", locale), "menu:settings")},
			[]InlineButton{button(h.Texts.Get("menu.help", locale), "menu:help")},
			[]InlineButton{h.backButton(locale, "hub:admin:groups")})
	default:
		rows = [][]InlineButton{
			h.groupNavigation(locale),
			{button(h.Texts.Get("menu.rules", locale), "menu:rules"), button(h.Texts.Get("menu.help", locale), "menu:help")},
		}
		if links := h.privateGroupLinks(settings); len(links) > 0 {
			rows = append(rows, links)
		} else {
			// BotUsername hasn't been resolved (shouldn't happen outside
			// tests/a getMe outage) — fall back to the direct in-group
			// entry points rather than hide admin actions entirely.
			rows = append(rows, []InlineButton{button(h.Texts.Get("menu.events", locale), "menu:events"), button(h.Texts.Get("menu.settings", locale), "menu:settings")}, []InlineButton{button(h.Texts.Get("targets.menu_entry", locale), "menu:targets")})
		}
	}
	text := h.Texts.Get("menu.title", locale)
	if !dmContext && h.BotUsername != "" {
		text += "\n" + h.Texts.Get("menu.private_hint", locale)
	}
	if dmContext {
		text = "🎮 " + bold(escapeHTML(settings.Title)) + "\n" + h.Texts.Get("menu.manage_context", locale)
	}
	// A chat that has picked no game gets nothing at all — no tournaments
	// to find, no polls, no leaderboard — and nothing on this screen would
	// otherwise say why. The one step that unblocks everything else goes
	// first, and only until it is done.
	if len(settings.EnabledGames) == 0 {
		text += "\n\n" + h.Texts.Get("menu.setup_games", locale)
		if dmContext && controls.settings {
			rows = append([][]InlineButton{{button(h.Texts.Get("settings.games", locale), "settings:games")}}, rows...)
		}
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) readOnlyGroupMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	rows := [][]InlineButton{
		h.groupNavigation(settings.Locale),
		{button(h.Texts.Get("menu.help", settings.Locale), "menu:help")},
		{h.backButton(settings.Locale, "pstats:menu")},
	}
	text := "🎮 " + bold(escapeHTML(settings.Title)) + "\n" + h.Texts.Get("menu.view_context", settings.Locale)
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

// emptySubscriptionsText explains why a chat is seeing nothing, in terms of
// the thing it can change: a chat with no games enabled isn't
// "out of tournaments", it hasn't chosen a game yet, and no amount of
// searching will help until it does.
func (h *UpdateHandler) emptySubscriptionsText(settings chat.Settings, dmContext bool) string {
	if len(settings.EnabledGames) == 0 {
		if dmContext {
			return h.Texts.Get("events.empty_no_games", settings.Locale)
		}
		return h.Texts.Get("events.empty_no_games_group", settings.Locale)
	}
	if dmContext {
		return h.Texts.Get("events.empty", settings.Locale)
	}
	return h.Texts.Get("events.empty_group", settings.Locale)
}

func (h *UpdateHandler) eventMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	controls, err := h.visibleControls(ctx, target, settings.ChatID)
	if err != nil {
		return err
	}
	actions := []InlineButton{button(h.Texts.Get("events.mine", settings.Locale), "events:mine")}
	if controls.events {
		actions = append([]InlineButton{button(h.Texts.Get("events.add", settings.Locale), "events:add")}, actions...)
	}
	rows := [][]InlineButton{actions, {h.backButton(settings.Locale, "menu:main")}}
	return h.respond(ctx, target, managedScreenContext(target, settings, bold(escapeHTML(h.Texts.Get("menu.events", settings.Locale)))), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) eventAddMenu(ctx context.Context, target replyTarget, settings chat.Settings) error {
	if len(settings.EnabledGames) == 1 {
		return h.eventAddGameMenu(ctx, target, settings, settings.EnabledGames[0])
	}
	return h.eventGameMenu(ctx, target, settings, "events:add")
}
func (h *UpdateHandler) eventGameMenu(ctx context.Context, target replyTarget, settings chat.Settings, action string) error {
	rows := [][]InlineButton{}
	for _, game := range competition.Games {
		if slices.Contains(settings.EnabledGames, game) {
			rows = append(rows, []InlineButton{button(h.Texts.Get(gameLabelKey(game), settings.Locale), appendGame(action, game))})
		}
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "menu:events")})
	text := h.Texts.Get("events.choose_game", settings.Locale)
	if len(settings.EnabledGames) == 0 {
		text = h.Texts.Get("events.empty_no_games", settings.Locale)
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}
func eventGameSettings(settings chat.Settings, game competition.GameCode) (chat.Settings, error) {
	if game == "" {
		return settings, nil
	}
	if !slices.Contains(settings.EnabledGames, game) {
		return settings, newValidationError("game is not enabled")
	}
	settings.EnabledGames = []competition.GameCode{game}
	return settings, nil
}
func (h *UpdateHandler) eventAddGameMenu(ctx context.Context, target replyTarget, settings chat.Settings, game competition.GameCode) error {
	scoped, err := eventGameSettings(settings, game)
	if err != nil {
		return err
	}
	if len(scoped.EnabledGames) != 1 {
		return h.eventGameMenu(ctx, target, settings, "events:add")
	}
	back := "events:add"
	if len(settings.EnabledGames) == 1 {
		back = "menu:events"
	}
	rows := [][]InlineButton{
		{button(h.Texts.Get("events.browse_top", settings.Locale), appendGame("events:browse:top:0", game))},
		{button(h.Texts.Get("events.browse_all", settings.Locale), appendGame("events:browse:all:0", game))},
		{button(h.Texts.Get("events.search", settings.Locale), appendGame("events:search", game))},
		{h.backButton(settings.Locale, back)},
	}
	title := bold(escapeHTML(h.Texts.Get(gameLabelKey(game), settings.Locale))) + "\n\n" + h.Texts.Get("events.add_choose", settings.Locale)
	return h.respond(ctx, target, managedScreenContext(target, settings, title), &InlineKeyboard{InlineKeyboard: rows})
}

const eventBrowsePageSize = 8

func parseEventBrowseCallback(data string) (mode string, page int, err error) {
	parts := strings.Split(data, ":")
	if len(parts) != 4 || parts[0] != "events" || parts[1] != "browse" || (parts[2] != "top" && parts[2] != "all") {
		return "", 0, newValidationError("invalid event browse callback")
	}
	page, err = strconv.Atoi(parts[3])
	if err != nil || page < 0 {
		return "", 0, newValidationError("invalid event browse page")
	}
	return parts[2], page, nil
}

func (h *UpdateHandler) renderEventBrowse(ctx context.Context, target replyTarget, settings chat.Settings, topTierOnly bool, page int) error {
	if len(settings.EnabledGames) != 1 {
		mode := "all"
		if topTierOnly {
			mode = "top"
		}
		return h.eventGameMenu(ctx, target, settings, "events:browse:"+mode+":0")
	}
	game := settings.EnabledGames[0]
	// The catalog is the cache: browsing never calls PandaScore directly.
	// Fetch one extra page so we know whether to render a Next button.
	want := (page+1)*eventBrowsePageSize + 1
	// Pull a broad cached page, then remove tournaments already subscribed in
	// this chat before paginating. This keeps browse pages dense and prevents
	// duplicate add buttons. Request want itself (not a fixed cap) so paging
	// deep enough no longer silently loses the "›" Next button just because
	// a fixed request size undershot how many rows this page needs.
	found, err := h.availableEvents(ctx, settings, "", want, topTierOnly)
	if err != nil {
		return err
	}
	if len(found) > want {
		found = found[:want]
	}
	if len(found) == 0 {
		page = 0
	} else {
		maxPage := (len(found) - 1) / eventBrowsePageSize
		if page > maxPage {
			page = maxPage
		}
	}
	start := page * eventBrowsePageSize
	end := start + eventBrowsePageSize
	if end > len(found) {
		end = len(found)
	}
	rows := h.gameSectionRows(found[start:end], settings.Locale, func(e competition.Event) []InlineButton {
		return []InlineButton{button(eventLabel(e), cbSubscribe(e.ID))}
	})
	mode := "all"
	if topTierOnly {
		mode = "top"
	}
	maxPage := 0
	if len(found) > 0 {
		maxPage = (len(found) - 1) / eventBrowsePageSize
	}
	totalPages := maxPage + 1
	if nav := paginationRow(page, totalPages, fmt.Sprintf("%d / %d", page+1, totalPages), func(p int) string {
		return appendGame(fmt.Sprintf("events:browse:%s:%d", mode, p), game)
	}); nav != nil {
		rows = append(rows, nav)
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, appendGame("events:add", game))})

	title := h.Texts.Get("events.browse_all", settings.Locale)
	if topTierOnly {
		title = h.Texts.Get("events.browse_top", settings.Locale)
	}
	body := bold(escapeHTML(h.Texts.Get(gameLabelKey(game), settings.Locale) + " · " + title))
	if start >= len(found) {
		body += "\n\n" + h.Texts.Get("events.none_active", settings.Locale)
	} else {
		body += "\n\n" + h.Texts.Get("events.choose_active", settings.Locale)
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, body), &InlineKeyboard{InlineKeyboard: rows})
}

// eventsByID batch-fetches events for the given subscriptions in a single
// query and returns them keyed by EventID — avoids one FindEvent call per
// subscription (N+1) in every menu that lists a chat's subscribed events.
func (h *UpdateHandler) eventsByID(ctx context.Context, subs []subscription.EventSubscription) (map[common.EventID]competition.Event, error) {
	ids := make([]common.EventID, len(subs))
	for i, s := range subs {
		ids[i] = s.EventID
	}
	events, err := h.Catalog.FindEvents(ctx, ids)
	if err != nil {
		return nil, err
	}
	byID := make(map[common.EventID]competition.Event, len(events))
	for _, e := range events {
		byID[e.ID] = e
	}
	return byID, nil
}

// distinctGames reports which games a set of tournaments spans.
func distinctGames(events []competition.Event) map[competition.GameCode]struct{} {
	out := map[competition.GameCode]struct{}{}
	for _, e := range events {
		out[e.Game] = struct{}{}
	}
	return out
}

// gameSectionRows lays a list of tournaments out under one header row per
// game, in competition.Games' own order, and returns the rows ready for a
// keyboard.
//
// A chat that follows only one game gets exactly what it always got: the
// headers appear only when there is something to separate. Mixing two
// games into one flat list is fine until a chat enables both and every
// screen becomes a scavenger hunt — an inline keyboard has no grouping of
// its own, so the header is a disabled ("noop") button, the same device
// the pagination counter already uses.
func (h *UpdateHandler) gameSectionRows(events []competition.Event, locale common.LocaleCode,
	row func(competition.Event) []InlineButton) [][]InlineButton {
	byGame := map[competition.GameCode][]competition.Event{}
	for _, e := range events {
		byGame[e.Game] = append(byGame[e.Game], e)
	}
	if len(byGame) <= 1 {
		out := make([][]InlineButton, 0, len(events))
		for _, e := range events {
			out = append(out, row(e))
		}
		return out
	}

	var out [][]InlineButton
	appendSection := func(code competition.GameCode, section []competition.Event) {
		if len(section) == 0 {
			return
		}
		out = append(out, []InlineButton{button("— "+h.Texts.Get(gameLabelKey(code), locale)+" —", "noop")})
		for _, e := range section {
			out = append(out, row(e))
		}
	}
	for _, code := range competition.Games {
		appendSection(code, byGame[code])
		delete(byGame, code)
	}
	// Anything the catalog reports under a game this build doesn't know
	// still has to be reachable, so it goes last rather than vanishing.
	for code, section := range byGame {
		appendSection(code, section)
	}
	return out
}

// gameSectionLines is gameSectionRows for a plain-text list: same rule
// (headings only when there is more than one game to separate), same
// ordering, rendered as italic headings instead of disabled buttons.
func (h *UpdateHandler) gameSectionLines(events []competition.Event, locale common.LocaleCode,
	line func(competition.Event) string) []string {
	byGame := map[competition.GameCode][]competition.Event{}
	for _, e := range events {
		byGame[e.Game] = append(byGame[e.Game], e)
	}
	if len(byGame) <= 1 {
		out := make([]string, 0, len(events))
		for _, e := range events {
			out = append(out, line(e))
		}
		return out
	}

	var out []string
	appendSection := func(code competition.GameCode, section []competition.Event) {
		if len(section) == 0 {
			return
		}
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, italic(escapeHTML(h.Texts.Get(gameLabelKey(code), locale))))
		for _, e := range section {
			out = append(out, line(e))
		}
	}
	for _, code := range competition.Games {
		appendSection(code, byGame[code])
		delete(byGame, code)
	}
	for code, section := range byGame {
		appendSection(code, section)
	}
	return out
}

func eventLabel(e competition.Event) string {
	return e.Tier.Badge() + truncate(e.Name, 48)
}

func (h *UpdateHandler) filterUnsubscribedEvents(ctx context.Context, chatID common.ChatID, events []competition.Event) ([]competition.Event, error) {
	subs, err := h.Subscriptions.Subscriptions(ctx, chatID)
	if err != nil {
		return nil, err
	}
	added := make(map[common.EventID]struct{}, len(subs))
	for _, sub := range subs {
		added[sub.EventID] = struct{}{}
	}
	out := make([]competition.Event, 0, len(events))
	for _, event := range events {
		if _, exists := added[event.ID]; exists {
			continue
		}
		out = append(out, event)
	}
	return out, nil
}

// requestEventSearch sends ForceReply into the chat where the manager tapped the
// button, which may differ from the managed settings.ChatID.
//
// Mention the tapping user: selective only scopes ForceReply when the message mentions
// or replies to that person. mentionHTML also works without an @username.
func (h *UpdateHandler) requestEventSearch(ctx context.Context, cb *CallbackQuery, settings chat.Settings) error {
	if len(settings.EnabledGames) != 1 {
		return h.eventGameMenu(ctx, editTargetFromCallback(cb, settings.ChatID), settings, "events:search")
	}
	ctx = promptPresentation(ctx, cb)
	text := h.Texts.Get("events.search_prompt", settings.Locale) + "\n🎮 " + string(settings.EnabledGames[0]) + "\n" + mentionHTML(cb.From)
	payload := map[string]any{
		"chat_id":      cb.Message.Chat.ID,
		"text":         text,
		"parse_mode":   "HTML",
		"reply_markup": h.promptKeyboard(ctx, settings.Locale, "menu:events"),
	}
	if cb.Message != nil && cb.Message.MessageThreadID != nil {
		payload["message_thread_id"] = *cb.Message.MessageThreadID
	}
	_, err := h.Client.Call(ctx, "sendMessage", payload)
	return err
}

// subscribedEvents is deliberately selection-only. Tournament-specific
// actions live on eventDetails, so a long subscription list stays one row
// per tournament instead of doubling in height.
func (h *UpdateHandler) subscribedEvents(ctx context.Context, target replyTarget, settings chat.Settings, dmContext bool) error {
	return h.subscribedEventsPage(ctx, target, settings, dmContext, 0)
}

func (h *UpdateHandler) subscribedEventsPage(ctx context.Context, target replyTarget, settings chat.Settings, dmContext bool, page int) error {
	controls, err := h.visibleControls(ctx, target, settings.ChatID)
	if err != nil {
		return err
	}
	canEdit := dmContext && controls.events
	list := h.Subscriptions.Subscriptions
	if canEdit {
		list = h.Subscriptions.ManagedSubscriptions
	}
	subs, err := list(ctx, settings.ChatID)
	if err != nil {
		return err
	}
	byID, err := h.eventsByID(ctx, subs)
	if err != nil {
		return err
	}
	live, finished := splitByLiveness(subs, byID, h.Clock.Now())
	visible := pageOfSubscriptions(append(live, finished...), page, "events:mine:")
	rows := h.subscriptionRows(visible, byID, settings.Locale)
	if len(visible.nav) > 0 {
		rows = append(rows, visible.nav)
	}
	if canEdit && len(finished) > 0 {
		rows = append(rows, []InlineButton{button(h.Texts.Get("events.cleanup", settings.Locale, len(finished)), "events:cleanup")})
	}
	// An empty list is a dead end unless it says what to do next: in the
	// DM panel that is the tournament picker one row down, and in a group
	// the same handoff every other administrative action uses.
	hasEvents := len(rows) > 0
	if !hasEvents && canEdit {
		rows = append(rows, []InlineButton{button(h.Texts.Get("events.add", settings.Locale), "events:add")})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "menu:events")})
	body := h.emptySubscriptionsText(settings, canEdit)
	if hasEvents {
		body = bold(escapeHTML(h.Texts.Get("events.mine", settings.Locale))) + "\n" +
			h.Texts.Get("events.mine_summary", settings.Locale, len(live), len(finished))
	}
	if visible.remaining > 0 {
		body += "\n\n" + italic(h.Texts.Get("events.mine_truncated", settings.Locale, visible.remaining))
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, body), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) subscriptionRows(page subscriptionPage, byID map[common.EventID]competition.Event, locale common.LocaleCode) [][]InlineButton {
	var live, finished []competition.Event
	now := h.Clock.Now()
	for _, sub := range page.items {
		event, ok := byID[sub.EventID]
		if !ok {
			continue
		}
		if event.IsSubscribable(now) {
			live = append(live, event)
		} else {
			finished = append(finished, event)
		}
	}
	row := func(event competition.Event) []InlineButton {
		label := eventLabel(event)
		if !event.IsSubscribable(now) {
			label += " · " + h.eventStatusText(event.Status, locale)
		}
		callback := cbEventView(event.ID)
		if page.index > 0 {
			callback += ":" + strconv.FormatInt(int64(page.index), 36)
		}
		return []InlineButton{button(label, callback)}
	}
	return append(h.gameSectionRows(live, locale, row), h.gameSectionRows(finished, locale, row)...)
}

// eventDetails keeps the subscription list focused on choosing a tournament.
// Actions appear only after a tournament is selected, which avoids a second
// row of buttons for every item in long lists.
func (h *UpdateHandler) eventDetails(ctx context.Context, target replyTarget, settings chat.Settings, eventID common.EventID, dmContext bool) error {
	return h.eventDetailsPage(ctx, target, settings, eventID, dmContext, 0)
}

func (h *UpdateHandler) eventDetailsPage(ctx context.Context, target replyTarget, settings chat.Settings, eventID common.EventID, dmContext bool, page int) error {
	event, err := h.Catalog.FindEvent(ctx, eventID)
	if err != nil {
		return err
	}
	if event == nil {
		return h.subscribedEventsPage(ctx, target, settings, dmContext, page)
	}

	status := h.eventStatusText(event.Status, settings.Locale)
	lines := []string{bold(escapeHTML(event.Name)), h.Texts.Get("events.status", settings.Locale, status)}
	if tier := strings.ToUpper(strings.TrimSpace(string(event.Tier))); tier != "" && event.Tier != competition.TierUnranked {
		lines = append(lines, h.Texts.Get("events.tier", settings.Locale, event.Tier.Badge()+tier))
	}
	if line := h.liquipediaLine(ctx, eventID, settings.Locale); line != "" {
		lines = append(lines, line)
	}

	rows := [][]InlineButton{{button(h.Texts.Get("menu.stats", settings.Locale), cbStatsEvent(eventID))}}
	controls, err := h.visibleControls(ctx, target, settings.ChatID)
	if err != nil {
		return err
	}
	majorRows, err := h.majorEventButtons(ctx, settings, event, controls)
	if err != nil {
		return err
	}
	rows = append(rows, majorRows...)
	lines, rows, err = h.subscriptionOverview(ctx, settings, event, lines, rows)
	if err != nil {
		return err
	}
	if controls.events && event.IsSubscribable(h.Clock.Now()) {
		rows = append(rows, h.eventManagementRows(ctx, target, settings.Locale, eventID, dmContext)...)
	}
	back := "events:mine"
	if page > 0 {
		back += ":" + strconv.Itoa(page)
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, back)})
	return h.respond(ctx, target, managedScreenContext(target, settings, strings.Join(lines, "\n")), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) eventManagementRows(ctx context.Context, target replyTarget, locale common.LocaleCode, eventID common.EventID, dmContext bool) [][]InlineButton {
	var rows [][]InlineButton
	if dmContext {
		rows = append(rows, []InlineButton{button(h.Texts.Get("events.unsubscribe", locale), cbUnsubscribe(eventID))})
	}
	if target.topicID != nil || surfaceFrom(ctx) != nil && surfaceFrom(ctx).menu != nil {
		rows = append(rows, []InlineButton{button(h.Texts.Get("events.topic", locale), cbEventTopic(eventID))})
	}
	return rows
}

func (h *UpdateHandler) eventStatusText(status competition.EventStatus, locale common.LocaleCode) string {
	key := "events.status_unknown"
	switch status {
	case competition.EventRunning:
		key = "events.status_running"
	case competition.EventUpcoming:
		key = "events.status_upcoming"
	case competition.EventFinished:
		key = "events.status_finished"
	case competition.EventCancelled:
		key = "events.status_cancelled"
	}
	return h.Texts.Get(key, locale)
}

// liquipediaLine surfaces the region/series metadata Liquipedia already
// caches for this tournament (see internal/app.TournamentMetadataSync) —
// fetched and stored for a while but never shown anywhere until
// now. Best-effort like every other optional enrichment source: a nil
// repository, a lookup error, or no cached row yet all just omit
// the line rather than fail the whole card.
func (h *UpdateHandler) liquipediaLine(ctx context.Context, eventID common.EventID, locale common.LocaleCode) string {
	if h.TournamentMetadata == nil {
		return ""
	}
	meta, err := h.TournamentMetadata.FindTournamentMetadata(ctx, eventID, enrichment.SourceLiquipedia)
	if err != nil || meta == nil {
		return ""
	}
	parts := make([]string, 0, 2)
	if meta.Series != "" {
		parts = append(parts, escapeHTML(meta.Series))
	}
	if meta.Region != "" {
		parts = append(parts, escapeHTML(meta.Region))
	}
	if len(parts) == 0 {
		return ""
	}
	return h.Texts.Get("events.liquipedia", locale, strings.Join(parts, " · "))
}

// upcoming opens the matches screen. A chat following several games picks
// one first, since a merged schedule buries each game's matches in the
// other's; with a single game there is nothing to choose between.
func (h *UpdateHandler) upcoming(ctx context.Context, target replyTarget, settings chat.Settings) error {
	if len(settings.EnabledGames) < 2 {
		return h.upcomingMatches(ctx, target, settings, "")
	}
	var games []InlineButton
	for _, game := range competition.Games {
		if settings.GameEnabled(game) {
			games = append(games, button(h.Texts.Get(gameShortLabelKey(game), settings.Locale), "menu:upcoming:"+gameToken(game)))
		}
	}
	text := h.Texts.Get("upcoming.title", settings.Locale) + "\n\n" + h.Texts.Get("upcoming.choose_game", settings.Locale)
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{games, {h.backButton(settings.Locale, "menu:main")}}}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &kb)
}

func (h *UpdateHandler) upcomingMatches(ctx context.Context, target replyTarget, settings chat.Settings, game competition.GameCode) error {
	matches, err := h.Catalog.FindChatMatches(ctx, settings.ChatID, game, h.Clock.Now(), upcomingMatchLimit)
	if err != nil {
		return err
	}
	eventIDs := make([]common.EventID, 0, len(matches))
	for _, m := range matches {
		if !slices.Contains(eventIDs, m.EventID) {
			eventIDs = append(eventIDs, m.EventID)
		}
	}
	events, err := h.Catalog.FindEvents(ctx, eventIDs)
	if err != nil {
		return err
	}
	loc := chatZone(settings)
	upcoming := h.nearestUpcoming(settings, matches, events, game == "", loc)
	if err := h.attachUpcomingPolls(ctx, settings.ChatID, upcoming); err != nil {
		return err
	}

	body, rows, err := h.upcomingBody(ctx, target, settings, upcoming, loc)
	if err != nil {
		return err
	}
	title := h.Texts.Get("upcoming.title", settings.Locale)
	back := "menu:main"
	if game != "" {
		title += " · " + h.Texts.Get(gameShortLabelKey(game), settings.Locale)
		back = "menu:upcoming"
	}
	text := title + "\n\n" + body
	rows = append(rows, h.upcomingVoteRows(upcoming, settings.Locale)...)
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, back)})
	kb := InlineKeyboard{InlineKeyboard: rows}
	ctx = withWidget(ctx, h.Widgets, settings.ChatID, upcomingWidgetView(upcoming, settings, title))
	if h.Cards != nil && len(upcoming) != 0 {
		ctx = withCard(ctx, h.Cards, settings.ChatID, upcomingCard(upcoming, settings, title))
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, text), &kb)
}

func (h *UpdateHandler) attachUpcomingPolls(ctx context.Context, chatID common.ChatID, upcoming []upcomingMatch) error {
	if h.Predictions == nil || len(upcoming) == 0 {
		return nil
	}
	ids := make([]common.MatchID, len(upcoming))
	for i, item := range upcoming {
		ids[i] = item.match.ID
	}
	polls, err := h.Predictions.PublishedPollLinks(ctx, ids, chatID)
	if err != nil {
		return err
	}
	now := h.Clock.Now()
	for i := range upcoming {
		item := &upcoming[i]
		poll, ok := polls[item.match.ID]
		if !ok {
			continue
		}
		m, ok := poll.LinkedMatch(item.match)
		if !ok {
			continue
		}
		url := common.TelegramMessageURL(chatID.Value, poll.MessageID, poll.TopicID)
		if url == "" {
			continue
		}
		item.match = m
		item.closesAt = poll.ClosesAt.In(item.when.Location())
		item.votingOpen = poll.Status == prediction.PollOpen && now.Before(poll.ClosesAt) &&
			(m.Status == competition.MatchNotStarted || m.Status == competition.MatchPostponed) &&
			(m.ActualStartedAt == nil || now.Before(*m.ActualStartedAt))
		item.pollURL = url
	}
	return nil
}

// A confirmed early start overrides the provider's scheduled time on every surface.
func upcomingKickoff(m competition.Match, now time.Time, loc *time.Location) (competition.Match, time.Time) {
	if (m.Status == competition.MatchNotStarted || m.Status == competition.MatchRunning) && m.ActualStartedAt != nil && !now.Before(*m.ActualStartedAt) {
		m.Status = competition.MatchRunning
		return m, m.ActualStartedAt.In(loc)
	}
	return m, m.ScheduledAt.In(loc)
}

// nearestUpcoming picks the soonest listable matches, in chronological order.
// mixedGames says the list isn't already narrowed to one game.
func (h *UpdateHandler) nearestUpcoming(settings chat.Settings, matches []competition.Match, events []competition.Event,
	mixedGames bool, loc *time.Location) []upcomingMatch {
	byEvent := make(map[common.EventID]competition.Event, len(events))
	for _, event := range events {
		byEvent[event.ID] = event
	}

	// With more than one game followed, a tournament name alone doesn't
	// say which game its matches belong to — and team names don't either.
	// The label is added only then: a single-game chat has nothing to
	// disambiguate and doesn't need the extra word.
	multiGame := mixedGames && len(distinctGames(events)) > 1

	now := h.Clock.Now()
	upcoming := make([]upcomingMatch, 0, len(matches))
	for _, m := range matches {
		if m.ScheduledAt == nil {
			continue
		}
		// Two unresolved qualifier slots add no useful information to a nearest-
		// matches screen; they will appear automatically after the next cached
		// match refresh resolves at least one participant.
		if m.FirstTeam == nil && m.SecondTeam == nil {
			continue
		}
		eventName := h.Texts.Get("upcoming.default_tournament_name", settings.Locale)
		if event, ok := byEvent[m.EventID]; ok {
			eventName = event.Tier.Badge() + event.Name
			if multiGame {
				eventName += " · " + h.Texts.Get(gameShortLabelKey(event.Game), settings.Locale)
			}
		}
		m, when := upcomingKickoff(m, now, loc)
		upcoming = append(upcoming, upcomingMatch{
			eventName: eventName,
			when:      when, match: m,
			// HLTV's countries cover Counter-Strike only; elsewhere the
			// provider's answer is the only one there is.
			preferHLTVFlags: settings.PreferHLTVFlags && gameOf(byEvent, m.EventID) == competition.GameCS2,
		})
	}
	sort.Slice(upcoming, func(i, j int) bool {
		if upcoming[i].when.Equal(upcoming[j].when) {
			return upcoming[i].match.ID.Value.String() < upcoming[j].match.ID.Value.String()
		}
		return upcoming[i].when.Before(upcoming[j].when)
	})
	if len(upcoming) > upcomingMatchLimit {
		upcoming = upcoming[:upcomingMatchLimit]
	}
	return upcoming
}

func (h *UpdateHandler) upcomingBody(ctx context.Context, target replyTarget, s chat.Settings, matches []upcomingMatch, loc *time.Location) (string, [][]InlineButton, error) {
	if len(matches) > 0 {
		return h.renderUpcomingGroups(matches, s, h.Clock.Now().In(loc)), nil, nil
	}
	if len(s.EnabledGames) > 0 {
		followed, err := h.Catalog.HasChatSubscriptions(ctx, s.ChatID)
		if err != nil {
			return "", nil, err
		}
		if followed {
			return h.Texts.Get("upcoming.empty", s.Locale), nil, nil
		}
	}
	var controls panelControls
	if target.chatID != s.ChatID {
		var err error
		controls, err = h.visibleControls(ctx, target, s.ChatID)
		if err != nil {
			return "", nil, err
		}
	}
	if len(s.EnabledGames) == 0 {
		var rows [][]InlineButton
		if controls.settings {
			rows = append(rows, []InlineButton{button(h.Texts.Get("settings.games", s.Locale), "settings:games")})
		}
		return h.emptySubscriptionsText(s, controls.settings), rows, nil
	}
	var rows [][]InlineButton
	if controls.events {
		rows = append(rows, []InlineButton{button(h.Texts.Get("events.add", s.Locale), "events:add")})
	}
	if controls.matches && h.Targets != nil {
		rows = append(rows, []InlineButton{button(h.Texts.Get("targets.menu_entry", s.Locale), "menu:targets")})
	}
	if len(rows) == 0 {
		return h.Texts.Get("upcoming.no_subscriptions_group", s.Locale), nil, nil
	}
	return h.Texts.Get("upcoming.no_subscriptions", s.Locale), rows, nil
}

// upcomingMatchLimit bounds the screen. Grouping makes each match cost
// fewer characters, but Telegram's message limit is still the ceiling.
const upcomingMatchLimit = 10

func (h *UpdateHandler) upcomingVoteRows(items []upcomingMatch, locale common.LocaleCode) [][]InlineButton {
	var open []upcomingMatch
	for _, item := range items {
		if item.votingOpen && item.pollURL != "" {
			open = append(open, item)
		}
	}
	slices.SortStableFunc(open, func(a, b upcomingMatch) int { return a.closesAt.Compare(b.closesAt) })
	var rows [][]InlineButton
	for _, item := range open[:min(3, len(open))] {
		label := h.Texts.Get("upcoming.vote_until", locale, item.closesAt.Format("02.01 15:04"),
			truncate(formatTeamCompact(item.match.FirstTeam), 12), truncate(formatTeamCompact(item.match.SecondTeam), 12))
		rows = append(rows, []InlineButton{urlButton(label, item.pollURL)})
	}
	return rows
}

type upcomingMatch struct {
	closesAt   time.Time
	pollURL    string
	votingOpen bool
	eventName  string
	// when is already in the chat's timezone: every heading and time on
	// this screen is local, and converting once keeps day boundaries and
	// clock times from disagreeing.
	when  time.Time
	match competition.Match
	// preferHLTVFlags travels with the row rather than being read again
	// where it is rendered: the setting belongs to the chat this list was
	// built for, and the renderer no longer has it in hand.
	preferHLTVFlags bool
}

// renderUpcomingGroups groups the next ten chronological matches by event
// identity, preserving the order of each event's earliest match.
func (h *UpdateHandler) renderUpcomingGroups(upcoming []upcomingMatch, settings chat.Settings, now time.Time) string {
	groups := [][]upcomingMatch{{}, {}, {}}
	for _, item := range upcoming {
		index := 1
		if item.votingOpen {
			index = 0
		} else if item.match.Status == competition.MatchRunning {
			index = 2
		}
		groups[index] = append(groups[index], item)
	}
	if len(groups[0]) == 0 && len(groups[2]) == 0 {
		return h.renderUpcomingEvents(upcoming, settings, now)
	}
	var blocks []string
	for i, items := range groups {
		if len(items) == 0 {
			continue
		}
		key := []string{"upcoming.voting", "upcoming.soon", "upcoming.live"}[i]
		blocks = append(blocks, bold(h.Texts.Get(key, settings.Locale))+"\n\n"+h.renderUpcomingEvents(items, settings, now))
	}
	return strings.Join(blocks, "\n\n")
}
func (h *UpdateHandler) renderUpcomingEvents(upcoming []upcomingMatch, settings chat.Settings, now time.Time) string {
	locale := settings.Locale
	var eventOrder []common.EventID
	byEvent := make(map[common.EventID][]upcomingMatch)
	for _, item := range upcoming {
		id := item.match.EventID
		if _, seen := byEvent[id]; !seen {
			eventOrder = append(eventOrder, id)
		}
		byEvent[id] = append(byEvent[id], item)
	}

	var blocks []string
	for _, id := range eventOrder {
		matches := byEvent[id]
		lines := []string{bold(escapeHTML(matches[0].eventName))}
		lastDay := ""
		for _, item := range matches {
			if day := dayKey(item.when); day != lastDay {
				lastDay = day
				lines = append(lines, "", italic(escapeHTML(h.dayHeading(item.when, locale, now))))
			}
			lines = append(lines, h.upcomingMatchLines(item, settings))
		}
		blocks = append(blocks, strings.Join(lines, "\n"))
	}
	return strings.Join(blocks, "\n\n")
}

// gameOf answers which discipline a match belongs to, or empty when the
// event isn't in hand.
func gameOf(byEvent map[common.EventID]competition.Event, eventID common.EventID) competition.GameCode {
	if event, ok := byEvent[eventID]; ok {
		return event.Game
	}
	return ""
}

// upcomingMatchLines renders one match under its day heading. Time and teams
// are the primary line; format and stage are secondary metadata; the
// broadcast link, labelled by platform, comes last — with its language
// spelled out only when it isn't the one the chat asked for.
func (h *UpdateHandler) upcomingMatchLines(item upcomingMatch, settings chat.Settings) string {
	locale := settings.Locale
	// The same flags the poll carries: this list and the poll are the two
	// places a team is named, and they should look like the same product.
	first := h.Crests.name(item.match.FirstTeam, formatTeamCompact(item.match.FirstTeam), item.preferHLTVFlags)
	second := h.Crests.name(item.match.SecondTeam, formatTeamCompact(item.match.SecondTeam), item.preferHLTVFlags)
	match := matchStatusIcon(item.match.Status) + " " + nativeTime(item.when, item.when.Format("15:04")) + " " + bold(first.HTML()) + " — " + bold(second.HTML())
	meta := item.match.Format.Label()
	if item.match.Stage != nil {
		if stage := strings.TrimSpace(*item.match.Stage); stage != "" {
			meta += " · " + stage
		}
	}
	lines := match + "\n  " + escapeHTML(meta)
	if item.pollURL != "" {
		lines += "\n  <a href=\"" + escapeHTML(item.pollURL) + "\">" + h.Texts.Get(ternary(item.votingOpen, "upcoming.vote", "upcoming.poll"), locale) + "</a>"
	}
	preferred := settings.StreamLocale()
	if stream, ok := item.match.StreamFor(preferred); ok {
		lines += "\n  " + streamLine(h.Texts, locale, preferred, stream)
	}
	return lines
}

func matchStatusIcon(status competition.MatchStatus) string {
	switch status {
	case competition.MatchRunning:
		return "🔴"
	case competition.MatchFinished, competition.MatchForfeit:
		return "✅"
	case competition.MatchCancelled:
		return "❌"
	case competition.MatchPostponed:
		return "⏸"
	default:
		return "🕒"
	}
}

// dayKey identifies a calendar day in whatever location t carries, for
// deciding when a new day heading is due.
func dayKey(t time.Time) string { return t.Format("2006-01-02") }

// dayHeading names a day the way someone reading a schedule would: the
// next two days by name, everything else by date and weekday, since "11
// сен, чт" is what tells you whether you will be around for it.
func (h *UpdateHandler) dayHeading(when time.Time, locale common.LocaleCode, now time.Time) string {
	switch dayKey(when) {
	case dayKey(now):
		return when.Format("02.01") + " · " + h.Texts.Get("upcoming.today", locale)
	case dayKey(now.AddDate(0, 0, 1)):
		return when.Format("02.01") + " · " + h.Texts.Get("upcoming.tomorrow", locale)
	}
	return fmt.Sprintf("%d %s, %s", when.Day(), shortMonthName(when.Month(), locale), shortWeekdayName(when.Weekday(), locale))
}

func formatTeamCompact(team *competition.Team) string {
	if team == nil {
		return "TBD"
	}
	return team.Name
}

func upcomingCard(items []upcomingMatch, settings chat.Settings, title string) matchcard.Scene {
	english := settings.Locale.Language() == "en"
	zone := chatZone(settings)
	header := zone.String()
	if len(items) > scheduleLimit {
		header += fmt.Sprintf(ternary(english, " · First %d of %d", " · Первые %d из %d"), scheduleLimit, len(items))
	}
	s := matchcard.Scene{Kind: "schedule", Header: header, Footer: stripHTML(title), English: english}
	for _, item := range items[:min(len(items), scheduleLimit)] {
		m := item.match
		at := item.when
		row := matchcard.ScoreRow{First: formatTeamCompact(m.FirstTeam), Second: formatTeamCompact(m.SecondTeam), Date: at.Format("02.01"), Score: at.Format("15:04")}
		switch {
		case m.Status == competition.MatchRunning:
			row.Score = ternary(english, "Live", "Идёт")
		case m.Status == competition.MatchPostponed && !item.votingOpen:
			row.Date = ternary(english, "Postponed", "Перенос")
			row.Score = "—"
		}
		s.Scores = append(s.Scores, row)
	}
	return s
}

func upcomingWidgetView(upcoming []upcomingMatch, settings chat.Settings, title string) widget.View {
	rowsForWidget := []widget.Row{}
	for _, item := range upcoming {
		first, second := formatTeamCompact(item.match.FirstTeam), formatTeamCompact(item.match.SecondTeam)
		note := item.when.Format("02.01 15:04") + " · " + item.match.Format.Label()
		if item.match.Status == competition.MatchRunning || item.match.Status == competition.MatchPostponed {
			note = matchStatusIcon(item.match.Status) + " " + note
		}
		rowsForWidget = append(rowsForWidget, widget.Row{Name: first + " — " + second, Note: note, Link: upcomingWidgetLink(item, settings)})
	}
	return widget.View{Kind: "upcoming", Title: stripHTML(title), Locale: string(settings.Locale), Period: scoring.AllTime(), Panels: []widget.Panel{{Title: stripHTML(title), Rows: rowsForWidget}}}
}

func upcomingWidgetLink(item upcomingMatch, settings chat.Settings) string {
	if item.pollURL != "" {
		return item.pollURL
	}
	if stream, ok := item.match.StreamFor(settings.StreamLocale()); ok {
		return stream.URL
	}
	return ""
}

func (h *UpdateHandler) availableEvents(ctx context.Context, settings chat.Settings, query string, limit int, top bool) ([]competition.Event, error) {
	if catalog, ok := h.Catalog.(competition.AvailableEventsCatalog); ok {
		return catalog.SearchAvailableEvents(ctx, settings.ChatID, query, limit, top, settings.EnabledGames)
	}
	found, err := h.Catalog.SearchEvents(ctx, query, 1000, top, settings.EnabledGames)
	if err != nil {
		return nil, err
	}
	found, err = h.filterUnsubscribedEvents(ctx, settings.ChatID, found)
	if err != nil {
		return nil, err
	}
	if len(found) > limit {
		found = found[:limit]
	}
	return found, nil
}

func subscriptionOriginKey(origin string) string {
	switch origin {
	case "MANUAL":
		return "events.origin.manual"
	case "AUTO":
		return "events.origin.auto"
	default:
		return "events.origin.legacy"
	}
}

func (h *UpdateHandler) subscriptionOverview(ctx context.Context, settings chat.Settings, event *competition.Event, lines []string, rows [][]InlineButton) ([]string, [][]InlineButton, error) {
	lines = append(lines, "🎮 "+string(event.Game))
	if reader, ok := h.Subscriptions.(interface {
		SubscriptionOverview(context.Context, common.ChatID, common.EventID) (common.SubscriptionOverview, error)
	}); ok {
		overview, err := reader.SubscriptionOverview(ctx, settings.ChatID, event.ID)
		if err != nil {
			return nil, nil, err
		}
		if overview.Origin != "" {
			lines = append(lines, h.Texts.Get(subscriptionOriginKey(overview.Origin), settings.Locale))
		}
		if overview.NextMatch != "" {
			lines = append(lines, h.Texts.Get("events.next_match", settings.Locale, escapeHTML(overview.NextMatch)))
		}
		for _, poll := range overview.Polls {
			if url := common.TelegramMessageURL(settings.ChatID.Value, &poll.MessageID, poll.TopicID); url != "" {
				rows = append(rows, []InlineButton{urlButton(poll.First+" — "+poll.Second, url)})
			}
		}
	}
	for _, game := range settings.AutoSubscribeGames {
		if game == event.Game {
			lines = append(lines, h.Texts.Get("events.auto_active", settings.Locale))
		}
	}

	return lines, rows, nil
}
