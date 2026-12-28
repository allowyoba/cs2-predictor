package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/google/uuid"
	"strconv"
	"strings"
	"time"
)

type oddsContestStore interface {
	FindPoll(context.Context, common.PollID) (*prediction.Poll, error)
	SaveOddsVote(context.Context, common.ChatID, prediction.Vote) error
}

// OddsNoticePublisher sends a single companion card; later prices never overwrite a frozen quote.
type OddsNoticePublisher struct {
	Market interface {
		PendingMarketNotice(context.Context, common.PollID, time.Time) (*prediction.OddsSnapshot, error)
		MarkMarketPreview(context.Context, common.PollID, int64) error
	}
	Catalog competition.Catalog
	Client  *Client
	Chats   chat.Repository
	Polls   interface {
		FindPoll(context.Context, common.PollID) (*prediction.Poll, error)
	}
	Store interface {
		OddsNoticeState(context.Context, common.PollID) (string, *int64, error)
		MarkOddsNotice(context.Context, common.PollID, int64) error
	}
	Texts *Texts
	Clock common.Clock
}

func (p *OddsNoticePublisher) Supports(kind string) bool { return kind == "telegram.poll-odds" }
func (p *OddsNoticePublisher) Publish(ctx context.Context, event common.OutboxMessage) error {
	var n prediction.OddsNotice
	if err := json.Unmarshal([]byte(event.Payload), &n); err != nil {
		return err
	}
	id, err := uuid.Parse(n.PollID)
	if err != nil {
		return err
	}
	pid := common.PollID{Value: id}
	poll, err := p.Polls.FindPoll(ctx, pid)
	if err != nil {
		return err
	}
	if !noticePollOpen(poll, n.ChatID, p.Clock.Now()) {
		return &common.DiscardedError{Reason: "odds poll no longer open"}
	}
	if n.Market {
		return p.marketNotice(ctx, *poll)
	}
	_, sent, err := p.Store.OddsNoticeState(ctx, pid)
	if err != nil {
		return err
	}
	if sent != nil {
		return nil
	}
	enabled, err := p.noticeEnabled(ctx, *poll)
	if err != nil || !enabled {
		return err
	}
	return p.deliverNotice(ctx, *poll, p.Store.MarkOddsNotice)
}

func (p *OddsNoticePublisher) marketNotice(ctx context.Context, poll prediction.Poll) error {
	prefs, ok := p.Chats.(common.NotifySwitchboard)
	if !ok || p.Market == nil {
		return nil
	}
	switches, err := prefs.NotifySettings(ctx, common.ScopeChat, poll.ChatID.Value)
	if err != nil || !switches[string(common.ChatMarketOdds)] || !switches[string(common.ChatMarketLate)] {
		return err
	}
	q, err := p.Market.PendingMarketNotice(ctx, poll.ID, p.Clock.Now())
	if err != nil || q == nil || q.IsInternal() || q.ObservedAt.IsZero() || !q.ObservedAt.Before(poll.ClosesAt) {
		return err
	}
	for _, o := range poll.Options {
		if q.Prices[o.Score.String()] <= 100 {
			return nil
		}
	}
	poll.Odds = q
	poll.OddsMode = prediction.OddsInfo
	return p.deliverNotice(ctx, poll, p.Market.MarkMarketPreview)
}

func (p *OddsNoticePublisher) deliverNotice(ctx context.Context, poll prediction.Poll, mark func(context.Context, common.PollID, int64) error) error {
	payload, err := p.payload(ctx, poll)
	if err != nil {
		return err
	}
	raw, err := p.Client.Call(ctx, "sendMessage", payload)
	if err != nil {
		return retireOddsNotice(ctx, p.Chats, payload, err)
	}
	var response struct {
		MessageID int64 `json:"message_id"`
	}
	if err = json.Unmarshal(raw, &response); err != nil {
		return err
	}
	if response.MessageID <= 0 {
		return fmt.Errorf("odds notice has no message ID")
	}
	return mark(ctx, poll.ID, response.MessageID)
}
func noticePollOpen(poll *prediction.Poll, chatID int64, now time.Time) bool {
	return poll != nil && poll.ChatID.Value == chatID && poll.TelegramMessageID != nil &&
		poll.Status == prediction.PollOpen && now.Before(poll.ClosesAt)
}

func (p *OddsNoticePublisher) noticeEnabled(ctx context.Context, poll prediction.Poll) (bool, error) {
	kind := common.ChatOddsMissing
	if poll.Odds != nil {
		if poll.OddsMode != prediction.OddsInfo {
			return true, nil
		}
		kind = common.ChatOddsInfo
	}
	prefs, ok := p.Chats.(common.NotifySwitchboard)
	if !ok {
		return false, nil
	}
	return prefs.NotifyEnabled(ctx, common.ScopeChat, poll.ChatID.Value, string(kind))
}

func (p *OddsNoticePublisher) payload(ctx context.Context, poll prediction.Poll) (map[string]any, error) {
	locale := resolveLocale(ctx, p.Chats, poll.ChatID)
	key := "odds.notice." + string(poll.OddsMode)
	text := p.Texts.Get(key, locale)
	if poll.Odds == nil {
		text = p.Texts.Get("odds.notice.missing", locale)
	} else {
		parts := []string{}
		for _, o := range poll.Options {
			parts = append(parts, escapeHTML(poll.Odds.Label(o.Score)))
		}
		text += "\n\n" + strings.Join(parts, " · ") + "\n" + oddsSourceLabel(p.Texts, locale, poll.Odds)
		if !poll.Odds.ObservedAt.IsZero() {
			text += "\n" + p.Texts.Get("odds.asof", locale, poll.Odds.ObservedAt.UTC().Format("02.01 15:04 UTC"))
		}
	}
	kb := InlineKeyboard{InlineKeyboard: [][]InlineButton{}}
	if poll.OddsMode == prediction.OddsSeparate && poll.Odds != nil {
		kb.InlineKeyboard = append(kb.InlineKeyboard, []InlineButton{button(p.Texts.Get("odds.play", locale), "odds:play:"+poll.ID.Value.String())})
	}
	if link := common.TelegramMessageURL(poll.ChatID.Value, poll.TelegramMessageID, poll.TopicID); link != "" {
		kb.InlineKeyboard = append(kb.InlineKeyboard, []InlineButton{{Text: p.Texts.Get("odds.open_poll", locale), URL: &link}})
	}
	payload := map[string]any{"chat_id": poll.ChatID.Value, "text": text, "parse_mode": "HTML", "reply_markup": kb, "link_preview_options": map[string]any{"is_disabled": true}}
	if poll.TopicID != nil {
		payload["message_thread_id"] = *poll.TopicID
	}
	if p.Catalog != nil {
		m, err := p.Catalog.FindMatch(ctx, poll.MatchID)
		if err != nil {
			return nil, err
		}
		if !prediction.OddsPollMatches(poll, m, p.Clock.Now()) {
			return nil, &common.DiscardedError{Reason: "odds match changed"}
		}
		payload["text"] = "<b>" + escapeHTML(m.FirstTeam.Name) + " — " + escapeHTML(m.SecondTeam.Name) + "</b>\n\n" + stringValue(payload["text"])
	}
	if err := quietOddsNotice(ctx, p.Chats, poll.ChatID, p.Clock.Now(), payload); err != nil {
		return nil, err
	}
	return payload, nil
}

func retireOddsNotice(ctx context.Context, chats chat.Repository, payload map[string]any, err error) error {
	return (&PollMessagePublisher{Chats: chats}).sendError(ctx, payload, err)
}

func (h *UpdateHandler) oddsContest(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings, data string) (bool, error) {
	store, ok := h.Odds.(oddsContestStore)
	if !ok || h.Authorization == nil {
		return false, chat.ErrAccessDenied
	}
	member, err := h.Authorization.IsMember(ctx, settings.ChatID, common.UserID{Value: cb.From.ID})
	if err != nil {
		return false, err
	}
	if !member {
		return false, chat.ErrAccessDenied
	}
	parts := strings.Split(data, ":")
	if len(parts) < 3 {
		return false, newValidationError("invalid contest")
	}
	id, err := uuid.Parse(parts[2])
	if err != nil {
		return false, newValidationError("invalid poll")
	}
	poll, err := store.FindPoll(ctx, common.PollID{Value: id})
	if err != nil {
		return false, err
	}
	if !oddsContestOpen(poll, settings.ChatID, h.Clock.Now()) {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("odds.contest_closed", settings.Locale))
	}
	if parts[1] == "vote" {
		return h.saveOddsContestChoice(ctx, cb, settings, *poll, parts, store)
	}

	rows := [][]InlineButton{}
	for _, o := range poll.Options {
		rows = append(rows, []InlineButton{button(poll.Odds.Label(o.Score), fmt.Sprintf("odds:vote:%s:%d", id.String(), o.Index))})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "menu:stats")})
	text, err := h.oddsContestText(ctx, *poll, settings)
	if errors.Is(err, prediction.ErrOddsContestClosed) {
		return true, h.toast(ctx, cb.ID, h.Texts.Get("odds.contest_closed", settings.Locale))
	}
	if err != nil {
		return false, err
	}
	return false, h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) saveOddsContestChoice(ctx context.Context, cb *CallbackQuery, settings chat.Settings, poll prediction.Poll, parts []string, store oddsContestStore) (bool, error) {
	if len(parts) != 4 {
		return false, newValidationError("invalid choice")
	}
	option, err := strconv.Atoi(parts[3])
	if err != nil || option < 0 || option >= len(poll.Options) {
		return false, newValidationError("invalid choice")
	}
	at := cb.receivedAt
	if at.IsZero() {
		at = h.Clock.Now()
	}
	name := cb.From.DisplayName()
	vote := prediction.Vote{PollID: poll.ID, UserID: common.UserID{Value: cb.From.ID}, OptionIndex: option, VotedAt: at, DisplayName: name, Username: cb.From.Username}
	if err := store.SaveOddsVote(ctx, settings.ChatID, vote); err != nil {
		if errors.Is(err, prediction.ErrOddsVoteSuperseded) {
			return true, h.toast(ctx, cb.ID, h.Texts.Get("odds.vote_superseded", settings.Locale))
		}
		if !errors.Is(err, prediction.ErrOddsContestClosed) {
			return false, err
		}
		return true, h.toast(ctx, cb.ID, h.Texts.Get("odds.contest_closed", settings.Locale))
	}
	return true, h.toast(ctx, cb.ID, h.Texts.Get("odds.vote_saved", settings.Locale, poll.Odds.Label(poll.Options[option].Score)))
}

func oddsContestOpen(p *prediction.Poll, chat common.ChatID, now time.Time) bool {
	return p != nil && p.ChatID == chat && p.OddsMode == prediction.OddsSeparate && p.Odds != nil && p.Status == prediction.PollOpen && now.Before(p.ClosesAt)
}

func (h *UpdateHandler) oddsContests(ctx context.Context, cb *CallbackQuery, target replyTarget, settings chat.Settings) (bool, error) {
	store, ok := h.Odds.(interface {
		ActiveOddsContests(context.Context, common.ChatID) ([]prediction.Poll, error)
	})
	if !ok || h.Authorization == nil {
		return false, chat.ErrAccessDenied
	}
	member, err := h.Authorization.IsMember(ctx, settings.ChatID, common.UserID{Value: cb.From.ID})
	if err != nil {
		return false, err
	}
	if !member {
		return false, chat.ErrAccessDenied
	}
	polls, err := store.ActiveOddsContests(ctx, settings.ChatID)
	if err != nil {
		return false, err
	}
	rows := [][]InlineButton{}
	for _, p := range polls {
		m, err := h.Catalog.FindMatch(ctx, p.MatchID)
		if err != nil {
			return false, err
		}
		if m == nil || !m.ParticipantsKnown() {
			continue
		}
		rows = append(rows, []InlineButton{button(truncate(m.FirstTeam.Name+" — "+m.SecondTeam.Name, 45), "odds:play:"+p.ID.Value.String())})
	}
	rows = append(rows, []InlineButton{h.backButton(settings.Locale, "menu:stats")})
	text := h.Texts.Get("odds.contests", settings.Locale)
	if len(polls) == 0 {
		text += "\n\n" + h.Texts.Get("stats.empty", settings.Locale)
	}
	return false, h.respond(ctx, target, managedScreenContext(target, settings, text), &InlineKeyboard{InlineKeyboard: rows})
}

func quietOddsNotice(ctx context.Context, chats chat.Repository, id common.ChatID, now time.Time, payload map[string]any) error {
	settings, err := chats.Find(ctx, id)
	if err != nil {
		return err
	}
	if settings == nil {
		return nil
	}
	if !settings.Active {
		return &common.DiscardedError{Reason: "odds destination inactive"}
	}
	if _, quiet := settings.QuietUntil(now); quiet {
		payload["disable_notification"] = true
	}
	return nil
}

func (h *UpdateHandler) personalOddsContests(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode) error {
	store, ok := h.Odds.(interface {
		ActiveOddsContestsAll(context.Context) ([]prediction.Poll, error)
	})
	if !ok || h.Authorization == nil {
		return chat.ErrAccessDenied
	}
	polls, err := store.ActiveOddsContestsAll(ctx)
	if err != nil {
		return err
	}
	titles, err := h.oddsMemberChats(ctx, polls, user)
	if err != nil {
		return err
	}
	rows := [][]InlineButton{}
	for _, p := range polls {
		title, member := titles[p.ChatID]
		if !member {
			continue
		}
		m, err := h.Catalog.FindMatch(ctx, p.MatchID)
		if err != nil {
			return err
		}
		if !prediction.OddsPollMatches(p, m, h.Clock.Now()) {
			continue
		}
		callback := chatScope(p.ChatID).prefix() + "odds:play:" + p.ID.Value.String()
		rows = append(rows, []InlineButton{button(truncate(title+" · "+m.FirstTeam.Name+" — "+m.SecondTeam.Name, 45), callback)})
		if len(rows) >= 30 {
			break
		}
	}
	text := h.Texts.Get("odds.contests", locale)
	if len(rows) == 0 {
		text += "\n\n" + h.Texts.Get("stats.empty", locale)
	}
	rows = append(rows, []InlineButton{h.backButton(locale, "pstats:menu")})
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}
func (h *UpdateHandler) oddsMemberChats(ctx context.Context, polls []prediction.Poll, user common.UserID) (map[common.ChatID]string, error) {
	titles := map[common.ChatID]string{}
	checked := map[common.ChatID]bool{}
	for _, p := range polls {
		if checked[p.ChatID] {
			continue
		}
		checked[p.ChatID] = true
		member, err := h.Authorization.IsMember(ctx, p.ChatID, user)
		if err != nil {
			return nil, err
		}
		if !member {
			continue
		}
		settings, err := h.Chats.Find(ctx, p.ChatID)
		if err != nil {
			return nil, err
		}
		if settings != nil && settings.Active {
			titles[p.ChatID] = settings.Title
		}
	}
	return titles, nil
}
func (h *UpdateHandler) oddsContestText(ctx context.Context, p prediction.Poll, settings chat.Settings) (string, error) {
	m, err := h.Catalog.FindMatch(ctx, p.MatchID)
	if err != nil {
		return "", err
	}
	if !prediction.OddsPollMatches(p, m, h.Clock.Now()) {
		return "", prediction.ErrOddsContestClosed
	}
	if !p.Odds.Matches(m.Format) {
		return "", prediction.ErrOddsContestClosed
	}
	title := "<b>" + escapeHTML(m.FirstTeam.Name) + " — " + escapeHTML(m.SecondTeam.Name) + "</b>"
	return title + "\n" + p.ClosesAt.In(chat.ZoneOrDefault(settings.Timezone)).Format("02.01 · 15:04 MST") + "\n\n" + h.Texts.Get("odds.contest_rules", settings.Locale), nil
}
