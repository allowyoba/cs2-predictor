package telegram

import (
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type richKey struct{}

func richContext(ctx context.Context, blocks []any) context.Context {
	return context.WithValue(ctx, richKey{}, map[string]any{"blocks": blocks})
}
func richParagraph(text string) any {
	return map[string]any{"type": "paragraph", "text": richHTML(text)}
}
func richDetails(title string, blocks []any) any {
	return map[string]any{"type": "details", "summary": stripHTML(title), "blocks": blocks}
}
func richTable(headers []string, rows [][]string) any {
	cells := make([][]map[string]any, 0, len(rows)+1)
	for i, row := range append([][]string{headers}, rows...) {
		line := make([]map[string]any, 0, len(row))
		for j, text := range row {
			align := "right"
			if j == 1 {
				align = "left"
			}
			cell := map[string]any{"text": text, "align": align, "valign": "middle"}
			if i == 0 {
				cell["is_header"] = true
			}
			line = append(line, cell)
		}
		cells = append(cells, line)
	}
	return map[string]any{"type": "table", "cells": cells, "is_striped": true, "is_compact": true}
}
func standingHeaders(texts *Texts, locale common.LocaleCode) []string {
	return []string{"#", texts.Get("rich.participant", locale), texts.Get("rich.points", locale), "🎯 / ✅ / ❌"}
}
func notificationTable(texts *Texts, locale common.LocaleCode, standings []common.StandingNotification, benchmark ...*common.AIComparison) any {
	rows := make([][]string, 0, len(standings))
	insertAI := len(benchmark) > 0 && benchmark[0] != nil
	ai := (*common.AIComparison)(nil)
	if insertAI {
		ai = benchmark[0]
	}
	aiInserted := false
	for _, s := range standings {
		if insertAI && !aiInserted && ai.Points > s.Points {
			rows = append(rows, []string{"—", texts.Get("ai.name", locale), strconv.Itoa(ai.Points), tableBreakdown(ai.Exact, ai.Correct, ai.Predictions)})
			aiInserted = true
		}
		points := resultPoints(s.Points, s.PointsDelta)
		rows = append(rows, []string{strings.TrimSpace(strconv.Itoa(s.Rank) + " " + movementIndicator(s.Rank, s.PreviousRank, texts, locale)), strings.TrimSpace(s.Medal + " " + s.DisplayName), points, tableBreakdown(s.ExactPredictions, s.CorrectPredictions, s.Predictions)})
	}
	if insertAI && !aiInserted {
		rows = append(rows, []string{"—", texts.Get("ai.name", locale), strconv.Itoa(ai.Points), tableBreakdown(ai.Exact, ai.Correct, ai.Predictions)})
	}
	return richTable(standingHeaders(texts, locale), rows)
}
func leaderboardTable(texts *Texts, locale common.LocaleCode, standings []scoring.UserStanding, viewer ...common.UserID) any {
	rows := make([][]string, 0, len(standings))
	comparisons := make([]*common.AIComparison, 0, len(standings))
	for _, s := range standings {
		comparisons = append(comparisons, s.AI)
		name := s.DisplayName
		if len(viewer) > 0 && s.UserID == viewer[0] {
			name += " · 👤"
		}
		if medals := medalSummary(s); medals != "" {
			name += " · " + medals
		}
		rows = append(rows, []string{strings.TrimSpace(strconv.Itoa(s.Rank) + " " + standingMovement(s)), name, strconv.Itoa(s.Points), tableBreakdown(s.ExactPredictions, s.CorrectPredictions, s.Predictions) + fmt.Sprintf(" · %d%%", s.AccuracyPercent())})
	}
	return aiStandingTable(texts, locale, standingHeaders(texts, locale), rows, comparisons)
}
func digestTable(texts *Texts, locale common.LocaleCode, standings []common.DigestStanding) any {
	rows := make([][]string, 0, len(standings))
	for _, s := range standings {
		rows = append(rows, []string{strconv.Itoa(s.Rank), s.DisplayName, strconv.Itoa(s.Points), strconv.Itoa(s.Accuracy) + "%"})
	}
	return richTable([]string{"#", texts.Get("rich.participant", locale), texts.Get("rich.points", locale), texts.Get("rich.accuracy", locale)}, rows)
}

func richMethodUnavailable(method string, err error) bool {
	var api *APIError
	if !errors.As(err, &api) {
		return false
	}
	switch method {
	case "sendMessage":
		return api.Method == "sendRichMessage" && (api.ErrorCode == 404 ||
			api.ErrorCode == 400 && api.isDescriptionContains("method not found", "rich messages are not supported"))
	case "editMessageText":
		return api.Method == method && api.ErrorCode == 400 && api.isDescriptionContains("rich messages are not supported")
	}
	return false
}

// A failed rich edit must never turn into a new message.
func canUseTextOnly(ctx context.Context, method string, payload any, err error) bool {
	if surfaceFrom(ctx) != nil || !richMethodUnavailable(method, err) {
		return false
	}
	intent, _ := ctx.Value(cardIntentKey{}).(*cardIntent)
	if ctx.Value(richKey{}) == nil && intent == nil {
		return false
	}
	fields, ok := payload.(map[string]any)
	if !ok || fields["rich_message"] != nil || fields["ephemeral_message_parameters"] != nil {
		return false
	}
	text := stringValue(fields["text"])
	if fields["parse_mode"] == "HTML" {
		text = plainCardText(text)
	}
	return text != "" && utf8.RuneCountInString(text) <= 4096
}

func prepareRich(ctx context.Context, method string, payload any) (string, any) {
	rich := ctx.Value(richKey{})
	if rich == nil {
		return method, payload
	}
	if method != "sendMessage" && method != "editMessageText" {
		return method, payload
	}
	original, ok := payload.(map[string]any)
	if !ok {
		return method, payload
	}
	m := make(map[string]any, len(original))
	for k, v := range original {
		if k != "text" && k != "parse_mode" && k != "link_preview_options" {
			m[k] = v
		}
	}
	m["rich_message"] = rich
	if method == "sendMessage" {
		method = "sendRichMessage"
	}
	return method, m
}

// Convert our small HTML vocabulary without discarding crests or emphasis.
func richHTML(text string) any {
	decoder := xml.NewDecoder(strings.NewReader("<root>" + text + "</root>"))
	decoder.Strict = false
	_, err := decoder.Token()
	if err != nil {
		return stripHTML(text)
	}
	return richHTMLChildren(decoder)
}
func richHTMLChildren(decoder *xml.Decoder) []any {
	var parts []any
	for {
		token, err := decoder.Token()
		if err != nil {
			return parts
		}
		switch value := token.(type) {
		case xml.CharData:
			parts = append(parts, string(value))
		case xml.EndElement:
			return parts
		case xml.StartElement:
			child := richHTMLChildren(decoder)
			if formatted := richElement(value, child); formatted != nil {
				parts = append(parts, formatted)
			} else {
				parts = append(parts, child...)
			}
		}
	}
}

var richInlineKinds = map[string]string{
	"b": "bold", "strong": "bold", "i": "italic", "em": "italic", "code": "code",
	"s": "strikethrough", "strike": "strikethrough", "del": "strikethrough", "u": "underline", "ins": "underline", "tg-spoiler": "spoiler",
}

func richElement(el xml.StartElement, child []any) any {
	if kind := richInlineKinds[el.Name.Local]; kind != "" {
		return map[string]any{"type": kind, "text": child}
	}
	attr := func(name string) string {
		for _, a := range el.Attr {
			if a.Name.Local == name {
				return a.Value
			}
		}
		return ""
	}
	switch el.Name.Local {
	case "tg-emoji":
		if id := attr("emoji-id"); id != "" {
			return map[string]any{"type": "custom_emoji", "custom_emoji_id": id, "alternative_text": richPlain(child)}
		}
	case "a":
		if href := attr("href"); strings.HasPrefix(href, "https://") || strings.HasPrefix(href, "http://") || strings.HasPrefix(href, "tg://") {
			return map[string]any{"type": "url", "url": href, "text": child}
		}
	case "tg-time":
		if stamp, err := strconv.ParseInt(attr("unix"), 10, 64); err == nil && attr("format") != "" {
			return map[string]any{"type": "date_time", "unix_time": stamp, "date_time_format": attr("format"), "text": child}
		}
	}
	return nil
}

func richPlain(parts []any) string {
	var b strings.Builder
	for _, p := range parts {
		if s, ok := p.(string); ok {
			b.WriteString(s)
		}
	}
	return b.String()
}

func resultPoints(points, delta int) string {
	if delta == 0 {
		return strconv.Itoa(points)
	}
	return fmt.Sprintf("%d (%+d)", points, delta)
}

func tableBreakdown(exact, correct, total int) string {
	return fmt.Sprintf("%d / %d / %d", exact, correct-exact, total-correct)
}

func aiDifference(c *common.AIComparison) string {
	if c == nil || c.Common == 0 {
		return "—"
	}
	return fmt.Sprintf("%+d · %d", c.Delta, c.Common)
}
func aiStandingTable(texts *Texts, locale common.LocaleCode, headers []string, rows [][]string, comparisons []*common.AIComparison, column ...string) any {
	var summary *common.AIComparison
	for _, c := range comparisons {
		if c != nil {
			summary = c
			break
		}
	}
	if summary == nil {
		return richTable(headers, rows)
	}
	label := texts.Get("ai.column", locale)
	if len(column) > 0 {
		label = column[0]
	}
	headers = append(headers, label)
	for i := range rows {
		rows[i] = append(rows[i], aiDifference(comparisons[i]))
	}
	virtual := make([]string, len(headers))
	for i := range virtual {
		virtual[i] = "—"
	}
	virtual[1] = texts.Get("ai.name", locale)
	virtual[len(virtual)-3] = strconv.Itoa(summary.Points)
	virtual[len(virtual)-2] = tableBreakdown(summary.Exact, summary.Correct, summary.Predictions)
	rows = append(rows, virtual)
	return richTable(headers, rows)
}
