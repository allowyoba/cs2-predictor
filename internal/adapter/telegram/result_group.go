package telegram

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

const maxGroupedScores = 6

func useResultGroup(n common.MatchResultNotification, post common.PublishedPost, mode chat.NotificationMode) bool {
	if post.Line != nil {
		return post.Bucket != ""
	}
	if post.MessageID != 0 || post.Key == "" || n.Corrected || n.MajorFinal || n.AI != nil {
		return false
	}
	_, err := uuid.Parse(n.EventID)
	return err == nil && mode.Grouped()
}

func resultBucket(n common.MatchResultNotification, settings chat.Settings, at time.Time) string {
	local := at.In(chat.ZoneOrDefault(settings.Timezone))
	if settings.NotificationMode == chat.NotifyMinimal {
		return "day:" + n.EventID + ":" + settings.Timezone + ":" + local.Format("20060102")
	}
	return "hour:" + n.EventID + ":" + settings.Timezone + ":" + local.Format("2006010215-0700")
}

func (p *MatchResultPublisher) sendGroupedResult(ctx context.Context, store common.ResultGroupStore, message common.OutboxMessage, settings chat.Settings, n common.MatchResultNotification, post *common.PublishedPost) error {
	at := message.OccurredAt.In(chat.ZoneOrDefault(settings.Timezone))
	minimal := settings.NotificationMode == chat.NotifyMinimal
	if post.Line != nil {
		at, minimal = post.Line.Time, post.Line.Minimal
	} else {
		post.Bucket = resultBucket(n, settings, at)
	}
	group, err := store.ResultGroup(ctx, *post)
	if err != nil {
		return err
	}
	post.Line = &common.ResultLine{Time: at, First: n.FirstTeam, Second: n.SecondTeam, Score: n.Score, Format: n.Format, Corrected: n.Corrected, Minimal: minimal}
	entries, err := groupScores(post, group)
	if err != nil {
		return err
	}
	payload, blocks, scene := p.groupedScoreMessage(n, settings.Locale, entries)
	ctx = withCard(ctx, p.Cards, settings.ChatID, scene)
	if !settings.ResultPlainText {
		ctx = richContext(ctx, blocks)
	}
	post.Replaces = post.MessageID
	return publishPost(ctx, p.client, p.chats, payload, post)
}

func groupScores(post *common.PublishedPost, group []common.PublishedPost) ([]common.PublishedPost, error) {
	if post.MessageID == 0 && len(group) >= maxGroupedScores {
		group = nil
	}
	seen := false
	entries := make([]common.PublishedPost, 0, len(group)+1)
	for _, other := range group {
		if other.Line == nil || other.ChatID != post.ChatID || other.TopicID != post.TopicID || other.Bucket != post.Bucket ||
			other.MessageID <= 0 || post.MessageID != 0 && post.MessageID != other.MessageID {
			return nil, errors.New("mismatched result group")
		}
		post.MessageID, post.Media = other.MessageID, other.Media
		if other.Key == post.Key {
			seen = true
			continue
		}
		entries = append(entries, other)
	}
	if post.Line.Corrected && !seen {
		return nil, errors.New("correction missing its result group")
	}
	entries = append(entries, *post)
	slices.SortFunc(entries, func(a, b common.PublishedPost) int {
		if order := a.Line.Time.Compare(b.Line.Time); order != 0 {
			return order
		}
		return strings.Compare(a.Key, b.Key)
	})
	return entries, nil
}

func (p *MatchResultPublisher) groupedScoreMessage(n common.MatchResultNotification, locale common.LocaleCode, entries []common.PublishedPost) (map[string]any, []any, matchcard.Scene) {
	first := entries[0].Line
	day := first.Time.Format("02.01.2006")
	if !first.Minimal {
		day = first.Time.Format("02.01.2006 · 15:00")
	}
	title := p.texts.Get("result.group", locale, day)
	header := bold(escapeHTML(n.EventName)) + "\n" + title
	scene := matchcard.Scene{Kind: "scores", Header: title, Footer: n.EventName, English: locale.Language() == "en"}
	lines := []string{header}
	blocks := []any{richParagraph(header)}
	for _, item := range entries {
		r := item.Line
		line := fmt.Sprintf("%s %s %s", escapeHTML(truncate(r.First, 28)), bold(escapeHTML(r.Score)), escapeHTML(truncate(r.Second, 28)))
		if !r.Minimal {
			line = code(r.Time.Format("15:04")) + " · " + line + " · " + escapeHTML(r.Format)
		}
		if r.Corrected {
			line += " · " + p.texts.Get("result.group_corrected", locale)
		}
		lines = append(lines, line)
		blocks = append(blocks, richParagraph(line))
		scene.Scores = append(scene.Scores, matchcard.ScoreRow{First: r.First, Second: r.Second, Score: r.Score, Corrected: r.Corrected})
	}
	buttons := []InlineButton{button(p.texts.Get("stats.all", locale), "stats:notif:event:"+n.EventID)}
	if link := personalEventStatsURL(p.botUsername, n.ChatID, n.EventID); link != "" {
		buttons = append(buttons, urlButton(p.texts.Get("stats.mine", locale), link))
	}
	payload := map[string]any{"chat_id": n.ChatID, "text": strings.Join(lines, "\n"), "parse_mode": "HTML", "reply_markup": InlineKeyboard{InlineKeyboard: [][]InlineButton{buttons}}}
	if n.TopicID != nil {
		payload["message_thread_id"] = *n.TopicID
	}
	return payload, blocks, scene
}

func (p *MatchResultPublisher) detailedResult(locale common.LocaleCode, n common.MatchResultNotification, blocks []any, payload map[string]any) []any {
	details := []string{}
	if s := n.Summary; s != nil {
		details = append(details, p.texts.Get("result.vote_summary", locale, s.Votes, s.Correct, s.Exact))
	}
	for _, line := range n.MapScores {
		details = append(details, escapeHTML(line))
	}
	if len(details) == 0 {
		return blocks
	}
	payload["text"] = stringValue(payload["text"]) + "\n\n" + strings.Join(details, "\n")
	for _, line := range details {
		blocks = append(blocks, richParagraph(line))
	}
	return blocks
}
