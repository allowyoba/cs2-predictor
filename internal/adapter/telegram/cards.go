package telegram

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/platform/common"
	"cs2predictor/internal/platform/matchcard"
	"github.com/google/uuid"
)

type CardLogos interface {
	FindLogo(context.Context, common.TeamID, enrichment.Source) (*enrichment.TeamLogo, error)
}
type CardManager struct {
	Files    MediaFiles
	Client   *Client
	Switches common.NotifySwitchboard
	Logos    CardLogos
	Log      *slog.Logger
}
type cardIntentKey struct{}
type cardIntent struct {
	manager *CardManager
	source  common.ChatID
	scene   matchcard.Scene
}

func withCard(ctx context.Context, m *CardManager, source common.ChatID, scene matchcard.Scene) context.Context {
	if m == nil {
		return ctx
	}
	return context.WithValue(ctx, cardIntentKey{}, &cardIntent{m, source, scene})
}
func prepareCard(ctx context.Context, method string, payload any) (json.RawMessage, bool, error) {
	intent, _ := ctx.Value(cardIntentKey{}).(*cardIntent)
	if intent == nil || (method != "sendMessage" && method != "editMessageText") {
		return nil, false, nil
	}
	fields, ok := payload.(map[string]any)
	if !ok {
		return nil, false, nil
	}
	if surface := surfaceFrom(ctx); surface != nil {
		if surface.menu == nil {
			return nil, false, nil
		}
		return intent.manager.menu(ctx, intent.source, intent.scene, fields, surface)
	}
	if method == "editMessageText" && ctx.Value(richKey{}) == nil {
		ctx = richContext(ctx, []any{richParagraph(stringValue(fields["text"]))})
	}
	return intent.manager.send(ctx, intent.source, intent.scene, fields)
}
func (m *CardManager) send(ctx context.Context, source common.ChatID, scene matchcard.Scene, payload map[string]any) (json.RawMessage, bool, error) {
	if m == nil || m.Switches == nil {
		return nil, false, nil
	}
	prefs, err := m.Switches.NotifySettings(ctx, common.ScopeChat, source.Value)
	on := common.ChatNotificationEnabled(prefs, common.ChatVisualCards)
	if err != nil || !on {
		return nil, err != nil, err
	}
	// Long lists and their image fit in one rich message without trimming the text.
	length := utf8.RuneCountInString(plainCardText(stringValue(payload["text"])))
	if ctx.Value(richKey{}) == nil && length > 1000 {
		ctx = richContext(ctx, []any{richParagraph(stringValue(payload["text"]))})
	}
	motion := common.ChatNotificationEnabled(prefs, common.ChatWidgetMotion)
	renderCtx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	media, err := matchcard.DefaultRenderer.Render(renderCtx, scene, motion)
	if err != nil && motion {
		media, err = matchcard.DefaultRenderer.Render(ctx, scene, false)
	}
	if err != nil {
		m.Log.WarnContext(ctx, "card render unavailable, using text", "error", err)
		return nil, false, nil
	}
	raw, handled, err := m.sendRendered(ctx, scene, media, payload)
	if richMethodUnavailable(err) && payload["message_id"] == nil && length > 0 && length <= 4096 {
		return m.sendWithoutRich(ctx, scene, media, payload, length)
	}
	return raw, handled, err
}

func (m *CardManager) sendWithoutRich(ctx context.Context, scene matchcard.Scene, media matchcard.Media, payload map[string]any, length int) (json.RawMessage, bool, error) {
	// The method was rejected before sending. Keep the original HTML and topic.
	plain := context.WithValue(ctx, richKey{}, nil)
	if length <= 1000 {
		if raw, handled, err := m.sendRendered(plain, scene, media, payload); handled || err != nil {
			return raw, handled, err
		}
	}
	raw, err := m.Client.Call(withoutMediaPresentation(plain), "sendMessage", payload)
	return raw, true, err
}

func withoutMediaPresentation(ctx context.Context) context.Context {
	ctx = context.WithValue(ctx, cardIntentKey{}, (*cardIntent)(nil))
	return context.WithValue(ctx, widgetIntentKey{}, (*widgetIntent)(nil))
}

func richMethodUnavailable(err error) bool {
	var api *APIError
	return errors.As(err, &api) && api.Method == "sendRichMessage" &&
		(api.ErrorCode == 404 || api.ErrorCode == 400 && api.isDescriptionContains("method not found", "rich messages are not supported"))
}

func (m *CardManager) sendRendered(ctx context.Context, scene matchcard.Scene, media matchcard.Media, payload map[string]any) (json.RawMessage, bool, error) {
	raw, handled, err := m.sendMedia(ctx, media, stringValue(payload["text"]), payload)
	if err != nil || handled || media.MIME != "image/gif" {
		return raw, handled, err
	}
	still, err := matchcard.DefaultRenderer.Render(ctx, scene, false)
	if err != nil {
		return nil, false, nil
	}
	return m.sendMedia(ctx, still, stringValue(payload["text"]), payload)
}
func richCardBlocks(ctx context.Context, field, file string) []any {
	rich, _ := ctx.Value(richKey{}).(map[string]any)
	blocks, _ := rich["blocks"].([]any)
	if len(blocks) == 0 {
		return nil
	}
	if file == "" {
		file = "attach://card_media"
	}
	block := map[string]any{"type": field, field: map[string]any{"type": field, "media": file}}
	return append([]any{block}, blocks...)
}

func (m *CardManager) sendMedia(ctx context.Context, media matchcard.Media, caption string, payload map[string]any) (json.RawMessage, bool, error) {
	method, field := "sendPhoto", "photo"
	if media.MIME == "image/gif" {
		method, field = "sendAnimation", "animation"
	}
	callCtx := ctx
	key, file := m.mediaFile(ctx, media, field)
	var value any = inputFile{Name: media.Filename, Data: media.Data}
	if file != "" {
		value = file
	}
	fields := map[string]any{"chat_id": payload["chat_id"], field: value, "caption": caption, "parse_mode": "HTML"}
	if blocks := richCardBlocks(ctx, field, file); len(blocks) > 0 {
		fields = map[string]any{"chat_id": payload["chat_id"], "rich_message": map[string]any{"blocks": blocks}}
		if file == "" {
			fields["card_media"] = value
		}
		method = "sendRichMessage"
		if messageID, edit := payload["message_id"]; edit {
			method = "editMessageText"
			fields["message_id"] = messageID
			callCtx = richContext(ctx, blocks)
		}
	}
	if payload["message_id"] != nil && method != "editMessageText" {
		return nil, false, nil
	}
	copyCardContext(fields, payload)
	raw, err := m.Client.Call(withoutMediaPresentation(callCtx), method, fields)
	if err != nil {
		var api *APIError
		if errors.As(err, &api) && mediaRefused(api) {
			if file != "" {
				if m.Files != nil {
					_ = m.Files.SaveMediaFile(ctx, key, m.botID(), field, "")
				}
				return m.sendMedia(context.WithValue(ctx, skipMediaCache{}, true), media, caption, payload)
			}
			return nil, false, nil
		}
	}
	if err == nil {
		m.rememberMedia(ctx, key, field, raw)
	}
	return raw, true, err
}
func stringValue(value any) string { s, _ := value.(string); return s }
func (m *CardManager) logo(ctx context.Context, id string) matchcard.Logo {
	if m == nil || m.Logos == nil {
		return matchcard.Logo{}
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return matchcard.Logo{}
	}
	for _, source := range []enrichment.Source{"PANDASCORE", enrichment.SourceHLTV} {
		cached, err := m.Logos.FindLogo(ctx, common.TeamID{Value: parsed}, source)
		if err != nil || cached == nil {
			continue
		}
		logo := matchcard.DecodeLogo(cached.Bytes, cached.IsLight)
		if logo.Image != nil {
			return logo
		}
	}
	return matchcard.Logo{}
}
func matchResultCard(ctx context.Context, m *CardManager, n common.MatchResultNotification, locale common.LocaleCode) matchcard.Scene {
	s := matchcard.Scene{Kind: "result", Header: n.EventName + " · " + n.Game, First: n.FirstTeam, Second: n.SecondTeam, Score: n.Score, Series: n.Format, English: locale.Language() == "en"}
	if m != nil {
		s.FirstLogo = m.logo(ctx, n.FirstSide.TeamID)
		s.SecondLogo = m.logo(ctx, n.SecondSide.TeamID)
		s.LogoVersion = s.FirstLogo.Key + ":" + s.SecondLogo.Key
	}
	left, right, ok := strings.Cut(strings.Replace(n.Score, "-", ":", 1), ":")
	if ok {
		a, e1 := strconv.Atoi(strings.TrimSpace(left))
		b, e2 := strconv.Atoi(strings.TrimSpace(right))
		if e1 == nil && e2 == nil && a >= 0 && b >= 0 {
			return s.WithScore(competition.MatchScore{First: a, Second: b})
		}
	}
	return s
}

func ballotFooter(b election.Ballot, english bool) string {
	if b.WinnerID != nil {
		return ""
	}
	leaders, ok := finalElectionLeaders(b)
	if !ok {
		return ""
	}
	if len(leaders) == 0 {
		return ternary(english, "No votes · No award", "Нет голосов · Без награды")
	}
	if b.Round == 1 {
		return ternary(english, "Tie · Runoff to follow", "Ничья · Будет второй тур")
	}
	return ternary(english, "Tie · No award", "Ничья · Без награды")
}

func electionCard(b election.Ballot, locale common.LocaleCode) matchcard.Scene {
	english := locale.Language() == "en"
	s := matchcard.Scene{Kind: "finalists", Year: b.Year, English: english, Header: fmt.Sprintf("Игрок года · %d", b.Year), Footer: "Финалисты чата"}
	if english {
		s.Header = fmt.Sprintf("Player of the year · %d", b.Year)
		s.Footer = "Chat finalists"
	}
	if b.Round == 0 {
		s.Footer = "Предварительный отбор"
		if english {
			s.Footer = "Preliminary ranking"
		}
	}
	if footer := ballotFooter(b, english); footer != "" {
		s.Kind, s.Footer = "ballot", footer
	}
	for i, c := range b.Candidates[:min(3, len(b.Candidates))] {
		row := matchcard.Entry{Name: c.Name, Points: c.Points, Correct: c.Correct, Predictions: c.Predictions, Exact: c.Exact}
		if b.Round == 0 {
			row.Rank = i + 1
		}
		if s.Kind == "ballot" {
			row.Votes = b.Counts[i]
		}
		s.Entries = append(s.Entries, row)
	}
	if b.WinnerID != nil {
		for _, c := range b.Candidates {
			if c.UserID == *b.WinnerID {
				s.Kind = "award"
				s.First = c.Name
				break
			}
		}
		if s.Kind == "award" {
			s.Header = "Достижение получено"
			s.Footer = "Игрок года"
			s.Detail = "Выбор участников чата"
			if english {
				s.Header = "Achievement unlocked"
				s.Footer = "Player of the year"
				s.Detail = "Chosen by the chat"
			}
		}
	}
	return s
}

func prepareMediaPresentation(ctx context.Context, method string, payload any) (json.RawMessage, bool, error) {
	// An explicit widget choice takes precedence over the default photo.
	if method == "sendMessage" {
		if raw, handled, err := prepareWidget(ctx, method, payload); handled || err != nil {
			return raw, handled, err
		}
	}
	if raw, handled, err := prepareCard(ctx, method, payload); handled || err != nil {
		return raw, handled, err
	}
	if method == "editMessageText" && ctx.Value(cardIntentKey{}) == nil {
		return prepareWidget(ctx, method, payload)
	}
	return nil, false, nil
}

func (m *CardManager) menu(ctx context.Context, source common.ChatID, scene matchcard.Scene, payload map[string]any, surface *presentation) (json.RawMessage, bool, error) {
	if m.Switches == nil {
		return nil, false, nil
	}
	prefs, err := m.Switches.NotifySettings(ctx, common.ScopeChat, source.Value)
	on := common.ChatNotificationEnabled(prefs, common.ChatVisualCards)
	if err != nil || !on {
		return nil, err != nil, err
	}
	media, err := matchcard.DefaultRenderer.Render(ctx, scene, false)
	if err != nil {
		return nil, false, nil
	}
	fields := make(map[string]any, len(payload)+3)
	for key, value := range payload {
		fields[key] = value
	}
	if scene.Kind == "record" {
		fields["record_card"] = true
	}
	fields["image"] = "data:image/png;base64," + base64.StdEncoding.EncodeToString(media.Data)
	fields["chat_context"] = source.Value
	motion := common.ChatNotificationEnabled(prefs, common.ChatWidgetMotion)
	if motion {
		if animation, err := matchcard.DefaultRenderer.Render(ctx, scene, true); err == nil {
			fields["animation"] = "data:image/gif;base64," + base64.StdEncoding.EncodeToString(animation.Data)
		}
	}
	raw, err := json.Marshal(fields)
	if err != nil {
		return nil, true, err
	}
	surface.menu.Messages = append(surface.menu.Messages, raw)
	return json.RawMessage(`{"message_id":-1}`), true, nil
}

var cardTags = regexp.MustCompile(`<[^>]*>`)

func plainCardText(text string) string {
	return strings.TrimSpace(html.UnescapeString(cardTags.ReplaceAllString(text, "")))
}

// Existing media cannot switch to a long rich message on correction.
func boundedHTMLCaption(text string) string {
	const limit = 1024
	plain := plainCardText(text)
	if utf8.RuneCountInString(plain) <= limit {
		return text
	}
	before, rest, spoiler := strings.Cut(text, "<tg-spoiler>")
	visible := plainCardText(before)
	left := limit - utf8.RuneCountInString(visible) - 2
	if !spoiler || left <= 0 {
		return escapeHTML(truncate(visible, limit-1)) + "…"
	}
	// Keep all remaining content hidden if truncation crosses a spoiler.
	return escapeHTML(visible) + "\n<tg-spoiler>" + escapeHTML(truncate(plainCardText(rest), left)) + "…</tg-spoiler>"
}

func copyCardContext(fields, payload map[string]any) {
	for _, key := range []string{"message_thread_id", "reply_parameters", "reply_markup", "disable_notification", "protect_content"} {
		if value, ok := payload[key]; ok && value != nil {
			fields[key] = value
		}
	}
}
