package telegram

import (
	"fmt"
	"strings"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func eventTable(settings *chat.Settings, n *common.EventFinishedNotification, layout *resultBoardLayout) chat.EventTableMode {
	if settings == nil || !settings.EventTableMode.Valid() {
		return chat.EventTableDefault
	}
	mode := settings.EventTableMode
	if mode == chat.EventTableDefault {
		return mode
	}
	if layout.format == scoring.MajorFinalCompact {
		layout.format = scoring.MajorFinalFull
	}
	if mode == chat.EventTableFull {
		return mode
	}
	if _, err := uuid.Parse(n.EventID); err != nil {
		// Legacy payloads cannot link to the complete board.
		return chat.EventTableFull
	}
	limit := 5
	if mode == chat.EventTableCompact {
		limit = 3
	}
	n.Standings = n.Standings[:min(limit, len(n.Standings))]
	n.FinalStandings = n.FinalStandings[:min(limit, len(n.FinalStandings))]
	n.OddsStandings = n.OddsStandings[:min(limit, len(n.OddsStandings))]
	return mode
}

func (p *EventFinishedPublisher) compactSummary(n common.EventFinishedNotification, locale common.LocaleCode, layout resultBoardLayout, oddsOnly bool) string {
	sections := []string{p.texts.Get("event.finished", locale, escapeHTML(n.EventName))}
	boards := eventResultBoards(n, p.texts, locale, oddsOnly)
	if !n.MajorFinal && len(boards) == 1 && !oddsOnly {
		boards[0].label = ""
	}
	if len(n.OddsStandings) > 0 {
		boards = append(boards, majorResultBoard{label: p.texts.Get("odds.title", locale), rows: n.OddsStandings})
	}
	for _, board := range boards {
		var lines []string
		for _, row := range board.rows {
			lines = append(lines, fmt.Sprintf("%d. %s · %d", row.Rank, escapeHTML(truncate(row.DisplayName, 28)), row.Points))
		}
		if len(lines) == 0 {
			continue
		}
		body := strings.Join(lines, "\n")
		if layout.hidden(board) {
			label := board.label
			if label == "" {
				label = p.texts.Get("stats.all", locale)
			}
			body = collapsedResultText(label, body)
		} else if board.label != "" {
			body = bold(board.label) + "\n" + body
		}
		sections = append(sections, body)
	}
	return strings.Join(sections, "\n\n")
}

func (p *EventFinishedPublisher) eventTablePayload(n common.EventFinishedNotification, locale common.LocaleCode, mode chat.EventTableMode, text string) map[string]any {
	payload := map[string]any{"chat_id": n.ChatID, "text": text, "parse_mode": "HTML"}
	if n.TopicID != nil {
		payload["message_thread_id"] = *n.TopicID
	}
	if mode == chat.EventTableTopFive || mode == chat.EventTableCompact {
		payload["reply_markup"] = InlineKeyboard{InlineKeyboard: [][]InlineButton{{button(p.texts.Get("stats.all", locale), "stats:notif:event:"+n.EventID)}}}
	}
	return payload
}
