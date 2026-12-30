package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/widget"
)

var (
	_ common.OutboxPublisher = (*EventFinishedPublisher)(nil)
	_ common.OutboxPublisher = (*MatchResultPublisher)(nil)
	_ common.OutboxPublisher = (*UnsubscribeConfirmationPublisher)(nil)
	_ common.OutboxPublisher = (*MonthlyDigestPublisher)(nil)
	_ common.OutboxPublisher = (*AnnualDigestPublisher)(nil)
	_ common.OutboxPublisher = (*BigEventPublisher)(nil)
	_ common.OutboxPublisher = (*TeamMatchAskPublisher)(nil)
	_ prediction.Gateway     = (*PollGateway)(nil)
	_ chat.MembershipGateway = (*MembershipAdapter)(nil)
)

func digestRows(rows []common.DigestStanding) string {
	var lines []string
	for _, s := range rows {
		lines = append(lines, fmt.Sprintf("%s %s — ⭐ <b>%d</b> · 🎯 <b>%d%%</b>",
			medalFor(s.Rank), code(escapeHTML(truncate(s.DisplayName, 26))), s.Points, s.Accuracy))
	}
	return strings.Join(lines, "\n")
}

func annualHighlightsText(texts *Texts, locale common.LocaleCode, year int, h common.AnnualHighlightsNotification) string {
	var items []string
	if h.Comeback != nil {
		items = append(items, texts.Get("digest.comeback", locale,
			code(escapeHTML(truncate(h.Comeback.DisplayName, 28))), h.Comeback.StartRank, h.Comeback.FinalRank))
	}
	if h.Sniper != nil {
		items = append(items, texts.Get("digest.sniper", locale,
			code(escapeHTML(truncate(h.Sniper.DisplayName, 28))), h.Sniper.Accuracy, h.Sniper.Predictions))
	}
	if h.Expert != nil {
		items = append(items, texts.Get("digest.expert", locale,
			code(escapeHTML(truncate(h.Expert.DisplayName, 28))), h.Expert.Value))
	}
	if h.Exact != nil {
		items = append(items, texts.Get("digest.exact", locale,
			code(escapeHTML(truncate(h.Exact.DisplayName, 28))), h.Exact.Value))
	}
	if h.Streak != nil {
		items = append(items, texts.Get("digest.streak", locale,
			code(escapeHTML(truncate(h.Streak.DisplayName, 28))), h.Streak.Value))
	}
	if h.TeamSynergy != nil {
		items = append(items, texts.Get("digest.team_synergy", locale,
			code(escapeHTML(truncate(h.TeamSynergy.DisplayName, 24))),
			bold(escapeHTML(truncate(h.TeamSynergy.TeamName, 24))),
			h.TeamSynergy.Correct, h.TeamSynergy.Predictions, h.TeamSynergy.Accuracy))
	}
	if len(items) == 0 {
		return ""
	}
	return texts.Get("digest.highlights", locale, year) + "\n\n" + strings.Join(items, "\n\n")
}

// sendToChat sends a group message, recovering from the two failures that
// aren't about the message itself: a forum topic that no longer exists,
// and a group that has since become a supergroup.
//
// The migration case matters because a supergroup gets a brand-new chat id
// and every queued message still addressed to the old one fails until it
// runs out of retries — thirteen match results died that way in production
// before this existed. Telegram hands back the new id in the error, so the
// send can be re-aimed; chats (when provided) also learns it, so the
// next message starts out addressed correctly.
func sendToChat(ctx context.Context, client *Client, chats chat.Repository, payload map[string]any) error {
	_, err := sendChatMessage(ctx, client, chats, payload)
	return err
}

func sendChatMessage(ctx context.Context, client *Client, chats chat.Repository, payload map[string]any) (json.RawMessage, error) {
	if err := checkChatDestination(ctx, chats, payload); err != nil {
		return nil, err
	}
	return sendCheckedChatMessage(ctx, client, chats, payload)
}

func sendCheckedChatMessage(ctx context.Context, client *Client, chats chat.Repository, payload map[string]any) (json.RawMessage, error) {
	raw, err := client.Call(ctx, "sendMessage", payload)
	var apiErr *APIError
	if !errors.As(err, &apiErr) {
		return raw, err
	}
	if apiErr.IsTopicUnavailable() || apiErr.IsReplyUnavailable() {
		if apiErr.IsTopicUnavailable() {
			delete(payload, "message_thread_id")
		}
		delete(payload, "reply_parameters")
		raw, err = client.Call(ctx, "sendMessage", payload)
		if !errors.As(err, &apiErr) {
			return raw, err
		}
	}
	newID, migrated := apiErr.MigratedTo()
	if !migrated {
		return nil, retireChatDestination(ctx, chats, payload, apiErr)
	}
	oldID := chatIDFromPayload(payload)
	if chats != nil && oldID != 0 {
		_ = chats.MigrateChatID(ctx, common.ChatID{Value: oldID}, common.ChatID{Value: newID})
	}
	payload["chat_id"] = newID
	delete(payload, "message_thread_id")
	delete(payload, "reply_parameters")
	return client.Call(ctx, "sendMessage", payload)
}

type MonthlyDigestPublisher struct{ standingsPublisher }

func NewMonthlyDigestPublisher(client *Client, chats chat.Repository, texts *Texts) *MonthlyDigestPublisher {
	return &MonthlyDigestPublisher{standingsPublisher{client: client, chats: chats, texts: texts}}
}

func (p *MonthlyDigestPublisher) Supports(eventType string) bool {
	return eventType == "telegram.monthly-digest"
}

func (p *MonthlyDigestPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.MonthlyDigestNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	locale := resolveLocale(ctx, p.chats, common.ChatID{Value: n.ChatID})
	month := time.Month(n.Month)
	monthName := shortMonthName(month, locale)

	selected, extraOdds, oddsOnly, err := digestRankingSelection(ctx, p.chats, n.ChatID, [][]common.DigestStanding{n.MonthStandings, n.YearStandings}, []scoring.StatsPeriod{scoring.ForMonth(n.Year, month), scoring.YearThrough(n.Year, month)})
	if err != nil {
		return err
	}
	n.MonthStandings, n.YearStandings = selected[0], selected[1]

	parts := []string{
		p.texts.Get("digest.monthly_title", locale, escapeHTML(monthName), n.Year),
		p.texts.Get("digest.month_top", locale),
		digestRows(n.MonthStandings),
	}
	if len(n.YearStandings) > 0 {
		parts = append(parts, p.texts.Get("digest.year_progress", locale, n.Year), digestRows(n.YearStandings))
	}
	if oddsOnly {
		parts[0] += " · " + p.texts.Get("odds.title", locale)
	}
	text := strings.Join(parts, "\n\n")
	payload := map[string]any{
		"chat_id": n.ChatID, "text": text, "parse_mode": "HTML",
		"reply_markup": InlineKeyboard{InlineKeyboard: [][]InlineButton{{
			button(p.texts.Get("digest.full_month", locale), fmt.Sprintf("stats:month:%04d-%02d", n.Year, n.Month)),
			button(p.texts.Get("digest.full_year", locale, n.Year), fmt.Sprintf("stats:year:%d", n.Year)),
		}}},
	}
	if n.TopicID != nil {
		payload["message_thread_id"] = *n.TopicID
	}
	blocks := []any{richParagraph(parts[0]), digestTable(p.texts, locale, n.MonthStandings)}
	if len(n.YearStandings) > 0 {
		blocks = append(blocks, richDetails(p.texts.Get("digest.year_progress", locale, n.Year), []any{digestTable(p.texts, locale, n.YearStandings)}))
	}
	blocks = appendDigestOdds(p.texts, locale, extraOdds, []string{monthName, strconv.Itoa(n.Year)}, blocks, payload)
	ctx = withDigestCard(ctx, p.Cards, p.texts, n.ChatID, locale, monthName+" "+strconv.Itoa(n.Year), n.MonthStandings, oddsOnly)
	return p.publishDigest(ctx, message, "MONTHLY", fmt.Sprintf("%04d-%02d", n.Year, n.Month), n.Revision, payload, blocks, locale)
}

type AnnualDigestPublisher struct{ standingsPublisher }

func NewAnnualDigestPublisher(client *Client, chats chat.Repository, texts *Texts) *AnnualDigestPublisher {
	return &AnnualDigestPublisher{standingsPublisher{client: client, chats: chats, texts: texts}}
}

func (p *AnnualDigestPublisher) Supports(eventType string) bool {
	return eventType == "telegram.annual-digest"
}

func (p *AnnualDigestPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.AnnualDigestNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	locale := resolveLocale(ctx, p.chats, common.ChatID{Value: n.ChatID})
	selected, extraOdds, oddsOnly, err := digestRankingSelection(ctx, p.chats, n.ChatID, [][]common.DigestStanding{n.DecemberStandings, n.YearStandings}, []scoring.StatsPeriod{scoring.ForMonth(n.Year, time.December), scoring.ForYear(n.Year)})
	if err != nil {
		return err
	}
	n.DecemberStandings, n.YearStandings = selected[0], selected[1]

	parts := []string{p.texts.Get("digest.annual_title", locale, n.Year)}
	if len(n.DecemberStandings) > 0 {
		parts = append(parts, p.texts.Get("digest.december_top", locale), digestRows(n.DecemberStandings))
	}
	parts = append(parts,
		p.texts.Get("digest.year_top", locale), digestRows(n.YearStandings),
	)
	if !oddsOnly {
		parts = append(parts, p.texts.Get("digest.year_summary", locale, n.Participants, n.Predictions))
	}
	if highlights := annualHighlightsText(p.texts, locale, n.Year, n.Highlights); highlights != "" {
		parts = append(parts, highlights)
	}
	if oddsOnly {
		parts[0] += " · " + p.texts.Get("odds.title", locale)
	}
	text := strings.Join(parts, "\n\n")
	payload := map[string]any{
		"chat_id": n.ChatID, "text": text, "parse_mode": "HTML",
		"reply_markup": InlineKeyboard{InlineKeyboard: [][]InlineButton{{
			button(p.texts.Get("digest.full_month", locale), fmt.Sprintf("stats:month:%04d-12", n.Year)),
			button(p.texts.Get("digest.full_year", locale, n.Year), fmt.Sprintf("stats:year:%d", n.Year)),
		}}},
	}
	if n.TopicID != nil {
		payload["message_thread_id"] = *n.TopicID
	}
	blocks := []any{richParagraph(parts[0]), digestTable(p.texts, locale, n.YearStandings), richParagraph(p.texts.Get("digest.year_summary", locale, n.Participants, n.Predictions))}
	if len(n.DecemberStandings) > 0 {
		blocks = append(blocks, richDetails(p.texts.Get("digest.december_top", locale), []any{digestTable(p.texts, locale, n.DecemberStandings)}))
	}
	if highlights := annualHighlightsText(p.texts, locale, n.Year, n.Highlights); highlights != "" {
		blocks = append(blocks, richDetails(p.texts.Get("rich.awards", locale), []any{richParagraph(highlights)}))
	}
	blocks = appendDigestOdds(p.texts, locale, extraOdds, []string{shortMonthName(time.December, locale), strconv.Itoa(n.Year)}, blocks, payload)
	ctx = withDigestCard(ctx, p.Cards, p.texts, n.ChatID, locale, strconv.Itoa(n.Year), n.YearStandings, oddsOnly)
	return p.publishDigest(ctx, message, "ANNUAL", fmt.Sprintf("%04d", n.Year), n.Revision, payload, blocks, locale)
}

func medalFor(rank int) string {
	switch rank {
	case 1:
		return "🥇"
	case 2:
		return "🥈"
	case 3:
		return "🥉"
	default:
		return "  "
	}
}

func resolveLocale(ctx context.Context, chats chat.Repository, chatID common.ChatID) common.LocaleCode {
	settings, err := deliveryChat(ctx, chats, chatID)
	if err != nil || settings == nil {
		return common.LocaleRU
	}
	return settings.Locale
}

// truncate cuts s to at most n runes (not bytes): a byte-based s[:n] can
// split a multi-byte UTF-8 character in half — a real risk here since RU
// (Cyrillic, 2 bytes/rune) is this bot's default locale, not an edge case.
func truncate(s string, n int) string {
	runes := []rune(s)
	if len(runes) > n {
		return string(runes[:n])
	}
	return s
}

// EventFinishedPublisher publishes the "telegram.event-finished" outbox
// event type.
type EventFinishedPublisher struct{ standingsPublisher }

func NewEventFinishedPublisher(client *Client, chats chat.Repository, texts *Texts) *EventFinishedPublisher {
	return &EventFinishedPublisher{standingsPublisher{client: client, chats: chats, texts: texts}}
}

func (p *EventFinishedPublisher) Supports(eventType string) bool {
	return eventType == "telegram.event-finished"
}

func (p *EventFinishedPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.EventFinishedNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	settings, err := deliveryChat(ctx, p.chats, common.ChatID{Value: n.ChatID})
	if err != nil {
		return err
	}
	locale := common.LocaleRU
	if settings != nil {
		locale = settings.Locale
	}

	ensureEventMedals(&n)
	oddsOnly, err := filterEventOdds(ctx, p.chats, &n)
	if err != nil {
		return err
	}

	format, err := majorLayout(ctx, p.chats, n.ChatID, n.EventID)
	if err != nil {
		return err
	}
	splitMajor := n.MajorFinal || len(n.FinalStandings) > 0
	visibility := configuredListVisibility(settings, splitMajor)
	layout := resultBoardLayout{format: format, visibility: visibility, hasFinal: len(n.FinalStandings) > 0}
	mode := eventTable(settings, &n, &layout)
	ctx = p.standingsCard(ctx, n, locale, layout, oddsOnly)
	if mode == chat.EventTableCompact {
		payload := p.eventTablePayload(n, locale, mode, p.compactSummary(n, locale, layout, oddsOnly))
		return p.publishTable(ctx, message, n, locale, payload, nil)
	}
	header := p.texts.Get("event.finished", locale, escapeHTML(n.EventName))
	podium, rankingBlocks := p.eventRankings(n, locale, oddsOnly, splitMajor, layout)
	text := header + "\n\n" + podium
	blocks := append([]any{richParagraph(header)}, rankingBlocks...)
	awards := renderEventAwards(p.texts, locale, n.Awards)
	if awards != "" {
		text += "\n\n" + awards
		blocks = append(blocks, richDetails(p.texts.Get("rich.awards", locale), []any{richParagraph(awards)}))
	}
	oddsText, oddsBlock := p.eventOddsRankings(n.OddsStandings, locale, visibility)
	if oddsBlock != nil {
		text += "\n\n" + oddsText
		blocks = append(blocks, oddsBlock)
	}
	text += "\n\n" + p.texts.Get("event.congratulations", locale)
	if mvp := finalMVPText(p.texts, locale, n.FinalMVPs); mvp != "" {
		blocks = append(blocks, richParagraph(mvp))
		text += "\n\n" + mvp
	}

	msgPayload := p.eventTablePayload(n, locale, mode, text)
	if visibility != chat.ResultListsOpen && settings != nil && settings.ResultPlainText && len(text) <= 4096 {
		blocks = nil
	}
	return p.publishTable(ctx, message, n, locale, msgPayload, blocks)
}

func ensureEventMedals(n *common.EventFinishedNotification) {
	if n.MedalsVerified {
		return
	}
	for i := range n.Standings {
		n.Standings[i].Medal = common.EventMedalSymbol(n.Standings[i].Rank)
	}
}

func (p *EventFinishedPublisher) eventRankings(n common.EventFinishedNotification, locale common.LocaleCode, oddsOnly, splitMajor bool, layout resultBoardLayout) (string, []any) {
	switch {
	case splitMajor:
		boards := eventResultBoards(n, p.texts, locale, oddsOnly)
		return majorBoardsText(p.texts, locale, boards, layout), appendMajorRichBoards(nil, boards, p.texts, locale, layout)
	case layout.visibility == chat.ResultListsHidden:
		label := resultListTitle(p.texts, locale, oddsOnly)
		return collapsedResultText(label, standingLines(n.Standings)), []any{richDetails(label, majorTables(p.texts, locale, n.Standings))}
	default:
		podium := rankingPodium(p.texts, locale, p.eventPodium(n.Standings, locale, oddsOnly), oddsOnly)
		blocks := majorTables(p.texts, locale, n.Standings)
		if oddsOnly {
			blocks = append([]any{richParagraph(p.texts.Get("odds.title", locale))}, blocks...)
		}
		return podium, blocks
	}
}

func (p *EventFinishedPublisher) eventOddsRankings(rows []common.StandingNotification, locale common.LocaleCode, visibility chat.ResultListVisibility) (string, any) {
	if len(rows) == 0 {
		return "", nil
	}
	label := p.texts.Get("odds.title", locale)
	text := label + "\n" + p.eventPodium(rows, locale, true)
	if visibility != chat.ResultListsOpen {
		text = collapsedResultText(label, standingLines(rows))
	}
	cells := make([][]string, 0, len(rows))
	for _, row := range rows {
		cells = append(cells, []string{strconv.Itoa(row.Rank), row.DisplayName, strconv.Itoa(row.Points)})
	}
	table := richTable([]string{"#", p.texts.Get("rich.participant", locale), p.texts.Get("rich.points", locale)}, cells)
	return text, richDetails(label, []any{table})
}

func (p *EventFinishedPublisher) eventPodium(standings []common.StandingNotification, locale common.LocaleCode, oddsOnly bool) string {
	var lines []string
	for _, s := range standings {
		if s.Rank > 3 {
			continue
		}
		medal := s.Medal
		if oddsOnly {
			medal = common.EventMedalSymbol(s.Rank)
		}
		lines = append(lines, fmt.Sprintf("%s %s %s — %s", medal, code(escapeHTML(truncate(s.DisplayName, 28))),
			code(statsBreakdown(s.ExactPredictions, s.CorrectPredictions, s.Predictions)), bold(strconv.Itoa(s.Points))))
	}
	if len(lines) == 0 {
		return p.texts.Get("stats.empty", locale)
	}
	return strings.Join(lines, "\n")
}

// TargetCrossSellPublisher publishes the
// "telegram.target-cross-sell-offer" outbox event type (see
// app.TargetCrossSellService): the one-tap "this team you follow plays in
// a tournament you haven't subscribed to" prompt. Subscribe reuses the
// plain "subscribe:<eventID>" route; dismiss is its own small callback
// (target_cross_sell_flow.go) so the offer never repeats after being
// waved off.
type TargetCrossSellPublisher struct {
	client *Client
	chats  chat.Repository
	texts  *Texts
}

func NewTargetCrossSellPublisher(client *Client, chats chat.Repository, texts *Texts) *TargetCrossSellPublisher {
	return &TargetCrossSellPublisher{client: client, chats: chats, texts: texts}
}

func (p *TargetCrossSellPublisher) Supports(eventType string) bool {
	return eventType == "telegram.target-cross-sell-offer"
}

func (p *TargetCrossSellPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n app.TargetCrossSellNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	locale := resolveLocale(ctx, p.chats, common.ChatID{Value: n.ChatID})
	text := p.texts.Get("crosssell.offer", locale, escapeHTML(n.TargetName), escapeHTML(n.EventName))
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{
		{button(p.texts.Get("crosssell.subscribe", locale), "subscribe:"+n.EventID)},
		{button(p.texts.Get("crosssell.dismiss", locale), crossSellDismissPrefix+n.EventID)},
	}}
	payload := map[string]any{
		"chat_id": n.ChatID, "text": text, "parse_mode": "HTML",
		"reply_markup": kb,
	}
	return sendToChat(ctx, p.client, p.chats, payload)
}

// MatchResultPublisher publishes the "telegram.match-result" outbox event
// type.
type MatchResultPublisher struct {
	PinQueue interface {
		QueueUnpin(context.Context, int64, *int64) error
	}
	Receipts interface {
		Delivery(context.Context, string) (json.RawMessage, error)
		SaveDelivery(context.Context, string, json.RawMessage) error
	}
	Cards   *CardManager
	Widgets *WidgetManager
	client  *Client
	chats   chat.Repository
	texts   *Texts
	// botUsername mirrors UpdateHandler.BotUsername — resolved once at
	// startup via getMe, used to hand the personal "my rank" view off to a
	// DM instead of posting it in the group. Empty falls back to the old
	// in-group callback button.
	botUsername string
	// Crests is optional; see CrestEmojis.
	Crests *CrestEmojis
}

func NewMatchResultPublisher(client *Client, chats chat.Repository, texts *Texts, botUsername string) *MatchResultPublisher {
	return &MatchResultPublisher{client: client, chats: chats, texts: texts, botUsername: botUsername}
}

func (p *MatchResultPublisher) Supports(eventType string) bool {
	return eventType == "telegram.match-result"
}

func movementIndicator(rank int, previousRank *int, texts *Texts, locale common.LocaleCode) string {
	if previousRank == nil {
		return texts.Get("result.new", locale)
	}
	return rankChange(rank, previousRank)
}

// teamNames labels both teams the way the poll that was settled labelled
// them: crest emoji when there is one, else the flag the chat prefers.
func (p *MatchResultPublisher) teamNames(ctx context.Context, n common.MatchResultNotification) (crestName, crestName) {
	preferHLTV := false
	if settings, err := deliveryChat(ctx, p.chats, common.ChatID{Value: n.ChatID}); err == nil && settings != nil {
		preferHLTV = settings.PreferHLTVFlags && n.Game == string(competition.GameCS2)
	}
	return p.Crests.name(badgeTeam(n.FirstSide), n.FirstTeam, preferHLTV),
		p.Crests.name(badgeTeam(n.SecondSide), n.SecondTeam, preferHLTV)
}

// badgeTeam rebuilds enough of a team to look its crest and flag up, or nil
// when the payload named none.
func badgeTeam(b common.TeamBadge) *competition.Team {
	id, err := uuid.Parse(b.TeamID)
	if err != nil {
		return nil
	}
	return &competition.Team{ID: common.TeamID{Value: id}, Location: b.Location, HLTVLocation: b.HLTVLocation}
}

func (p *MatchResultPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.MatchResultNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	delivered, err := p.delivered(ctx, message.ID.String())
	if err != nil {
		return err
	}
	if delivered {
		return p.queueUnpin(ctx, n)
	}
	post := postTarget(n.ChatID, n.TopicID, "")
	if store, ok := p.Receipts.(common.PublishedPostStore); ok && message.AggregateID != "" {
		post.Key = "match:" + message.AggregateID
		post, err = store.FindPost(ctx, post)
		if err != nil {
			return err
		}
		n.Corrected = n.Corrected || post.MessageID > 0
	}
	settings, err := deliveryChat(ctx, p.chats, common.ChatID{Value: n.ChatID})
	if err != nil {
		return err
	}
	if err := p.checkResultAI(ctx, &n); err != nil {
		return err
	}
	if settings != nil {
		ctx = context.WithValue(ctx, deliveryChatKey{}, settings)
		if store, ok := p.Receipts.(common.ResultGroupStore); ok && useResultGroup(n, post, settings.NotificationMode) {
			if err := p.sendGroupedResult(ctx, store, message, *settings, n, &post); err != nil {
				return err
			}
			return p.finishResult(ctx, message.ID.String(), n, post)
		}
	}
	if err := p.sendResult(ctx, n, &post); err != nil {
		return err
	}
	return p.finishResult(ctx, message.ID.String(), n, post)
}

//nolint:gocyclo // result delivery assembles optional media, rankings and AI blocks in one atomic payload.
func (p *MatchResultPublisher) sendResult(ctx context.Context, n common.MatchResultNotification, post *common.PublishedPost) error {
	oddsPreview, oddsOnly, err := p.resultOdds(ctx, &n)
	if err != nil {
		return err
	}
	locale := resolveLocale(ctx, p.chats, common.ChatID{Value: n.ChatID})

	if !n.MajorFinal {
		if err := p.limitStandings(ctx, &n); err != nil {
			return err
		}
	}

	format, err := majorLayout(ctx, p.chats, n.ChatID, n.EventID)
	if err != nil {
		return err
	}
	settings, err := deliveryChat(ctx, p.chats, common.ChatID{Value: n.ChatID})
	if err != nil {
		return err
	}
	visibility := configuredListVisibility(settings, n.MajorFinal)
	layout := resultBoardLayout{format: format, visibility: visibility, hasFinal: len(n.FinalStandings) > 0}

	standingsText := resultStandingsText(n, p.texts, locale, oddsOnly)

	first, second := p.teamNames(ctx, n)
	title := fmt.Sprintf("%s %s %s", bold(first.HTML()), code(escapeHTML(n.Score)), bold(second.HTML()))
	var contextParts []string
	contextParts = append(contextParts, escapeHTML(n.EventName))
	if n.Stage != nil && *n.Stage != "" {
		contextParts = append(contextParts, escapeHTML(*n.Stage))
	}
	contextParts = append(contextParts, escapeHTML(n.Format))
	contextLine := italic(strings.Join(contextParts, " · "))

	titleText := fmt.Sprintf("%s\n\n%s\n%s", p.resultHeading(n, locale), title, contextLine)
	boardText := p.texts.Get("result.leaderboard", locale) + "\n" + standingsText
	if n.MajorFinal {
		boardText = majorBoardsText(p.texts, locale, majorMatchBoards(p.texts, locale, n), layout)
	} else if visibility == chat.ResultListsHidden && len(n.Standings) > 0 {
		boardText = collapsedResultText(resultListTitle(p.texts, locale, oddsOnly), standingLines(n.Standings))
	}
	blocks := p.resultBlocks(n, locale, oddsOnly, settings, layout, title, contextLine)
	titleText, blocks = p.addAIForecast(locale, n.AI, titleText, blocks)
	text := titleText + "\n\n" + boardText
	msgPayload := map[string]any{"chat_id": n.ChatID, "text": text, "parse_mode": "HTML"}
	if n.TopicID != nil {
		msgPayload["message_thread_id"] = *n.TopicID
	}
	if n.ReplyToMessageID != nil {
		msgPayload["reply_parameters"] = map[string]any{"message_id": *n.ReplyToMessageID, "allow_sending_without_reply": true}
	}
	myStatsButton := button(p.texts.Get("stats.mine", locale), "stats:notif:mine:"+n.EventID)
	link := personalEventStatsURL(p.botUsername, n.ChatID, n.EventID)
	if link != "" {
		myStatsButton = urlButton(p.texts.Get("stats.mine", locale), link)
	}
	buttons := []InlineButton{myStatsButton}
	if link == "" && !n.MajorFinal {
		buttons = append([]InlineButton{button(p.texts.Get("stats.all", locale), "stats:notif:event:"+n.EventID)}, buttons...)
	}
	msgPayload["reply_markup"] = InlineKeyboard{InlineKeyboard: [][]InlineButton{buttons}}

	if settings != nil && settings.NotificationMode == chat.NotifyDetailed {
		blocks = p.detailedResult(locale, n, blocks, msgPayload)
	} else if len(n.MapScores) > 0 {
		details := make([]any, 0, len(n.MapScores))
		for _, score := range n.MapScores {
			details = append(details, richParagraph(escapeHTML(score)))
		}
		blocks = append(blocks, richDetails(p.texts.Get("rich.maps", locale), details))
	}
	blocks = appendOddsPreview(p.texts, locale, oddsPreview, blocks, msgPayload, visibility != chat.ResultListsOpen)
	ctx = withCard(ctx, p.Cards, common.ChatID{Value: n.ChatID}, matchResultCard(ctx, p.Cards, n, locale))
	if n.MajorFinal || visibility == chat.ResultListsHidden {
		plain := settings != nil && settings.ResultPlainText
		useRich := !plain || len(stringValue(msgPayload["text"])) > 4096 ||
			(visibility == chat.ResultListsOpen && format == scoring.MajorFinalFocus && layout.hasFinal && n.MajorFinal)
		if useRich {
			ctx = richContext(ctx, blocks)
		}
		return publishPost(ctx, p.client, p.chats, msgPayload, post)
	}

	rowsForWidget := []widget.Row{}
	for _, row := range n.Standings {
		note := ""
		if row.PointsDelta != 0 {
			note = fmt.Sprintf("%+d", row.PointsDelta)
		}
		rowsForWidget = append(rowsForWidget, widget.Row{UserID: row.UserID, Name: row.DisplayName, Rank: row.Rank, PreviousRank: row.PreviousRank, Points: row.Points, Correct: row.CorrectPredictions, Predictions: row.Predictions, Exact: row.ExactPredictions, Note: note})
	}
	panels := []widget.Panel{{Title: p.texts.Get("rich.participant", locale), Rows: rowsForWidget}}
	panels = appendOddsPanel(panels, p.texts.Get("odds.title", locale), oddsPreview)
	panels = append(panels, aiWidgetPanel(n.AIBenchmark)...)
	if len(n.MapScores) > 0 {
		maps := []widget.Row{}
		for _, score := range n.MapScores {
			maps = append(maps, widget.Row{Name: score})
		}
		panels = append(panels, widget.Panel{Title: p.texts.Get("rich.maps", locale), Rows: maps})
	}
	periodForWidget := scoring.AllTime()
	if id, parseErr := uuid.Parse(n.EventID); parseErr == nil {
		periodForWidget = scoring.ForEvent(common.EventID{Value: id})
	}
	ctx = withWidget(ctx, p.Widgets, common.ChatID{Value: n.ChatID}, widget.View{Kind: "result", Title: stripHTML(title), Locale: string(locale), Period: periodForWidget, Panels: panels})
	if settings == nil || !settings.ResultPlainText {
		ctx = richContext(ctx, blocks)
	}
	return publishPost(ctx, p.client, p.chats, msgPayload, post)
}

func (p *MatchResultPublisher) resultHeading(n common.MatchResultNotification, locale common.LocaleCode) string {
	if n.Corrected {
		return p.texts.Get("result.corrected", locale)
	}
	return p.texts.Get("result.finished", locale)
}

func (p *MatchResultPublisher) resultBlocks(n common.MatchResultNotification, locale common.LocaleCode, oddsOnly bool, settings *chat.Settings, layout resultBoardLayout, title, contextLine string) []any {
	ranked := settings != nil && settings.AIBenchmarkRanked
	blocks := []any{richParagraph(p.resultHeading(n, locale)), richParagraph(title), richParagraph(contextLine)}
	benchmark := rankedBenchmark(ranked, n.AIBenchmark)
	switch {
	case n.MajorFinal:
		return appendMajorRichBoards(blocks, majorMatchBoards(p.texts, locale, n), p.texts, locale, layout)
	case layout.visibility == chat.ResultListsHidden && len(n.Standings) > 0:
		return append(blocks, richDetails(resultListTitle(p.texts, locale, oddsOnly), majorTables(p.texts, locale, n.Standings)))
	default:
		return appendRankingBlock(p.texts, locale, blocks, n.Standings, oddsOnly, benchmark)
	}
}

func resultListTitle(texts *Texts, locale common.LocaleCode, oddsOnly bool) string {
	if oddsOnly {
		return texts.Get("odds.title", locale)
	}
	return texts.Get("result.leaderboard", locale)
}

// BigEventPublisher publishes the "telegram.big-event-discovered" outbox
// event type: a proactive suggestion, sent to a chat not yet subscribed to
// a newly discovered S/A tier tournament, with a one-tap subscribe button
// (reusing the same "subscribe:<eventId>" flow /events search results use).
type BigEventPublisher struct {
	client *Client
	chats  chat.Repository
	texts  *Texts
}

func NewBigEventPublisher(client *Client, chats chat.Repository, texts *Texts) *BigEventPublisher {
	return &BigEventPublisher{client: client, chats: chats, texts: texts}
}

// telegram.auto-subscribed shares this publisher (and the notification
// payload shape) with telegram.big-event-discovered — same "a new S/A
// tournament showed up" fact, just already acted on for a chat that opted
// into AutoSubscribeTopTier rather than needing a tap to join.
func (p *BigEventPublisher) Supports(eventType string) bool {
	return eventType == "telegram.big-event-discovered" || eventType == "telegram.auto-subscribed"
}

func (p *BigEventPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.BigEventDiscoveredNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	locale := resolveLocale(ctx, p.chats, common.ChatID{Value: n.ChatID})
	badge := competition.EventTier(n.Tier).Badge()

	var text string
	var btn InlineButton
	if message.Type == "telegram.auto-subscribed" {
		text = p.texts.Get("bigevent.auto_subscribed", locale, badge+escapeHTML(n.EventName))
		btn = button(p.texts.Get("events.unsubscribe", locale), "unsubscribe:"+n.EventID)
	} else {
		text = p.texts.Get("bigevent.announcement", locale, badge+escapeHTML(n.EventName))
		btn = button(p.texts.Get("bigevent.subscribe", locale), "subscribe:"+n.EventID)
	}
	payload := map[string]any{
		"chat_id": n.ChatID, "text": text, "parse_mode": "HTML",
		"reply_markup": InlineKeyboard{InlineKeyboard: [][]InlineButton{{btn}}},
	}
	if n.TopicID != nil {
		payload["message_thread_id"] = *n.TopicID
	}
	return sendToChat(ctx, p.client, p.chats, payload)
}

// UnsubscribeConfirmationPublisher delivers one manager's copy of an
// unsubscribe confirmation request (the "telegram.unsubscribe-confirmation"
// outbox event type).
//
// Telegram refuses a bot's first message to a user who has never started a
// chat with it. That refusal is expected rather than exceptional here, so
// it isn't an error to retry: the recipient is marked unreachable — which
// keeps future requests from counting on them — and the message is dropped.
type UnsubscribeConfirmationPublisher struct {
	Client        *Client
	Chats         chat.Repository
	Texts         *Texts
	Metrics       AdminMetrics
	Approvals     chat.PendingApprovalRepository
	Subscriptions subscription.Repository
	Authorization *chat.AuthorizationService
	Clock         common.Clock
}

func approvalDeliveryMatches(p *chat.PendingApproval, group string, n common.UnsubscribeConfirmationNotification, now time.Time) bool {
	if p == nil || !validApproval(p) || p.Expired(now) || p.SelfConfirmable {
		return false
	}
	kind := chat.ApprovalKind(n.Kind)
	if kind == "" {
		kind = chat.ApprovalUnsubscribe
	}
	return p.Kind == kind && group == p.ChatID.String() && n.UserID != p.RequestedBy.Value
}

func (p *UnsubscribeConfirmationPublisher) checkDelivery(ctx context.Context, group string, n common.UnsubscribeConfirmationNotification) error {
	stale := &common.DiscardedError{Reason: "approval no longer available"}
	id, err := common.ParseRequestID(n.RequestID)
	if err != nil {
		return stale
	}
	pending, err := p.Approvals.Find(ctx, id)
	if err != nil {
		return err
	}
	if !approvalDeliveryMatches(pending, group, n, p.Clock.Now()) {
		return stale
	}
	settings, err := p.Chats.Find(ctx, pending.ChatID)
	if err != nil {
		return err
	}
	if settings == nil || !settings.Active {
		return stale
	}
	available, err := approvalTargetCurrent(ctx, p.Subscriptions, *pending, *settings)
	if err != nil {
		return err
	}
	if !available {
		return stale
	}
	err = checkApprovalParties(ctx, p.Authorization, *pending, common.UserID{Value: n.UserID})
	if chat.IsAccessDenied(err) {
		return stale
	}
	return err
}

func (p *UnsubscribeConfirmationPublisher) Supports(eventType string) bool {
	return eventType == "telegram.unsubscribe-confirmation"
}

func (p *UnsubscribeConfirmationPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.UnsubscribeConfirmationNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	if err := p.checkDelivery(ctx, message.AggregateID, n); err != nil {
		return err
	}
	locale := common.LocaleFrom(n.Locale)

	fanoutKey, confirmKey := "events.unsubscribe_fanout", "events.unsubscribe_confirm"
	if n.Kind == string(chat.ApprovalDisableGame) {
		fanoutKey, confirmKey = "games.disable_fanout", "games.disable_confirm"
	}
	text := p.Texts.Get(fanoutKey, locale,
		bold(escapeHTML(n.ChatTitle)), bold(escapeHTML(n.EventName)))
	if n.Requester != "" {
		text += "\n" + italic(escapeHTML(n.Requester))
	}
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{
		button(p.Texts.Get(confirmKey, locale), "unsubok:"+n.RequestID),
		button(p.Texts.Get("events.unsubscribe_reject", locale), "unsubreject:"+n.RequestID),
	}}}

	return sendPersonalNotification(ctx, p.Client, p.Chats, p.Metrics, map[string]any{
		"chat_id": n.UserID, "text": text, "parse_mode": "HTML", "reply_markup": kb,
	})
}

// personalNotePublisher is the shared delivery half of the two opt-in
// private nudges (result recaps, poll reminders). Both compose a plain
// text message for one user's DM and both have to handle the same
// outcome: Telegram refusing to deliver, which means "stop counting on
// this person" rather than "retry forever". Only the composition differs,
// so that is all the two types below supply.
type personalNotePublisher struct {
	eventType string
	client    *Client
	chats     chat.Repository
	texts     *Texts
	metrics   AdminMetrics
	// compose renders the message and names its recipient.
	compose  func(payload string) (userID int64, text string, err error)
	keyboard func(payload string) *InlineKeyboard
}

func (p *personalNotePublisher) Supports(eventType string) bool { return eventType == p.eventType }

func (p *personalNotePublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	userID, text, err := p.compose(message.Payload)
	if err != nil {
		return err
	}
	payload := map[string]any{"chat_id": userID, "text": text, "parse_mode": "HTML"}
	if p.keyboard != nil {
		if kb := p.keyboard(message.Payload); kb != nil {
			payload["reply_markup"] = *kb
		}
	}
	return sendPersonalNotification(ctx, p.client, p.chats, p.metrics, payload)
}

func sendPersonalNotification(ctx context.Context, client *Client, chats chat.Repository, metrics AdminMetrics, payload map[string]any) error {
	err := sendToChat(ctx, client, chats, payload)
	if metrics != nil {
		result := "delivered"
		var discarded *common.DiscardedError
		switch {
		case errors.As(err, &discarded):
			result = "unreachable"
		case err != nil:
			result = "error"
		}
		metrics.RecordDMDelivery(result)
	}
	return err
}

// NewEventRecapPublisher delivers one person's own half of a tournament
// recap: where they finished, out of how many, and what they got right.
//
// The chat's recap is everyone's result and nobody's in particular; this
// is the one somebody screenshots. It rides on the same opt-in as the
// per-match recap — see common.EventRecapNotification.
func NewEventRecapPublisher(client *Client, chats chat.Repository, texts *Texts, metrics AdminMetrics) common.OutboxPublisher {
	return &personalNotePublisher{
		eventType: "telegram.event-recap-personal", client: client, chats: chats, texts: texts, metrics: metrics,
		compose: func(payload string) (int64, string, error) {
			var n common.EventRecapNotification
			if err := json.Unmarshal([]byte(payload), &n); err != nil {
				return 0, "", err
			}
			locale := common.LocaleRU
			text := texts.Get("erecap.title", locale, bold(escapeHTML(n.EventName)))
			if n.ChatTitle != "" {
				text += "\n" + italic(escapeHTML(n.ChatTitle))
			}
			text += "\n\n" + texts.Get("erecap.place", locale, bold(itoa(n.Rank)), n.Participants) +
				"\n" + texts.Get("erecap.points", locale, bold(itoa(n.Points))) +
				"\n" + texts.Get("erecap.accuracy", locale, n.ExactPredictions, n.CorrectPredictions-n.ExactPredictions, n.Predictions)
			if n.Award != "" {
				text += "\n\n" + texts.Get("erecap.award", locale, bold(texts.Get("award."+n.Award, locale)))
			}
			return n.UserID, text, nil
		},
	}
}

// NewResultRecapPublisher delivers the opt-in "here's how you did" DM
// after a match a person predicted is settled.
func NewResultRecapPublisher(client *Client, chats chat.Repository, texts *Texts, metrics AdminMetrics) common.OutboxPublisher {
	return &personalNotePublisher{
		eventType: "telegram.result-recap", client: client, chats: chats, texts: texts, metrics: metrics,
		compose: func(payload string) (int64, string, error) {
			var n common.ResultRecapNotification
			if err := json.Unmarshal([]byte(payload), &n); err != nil {
				return 0, "", err
			}
			locale := common.LocaleFrom(n.Locale)
			// The scoreline is the point of the message, so it leads; the
			// verdict line reads the same whether they scored or not, which
			// is deliberate — a recap that only arrives on a win is
			// flattery, not a record.
			text := bold(escapeHTML(n.EventName)) + "\n" +
				escapeHTML(n.FirstTeam) + " " + bold(escapeHTML(n.Score)) + " " + escapeHTML(n.SecondTeam)
			if n.ChatTitle != "" {
				text += "\n" + italic(escapeHTML(n.ChatTitle))
			}
			text += "\n\n" + texts.Get("recap.your_pick", locale, bold(escapeHTML(n.Predicted)))
			if n.Points > 0 {
				text += "\n" + texts.Get("recap.scored", locale, n.Points)
			} else {
				text += "\n" + texts.Get("recap.no_points", locale)
			}
			return n.UserID, text, nil
		},
	}
}

type pollReminderStore interface {
	PollReminderTarget(context.Context, common.PollID, common.UserID, time.Time, time.Time, time.Time) (prediction.ReminderTarget, error)
}

type pollReminderPublisher struct {
	client        *Client
	chats         chat.Repository
	texts         *Texts
	metrics       AdminMetrics
	authorization *chat.AuthorizationService
	store         pollReminderStore
	clock         common.Clock
	lead          time.Duration
}

func NewPollReminderPublisher(client *Client, chats chat.Repository, texts *Texts, metrics AdminMetrics, store pollReminderStore, clock common.Clock, lead time.Duration) common.OutboxPublisher {
	return &pollReminderPublisher{authorization: chat.NewAuthorizationService(chats, NewMembershipAdapter(client)), client: client, chats: chats, texts: texts, metrics: metrics, store: store, clock: clock, lead: lead}
}

func (p *pollReminderPublisher) Supports(eventType string) bool {
	return eventType == "telegram.poll-reminder"
}

func (p *pollReminderPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.PollReminderNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	id, err := uuid.Parse(message.AggregateID)
	if err != nil {
		return &common.DiscardedError{Reason: "poll reminder has no valid poll ID"}
	}
	claimedAt := message.OccurredAt
	if n.ClaimedAt != nil {
		claimedAt = *n.ClaimedAt
	}
	user := common.UserID{Value: n.UserID}
	if user.Value <= 0 {
		return &common.DiscardedError{Reason: "invalid reminder recipient"}
	}
	locale := common.LocaleFrom(n.Locale)
	if userLocale, err := p.chats.UserLocale(ctx, user); err != nil {
		return err
	} else if userLocale != nil {
		locale = *userLocale
	}
	target, err := p.verifiedTarget(ctx, common.PollID{Value: id}, user, claimedAt)
	if err != nil {
		return err
	}
	minutes := max(1, int(math.Round(target.ClosesAt.Sub(p.clock.Now()).Minutes())))
	link := target.Link
	text := p.texts.Get("reminder.title", locale, minutes) + "\n" +
		bold(escapeHTML(target.FirstTeam)) + " — " + bold(escapeHTML(target.SecondTeam))
	if target.ChatTitle != "" {
		text += "\n" + italic(escapeHTML(target.ChatTitle))
	}
	request := map[string]any{"chat_id": n.UserID, "text": text, "parse_mode": "HTML"}
	var rows [][]InlineButton
	if link != "" {
		rows = append(rows, []InlineButton{urlButton(p.texts.Get("reminder.vote", locale), link)})
	} else {
		request["text"] = text + "\n\n" + p.texts.Get("reminder.hint", locale)
	}
	if target.ChatID.Value < 0 {
		rows = append(rows, []InlineButton{button(p.texts.Get("day.title", locale), "pstats:reminder:"+strconv.FormatInt(target.ChatID.Value, 36))})
	}
	if len(rows) > 0 {
		request["reply_markup"] = InlineKeyboard{InlineKeyboard: rows}
	}
	return sendPersonalNotification(ctx, p.client, p.chats, p.metrics, request)
}

func (p *pollReminderPublisher) verifiedTarget(ctx context.Context, id common.PollID, user common.UserID, claimedAt time.Time) (prediction.ReminderTarget, error) {
	lookup := func() (prediction.ReminderTarget, error) {
		now := p.clock.Now()
		return p.store.PollReminderTarget(ctx, id, user, now, now.Add(p.lead), claimedAt)
	}
	var empty prediction.ReminderTarget
	expired := &common.DiscardedError{Reason: "poll reminder is no longer applicable"}
	target, err := lookup()
	if err != nil {
		return empty, err
	}
	if target.ClosesAt.IsZero() || target.ChatID.Value == 0 {
		return empty, expired
	}
	member, err := p.authorization.IsMember(ctx, target.ChatID, user)
	if err != nil {
		return empty, err
	}
	if !member {
		return empty, expired
	}
	// The participant may have voted while getChatMember was in flight.
	latest, err := lookup()
	if err != nil {
		return empty, err
	}
	if latest.ChatID != target.ChatID || !p.clock.Now().Before(latest.ClosesAt) {
		return empty, expired
	}
	return latest, nil
}

// NewTeamMatchOperatorPingPublisher delivers the one-line "a new team-match
// request needs review" ping to a configured operator (see
// app.TeamMatchService.notifyOperators) — plain text, no keyboard, since
// the operator acts via /team_matches rather than a button on the ping
// itself.
func NewTeamMatchOperatorPingPublisher(client *Client, chats chat.Repository, texts *Texts, metrics AdminMetrics) common.OutboxPublisher {
	return &personalNotePublisher{
		eventType: "telegram.team-match-operator-ping", client: client, chats: chats, texts: texts, metrics: metrics,
		compose: func(payload string) (int64, string, error) {
			var n common.TeamMatchOperatorPingNotification
			if err := json.Unmarshal([]byte(payload), &n); err != nil {
				return 0, "", err
			}
			// Root operators are an ops concern, not a per-person
			// preference — RU (this project's primary locale) rather than
			// a per-chat lookup this compose closure has no ctx for.
			names := make([]string, len(n.ExternalNames))
			for i, name := range n.ExternalNames {
				names[i] = escapeHTML(name)
			}
			var text string
			if len(names) == 1 {
				text = texts.Get("teammatch.operator_ping", common.LocaleRU, names[0])
			} else {
				text = texts.Get("teammatch.operator_ping_batch", common.LocaleRU, len(names), strings.Join(names, "\n• "))
			}
			return n.ChatID, text, nil
		},
	}
}

// NewAdminAlertPublisher delivers one operational notice to one configured
// administrator chat (see app.AdminAlerter). Like the operator ping above
// it renders in RU, this project's primary locale: these chats are an ops
// contact list, not chats with a language setting of their own.
func NewAdminAlertPublisher(client *Client, chats chat.Repository, texts *Texts, metrics AdminMetrics) common.OutboxPublisher {
	return &personalNotePublisher{
		eventType: "telegram.admin-alert", client: client, chats: chats, texts: texts, metrics: metrics,
		keyboard: func(payload string) *InlineKeyboard {
			var n common.AdminAlertNotification
			if json.Unmarshal([]byte(payload), &n) != nil || n.Kind != common.AdminAlertDeadLetters {
				return nil
			}
			return &InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(texts.Get("hub.outbox", common.LocaleRU), "hub:outbox")}}}
		},
		compose: func(payload string) (int64, string, error) {
			var n common.AdminAlertNotification
			if err := json.Unmarshal([]byte(payload), &n); err != nil {
				return 0, "", err
			}
			locale := common.LocaleRU
			var text string
			switch n.Kind {
			case common.AdminAlertChatMembership:
				locale = common.LocaleFrom(string(n.Locale))
				key := "admin.alert_chat_removed"
				if n.Joined {
					key = "admin.alert_chat_added"
				}
				text = texts.Get(key, locale, escapeHTML(n.ChatTitle), n.MembershipChatID)
			case common.AdminAlertRelease:
				text = texts.Get("admin.alert_release", locale, escapeHTML(n.Version), escapeHTML(shortCommit(n.Commit)))
			case common.AdminAlertProviderDown:
				text = texts.Get("admin.alert_provider_down", locale, escapeHTML(n.Provider), n.Failures)
				text = appendAlertDetail(text, common.FailureCategory(n.Detail))
			case common.AdminAlertProviderRecovered:
				text = texts.Get("admin.alert_provider_recovered", locale, escapeHTML(n.Provider))
			case common.AdminAlertWebhookBroken:
				text = texts.Get("admin.alert_webhook_broken", locale, n.Count)
				text = appendAlertDetail(text, common.FailureCategory(n.Detail))
			case common.AdminAlertWebhookRecovered:
				text = texts.Get("admin.alert_webhook_recovered", locale)
			case common.AdminAlertHostPressure:
				text = hostPressureText(texts, locale, n)
			case common.AdminAlertHostRecovered:
				text = texts.Get("admin.alert_host_recovered", locale, escapeHTML(n.Provider), escapeHTML(n.Detail))
			case common.AdminAlertDeadLetters:
				text = texts.Get("admin.alert_dead_letters", locale, n.Count)
				text = appendAlertDetail(text, n.Detail)
			default:
				// An unknown kind is a bug in the enqueuing side, but
				// dropping the message silently would hide it twice over.
				return 0, "", fmt.Errorf("unknown admin alert kind %q", n.Kind)
			}
			return n.ChatID, text, nil
		},
	}
}

func appendAlertDetail(text, detail string) string {
	if detail = strings.TrimSpace(detail); detail != "" {
		return text + "\n" + code(escapeHTML(truncate(detail, 200)))
	}
	return text
}

// NewSuggestionPublisher delivers one accepted idea to one administrator
// chat. Rendered in RU for the same reason the alerts above are: these are
// an ops contact list rather than chats with a language of their own.
//
// The sender is named, with their @username when they have one, because
// the useful next step for most ideas is a question back — and the text
// itself is escaped and length-capped: it is the one string in this bot
// written by a stranger.
func NewSuggestionPublisher(client *Client, chats chat.Repository, texts *Texts, metrics AdminMetrics) common.OutboxPublisher {
	return &personalNotePublisher{
		eventType: "telegram.suggestion", client: client, chats: chats, texts: texts, metrics: metrics,
		compose: func(payload string) (int64, string, error) {
			var n common.SuggestionNotification
			if err := json.Unmarshal([]byte(payload), &n); err != nil {
				return 0, "", err
			}
			locale := common.LocaleRU
			who := bold(escapeHTML(n.DisplayName))
			if n.Username != "" {
				who += " " + code("@"+escapeHTML(n.Username))
			}
			text := texts.Get("admin.suggestion", locale, who) + "\n\n" +
				escapeHTML(truncate(n.Text, 1000))
			return n.ChatID, text, nil
		},
	}
}

// NewMiniAppAccessPublisher delivers both halves of the access
// conversation: the request an operator has to decide, and the answer the
// person who asked receives. One publisher, because they are two messages
// in one exchange and splitting them would let the pair drift apart.
func NewMiniAppAccessPublisher(client *Client, chats chat.Repository, texts *Texts, metrics AdminMetrics) common.OutboxPublisher {
	return &miniAppAccessPublisher{client: client, chats: chats, texts: texts, metrics: metrics}
}

type miniAppAccessPublisher struct {
	client  *Client
	chats   chat.Repository
	texts   *Texts
	metrics AdminMetrics
}

func (p *miniAppAccessPublisher) Supports(eventType string) bool {
	return eventType == "telegram.miniapp-access-request" || eventType == "telegram.miniapp-access-decision"
}

func (p *miniAppAccessPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.MiniAppAccessNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	locale := resolveLocale(ctx, p.chats, common.ChatID{Value: n.ChatID})
	payload := map[string]any{"chat_id": n.ChatID, "parse_mode": "HTML"}

	if n.Decision {
		key := "miniapp.denied"
		if n.Granted {
			key = "miniapp.granted"
		}
		payload["text"] = p.texts.Get(key, locale)
	} else {
		who := bold(escapeHTML(n.DisplayName))
		if n.Username != "" {
			who += " " + code("@"+escapeHTML(n.Username))
		}
		payload["text"] = p.texts.Get("admin.miniapp_request", locale, who)
		// The two decisions, on the message itself: an operator should not
		// have to go looking for a screen to answer a yes/no question.
		payload["reply_markup"] = InlineKeyboard{InlineKeyboard: [][]InlineButton{{
			button(p.texts.Get("admin.miniapp_grant", locale), "miniapp:grant:"+itoa64(n.UserID)),
			button(p.texts.Get("admin.miniapp_deny", locale), "miniapp:deny:"+itoa64(n.UserID)),
		}}}
	}

	err := sendToChat(ctx, p.client, p.chats, payload)
	if p.metrics != nil {
		result := "sent"
		if err != nil {
			result = "failed"
			var discarded *common.DiscardedError
			if errors.As(err, &discarded) {
				result = "unreachable"
			}
		}
		p.metrics.RecordDMDelivery(result)
	}
	return err
}

// itoa64 renders a Telegram id for callback data.
func itoa64(v int64) string { return strconv.FormatInt(v, 10) }

// shortCommit trims a full SHA to the usual seven characters, leaving
// anything shorter (or already short) alone.
func shortCommit(commit string) string {
	if len(commit) > 7 {
		return commit[:7]
	}
	return commit
}

// TeamMatchAskPublisher delivers one crowd-review question to one helper's
// DM (the "telegram.team-match-ask" outbox event type) — see
// app.TeamMatchService.AskChatHelpers for who gets asked and how often.
// Unlike the plain personalNotePublisher deliveries above, this carries an
// inline keyboard (yes/no), so it needs its own Publish rather than reusing
// that shared type.
type TeamMatchAskPublisher struct {
	client  *Client
	chats   chat.Repository
	texts   *Texts
	metrics AdminMetrics
}

func NewTeamMatchAskPublisher(client *Client, chats chat.Repository, texts *Texts, metrics AdminMetrics) *TeamMatchAskPublisher {
	return &TeamMatchAskPublisher{client: client, chats: chats, texts: texts, metrics: metrics}
}

func (p *TeamMatchAskPublisher) Supports(eventType string) bool {
	return eventType == "telegram.team-match-ask"
}

func (p *TeamMatchAskPublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.TeamMatchAskNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	locale := common.LocaleFrom(n.Locale)
	// teammatch.ask_question already wraps both {0} and {1} in <b>...</b>
	// itself — bolding CandidateName here too would double-nest the tag.
	text := p.texts.Get("teammatch.ask_question", locale, escapeHTML(n.ExternalName), escapeHTML(n.CandidateName))
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{{
		button(p.texts.Get("teammatch.ask_yes", locale), "tmatch:ans:"+n.RequestID+":yes"),
		button(p.texts.Get("teammatch.ask_no", locale), "tmatch:ans:"+n.RequestID+":no"),
	}}}

	return sendPersonalNotification(ctx, p.client, p.chats, p.metrics, map[string]any{
		"chat_id": n.UserID, "text": text, "parse_mode": "HTML", "reply_markup": kb,
	})
}

// awardIcons pairs each nomination with a glyph, so a recap reads as a
// short awards list rather than three more lines of statistics.
var awardIcons = map[string]string{
	scoring.AwardUnderdog:  "🐴",
	scoring.AwardLoneVoice: "🗣",
	scoring.AwardStreak:    "🔥",
	scoring.AwardExact:     "🎯",
	scoring.AwardFlawless:  "💎",
	scoring.AwardSniper:    "🔭",
	scoring.AwardIronman:   "🧱",
	scoring.AwardVolume:    "⚙️",
	scoring.AwardPrecision: "💎",
	scoring.AwardReliable:  "🧭",
}

// renderEventAwards renders the nominations block, or "" when a tournament
// produced none worth showing (a very small chat, a two-match group stage).
// Each title's wording lives in the bundles under award.<kind>, and the
// value it carries is whatever that nomination is measured in.
func renderEventAwards(texts *Texts, locale common.LocaleCode, awards []common.EventAwardNotification) string {
	if len(awards) == 0 {
		return ""
	}
	lines := []string{bold(texts.Get("event.awards_title", locale))}
	for _, a := range awards {
		icon := awardIcons[a.Kind]
		if icon == "" {
			icon = "🏅"
		}
		title := texts.Get("award."+a.Kind, locale)
		value := texts.Get("award.value."+a.Kind, locale, a.Value, a.Detail)
		if a.Kind == "ironman" {
			value = texts.counted("award.value.ironman", locale, a.Value, a.Value)
		}
		lines = append(lines, fmt.Sprintf("%s %s — %s (%s)",
			icon, bold(title), code(escapeHTML(truncate(a.DisplayName, 28))), value))
	}
	return strings.Join(lines, "\n")
}

// EventEvePublisher publishes the "telegram.event-eve" outbox event type:
// the day-before nudge for a tournament a chat follows (see
// app.EventEveScheduler). Sent into the same topic the tournament's other
// messages use, with the same topic-unavailable fallback the finished
// notification applies, and with one button — the point of the message is
// that acting on it takes a single tap.
type EventEvePublisher struct {
	client *Client
	chats  chat.Repository
	texts  *Texts
}

func NewEventEvePublisher(client *Client, chats chat.Repository, texts *Texts) *EventEvePublisher {
	return &EventEvePublisher{client: client, chats: chats, texts: texts}
}

func (p *EventEvePublisher) Supports(eventType string) bool {
	return eventType == "telegram.event-eve"
}

func (p *EventEvePublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.EventEveNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	locale := resolveLocale(ctx, p.chats, common.ChatID{Value: n.ChatID})

	lines := []string{
		p.texts.Get("event.eve_title", locale, bold(escapeHTML(n.EventName))),
		"",
		p.texts.Get("event.eve_start", locale, code(escapeHTML(n.StartsAt)), n.FirstDayMatches),
	}
	for _, m := range n.Matches {
		lines = append(lines, "  "+code(escapeHTML(m.LocalTime))+" "+
			bold(escapeHTML(m.FirstTeam))+" — "+bold(escapeHTML(m.SecondTeam)))
	}
	if strings.TrimSpace(n.Champion) != "" {
		lines = append(lines, "", p.texts.Get("event.eve_champion", locale, bold(escapeHTML(truncate(n.Champion, 28)))))
	}
	variant := fnv.New32a()
	_, _ = variant.Write([]byte(n.EventID))
	lines = append(lines, "", p.texts.Get(fmt.Sprintf("event.eve_call.%d", variant.Sum32()%8), locale))
	msgPayload := map[string]any{
		"chat_id": n.ChatID, "text": strings.Join(lines, "\n"), "parse_mode": "HTML",
	}
	if n.TopicID != nil {
		msgPayload["message_thread_id"] = *n.TopicID
	}

	return sendToChat(ctx, p.client, p.chats, msgPayload)
}

// MilestonePublisher publishes the "telegram.milestone" outbox event type:
// somebody in this room has just passed a round number of exactly-right
// predictions.
//
// The message leads with the number and then says what it took — how many
// predictions, across how many tournaments, over how long. A bare "100!"
// carries no information the leaderboard doesn't already show; the effort
// behind it is the part worth reading.
type MilestonePublisher struct {
	Cards  *CardManager
	client *Client
	chats  chat.Repository
	texts  *Texts
}

func NewMilestonePublisher(client *Client, chats chat.Repository, texts *Texts) *MilestonePublisher {
	return &MilestonePublisher{client: client, chats: chats, texts: texts}
}

func (p *MilestonePublisher) Supports(eventType string) bool {
	return eventType == "telegram.milestone"
}

func (p *MilestonePublisher) Publish(ctx context.Context, message common.OutboxMessage) error {
	var n common.MilestoneNotification
	if err := json.Unmarshal([]byte(message.Payload), &n); err != nil {
		return err
	}
	locale := resolveLocale(ctx, p.chats, common.ChatID{Value: n.ChatID})
	payload := map[string]any{
		"chat_id": n.ChatID, "text": milestoneText(p.texts, locale, n), "parse_mode": "HTML",
	}
	ctx = withCard(ctx, p.Cards, common.ChatID{Value: n.ChatID}, milestoneCard(p.texts, locale, n))
	return sendToChat(ctx, p.client, p.chats, payload)
}

// milestoneText builds the congratulation, leaving out whatever isn't known
// rather than printing a zero: a first milestone has no previous stretch to
// compare against, and a chat with no recorded start has no span.
func milestoneText(texts *Texts, locale common.LocaleCode, n common.MilestoneNotification) string {
	key := "milestone.headline"
	if n.Kind == scoring.MilestoneCorrect || n.Kind == scoring.MilestoneGold {
		key += "." + n.Kind
	}
	lines := []string{texts.counted(key, locale, n.Milestone, escapeHTML(n.DisplayName), n.Milestone)}

	var facts []string
	if n.Predictions > 0 {
		facts = append(facts, texts.counted("milestone.of_predictions", locale, n.Predictions, n.Predictions, n.AccuracyPercent))
	}
	if n.Events > 0 {
		facts = append(facts, texts.counted("milestone.across_events", locale, n.Events, n.Events))
	}
	if n.Days > 0 {
		facts = append(facts, texts.counted("milestone.over_days", locale, n.Days, n.Days))
	}
	if len(facts) > 0 {
		lines = append(lines, "", strings.Join(facts, "\n"))
	}
	if n.DaysSincePrevious > 0 {
		lines = append(lines, "", texts.counted("milestone.since_previous", locale, n.DaysSincePrevious, n.DaysSincePrevious))
	}
	return strings.Join(lines, "\n")
}

func checkChatDestination(ctx context.Context, chats chat.Repository, payload map[string]any) error {
	id, _ := payload["chat_id"].(int64)
	if store, ok := chats.(interface {
		DMUnavailable(context.Context, common.UserID) (bool, error)
	}); ok && id > 0 {
		unavailable, err := store.DMUnavailable(ctx, common.UserID{Value: id})
		if err != nil {
			return err
		}
		if unavailable {
			return &common.DiscardedError{Reason: "destination user is unreachable"}
		}
	}
	if chats != nil && id < 0 {
		settings, err := chats.Find(ctx, common.ChatID{Value: id})
		if err != nil {
			return err
		}
		if settings != nil && !settings.Active {
			return &common.DiscardedError{Reason: "destination chat is inactive"}
		}
	}
	return nil
}

func retireChatDestination(ctx context.Context, chats chat.Repository, payload map[string]any, apiErr *APIError) error {
	oldID, _ := payload["chat_id"].(int64)
	if oldID > 0 && apiErr.IsUnreachableUser() {
		if chats != nil {
			if err := chats.SetDMReachable(ctx, common.UserID{Value: oldID}, false); err != nil {
				return err
			}
		}
		return &common.DiscardedError{Reason: "destination user is unreachable: " + apiErr.Error()}
	}
	if chats != nil && oldID < 0 && apiErr.isDescriptionContains("chat not found", "bot was kicked", "group chat was deleted", "bot is not a member") {
		settings, findErr := chats.Find(ctx, common.ChatID{Value: oldID})
		if findErr != nil {
			return findErr
		}
		if settings != nil {
			settings.Active = false
			if _, saveErr := chats.Save(ctx, *settings); saveErr != nil {
				return saveErr
			}
		}
		return &common.DiscardedError{Reason: apiErr.Error()}
	}
	return apiErr
}

func (p *MatchResultPublisher) limitStandings(ctx context.Context, n *common.MatchResultNotification) error {
	limit := 5
	if settings, err := deliveryChat(ctx, p.chats, common.ChatID{Value: n.ChatID}); err != nil {
		return err
	} else if settings != nil && settings.ResultLeaderboardSize != 0 {
		limit = settings.ResultLeaderboardSize
	}
	if limit > 0 && len(n.Standings) > limit {
		n.Standings = n.Standings[:limit]
	}
	return nil
}

func hostPressureText(texts *Texts, locale common.LocaleCode, n common.AdminAlertNotification) string {
	text := texts.Get("admin.alert_host_pressure", locale, escapeHTML(n.Provider), escapeHTML(n.Detail))
	if n.Provider == "load" && n.CPUStealPercent >= 10 && n.CPUStealPercent <= 100 {
		text += "\n" + texts.Get("admin.alert_cpu_steal", locale, strconv.FormatFloat(n.CPUStealPercent, 'f', 1, 64))
	}
	return text
}

// Always address the poll itself: disabling auto-pin must not leave old pins behind.
func unpinPoll(ctx context.Context, client *Client, chatID int64, messageID *int64) {
	if messageID == nil {
		return
	}
	if _, err := client.Call(ctx, "unpinChatMessage", map[string]any{
		"chat_id": chatID, "message_id": *messageID,
	}); err != nil {
		slog.Warn("could not unpin poll", "chatId", chatID, "messageId", *messageID, "error", err)
	}
}

// The group may have disabled AI while the result was queued.
func (p *MatchResultPublisher) checkResultAI(ctx context.Context, n *common.MatchResultNotification) error {
	if n.AI == nil && n.AIBenchmark == nil {
		return nil
	}
	if prefs, ok := p.chats.(common.NotifySwitchboard); ok {
		on, err := prefs.NotifyEnabled(ctx, common.ScopeChat, n.ChatID, string(common.ChatAIParticipant))
		if err != nil || on {
			return err
		}
	}
	n.AI, n.AIBenchmark = nil, nil
	return nil
}

func (p *MatchResultPublisher) addAIForecast(locale common.LocaleCode, forecast *common.AIForecast, title string, blocks []any) (string, []any) {
	if forecast == nil {
		return title, blocks
	}
	explanation := p.texts.Get("ai.forecast", locale, escapeHTML(forecast.Score), escapeHTML(aiReason(forecast, locale)))
	if forecast.Confidence != nil {
		explanation += "\n" + p.texts.Get("ai.confidence", locale, *forecast.Confidence)
	}
	details := richDetails(p.texts.Get("ai.name", locale), []any{
		richParagraph(explanation), richParagraph(escapeHTML(forecast.Model)), richParagraph(p.texts.Get("ai.result_hint", locale)),
	})
	return title + "\n\n<tg-spoiler>" + explanation + "</tg-spoiler>", append(blocks, details)
}

func (p *MatchResultPublisher) queueUnpin(ctx context.Context, n common.MatchResultNotification) error {
	if p.PinQueue != nil {
		return p.PinQueue.QueueUnpin(ctx, n.ChatID, n.ReplyToMessageID)
	}
	unpinPoll(ctx, p.client, n.ChatID, n.ReplyToMessageID)
	return nil
}

func (p *MatchResultPublisher) delivered(ctx context.Context, key string) (bool, error) {
	if p.Receipts == nil {
		return false, nil
	}
	receipt, err := p.Receipts.Delivery(ctx, key)
	return receipt != nil, err
}
func (p *MatchResultPublisher) finishResult(ctx context.Context, key string, n common.MatchResultNotification, post common.PublishedPost) error {
	if p.Receipts != nil {
		receiptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		var err error
		if store, ok := p.Receipts.(common.PublishedPostStore); ok && post.Key != "" {
			err = store.SavePostDelivery(receiptCtx, key, post)
		} else {
			err = p.Receipts.SaveDelivery(receiptCtx, key, json.RawMessage(`{}`))
		}
		if err != nil {
			return err
		}
	}
	return p.queueUnpin(ctx, n)
}
