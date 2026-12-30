package telegram

import (
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"encoding/base64"
	"encoding/binary"
	"github.com/google/uuid"
	"strconv"
	"strings"
)

type eventDetail struct {
	event                   common.EventID
	subject                 common.UserID
	picker                  bool
	page, boardPage, source int
	origin                  byte
}

func eventDetailFromBoard(id common.EventID, page int, back string) eventDetail {
	d := eventDetail{event: id, boardPage: page, origin: 'l'}
	if strings.HasPrefix(back, "rank:events:") {
		d.source = parseBrowsePage(back, "rank:events:")
	} else if strings.HasPrefix(back, "tour:m:") || strings.HasPrefix(back, "tour:v:") {
		d.origin = back[5]
		if parts := strings.Split(back, ":"); len(parts) == 4 {
			n, _ := strconv.ParseUint(parts[3], 36, 16)
			d.source = int(n)
		}
	}
	return d
}

func (d eventDetail) back() string {
	back := "rank:events:" + strconv.Itoa(d.source)
	if d.origin != 'l' {
		back = tournamentDetailsRoute(d.event, d.origin == 'm', d.source)
	}
	return eventBoardRoute(d.event, d.boardPage, back)
}

// A 31-byte payload leaves room for the group scope in Telegram callbacks.
type detailPayload struct {
	Event               uuid.UUID
	Subject             int64
	Page, Board, Source uint16
	Flags               byte
}

func detailPage(n int) uint16 {
	if n < 0 || n > 65535 {
		return 0
	}
	return uint16(n)
}

func (d eventDetail) token() string {
	data := detailPayload{
		Event: d.event.Value, Subject: d.subject.Value,
		Page: detailPage(d.page), Board: detailPage(d.boardPage), Source: detailPage(d.source),
		Flags: d.origin,
	}
	if d.picker {
		data.Flags |= 128
	}
	var raw [31]byte
	if _, err := binary.Encode(raw[:], binary.BigEndian, data); err != nil {
		return ""
	}
	return base64.RawURLEncoding.EncodeToString(raw[:])
}

func parseEventDetail(token string) (eventDetail, bool) {
	raw, err := base64.RawURLEncoding.Strict().DecodeString(token)
	var data detailPayload
	if err != nil || len(raw) != binary.Size(data) {
		return eventDetail{}, false
	}
	if _, err := binary.Decode(raw, binary.BigEndian, &data); err != nil {
		return eventDetail{}, false
	}
	d := eventDetail{
		event: common.EventID{Value: data.Event}, subject: common.UserID{Value: data.Subject},
		page: int(data.Page), boardPage: int(data.Board), source: int(data.Source),
		origin: data.Flags & 127, picker: data.Flags&128 != 0,
	}
	return d, d.event.Value != uuid.Nil && (d.origin == 'l' || d.origin == 'v' || d.origin == 'm') && (!d.picker || d.subject.Value == 0)
}

func (d eventDetail) route(page int) string {
	d.page = page
	return "rank:b" + d.token()
}

func (h *UpdateHandler) eventDetailButtons(s chat.Settings, d eventDetail, private bool) []InlineButton {
	if !private && h.BotUsername == "" {
		return nil
	}
	var row []InlineButton
	for _, key := range []string{"evbets.mine_button", "evbets.pick_button"} {
		d.picker = key == "evbets.pick_button"
		label := h.Texts.Get(key, s.Locale)
		if private {
			row = append(row, button(label, d.route(0)))
		} else {
			row = append(row, urlButton(label+" ↗", "https://t.me/"+h.BotUsername+"?start=eb_"+strconv.FormatInt(s.ChatID.Value, 36)+"_"+d.token()))
		}
	}
	return row
}

func (h *UpdateHandler) openEventDetail(ctx context.Context, target replyTarget, user common.UserID, locale common.LocaleCode, payload string) error {
	group, token, ok := strings.Cut(strings.TrimPrefix(payload, "eb_"), "_")
	id, err := strconv.ParseInt(group, 36, 64)
	d, valid := parseEventDetail(token)
	if !ok || err != nil || !valid || d.subject.Value != 0 {
		return h.unavailableGroup(ctx, target, locale)
	}
	s, err := h.readableGroup(ctx, common.ChatID{Value: id}, user)
	if err != nil {
		return err
	}
	if s == nil {
		return h.unavailableGroup(ctx, target, locale)
	}
	s.Locale = locale
	return h.eventDetailView(withCallbackScope(ctx, chatScope(s.ChatID)), target, *s, user, d)
}

func routeEventDetail(h *UpdateHandler, ctx context.Context, cb *CallbackQuery, target replyTarget, s chat.Settings, data string) (bool, error) {
	d, ok := parseEventDetail(strings.TrimPrefix(data, "rank:b"))
	if !ok || cb.Message == nil || cb.Message.Chat.Type != "private" || cb.From.ID != cb.Message.Chat.ID {
		return false, chat.ErrAccessDenied
	}
	return false, h.eventDetailView(ctx, target, s, common.UserID{Value: cb.From.ID}, d)
}

func (h *UpdateHandler) eventDetailView(ctx context.Context, target replyTarget, s chat.Settings, user common.UserID, d eventDetail) error {
	if d.picker {
		return h.renderEventParticipantPicker(ctx, target, s, d)
	}
	if d.subject.Value == 0 {
		return h.renderEventBets(ctx, target, s, d, user, "", user, d.back())
	}
	standings, err := h.Scoring.Leaderboard(ctx, s.ChatID, scoring.ForEvent(d.event))
	if err != nil {
		return err
	}
	picker := d
	picker.subject = common.UserID{}
	picker.picker = true
	for i, row := range standings {
		if row.UserID == d.subject {
			return h.renderEventBets(ctx, target, s, d, d.subject, row.DisplayName, user, picker.route(i/eventParticipantPickerPageSize))
		}
	}
	return h.refuse(ctx, target, s.Locale, picker.route(0))
}
