package telegram

import (
	"fmt"
	"strings"

	"cs2predictor/internal/platform/common"
)

type majorResultBoard struct {
	label string
	rows  []common.StandingNotification
}

func majorMatchBoards(texts *Texts, locale common.LocaleCode, n common.MatchResultNotification) []majorResultBoard {
	boards := []majorResultBoard{{texts.Get("major.all", locale), n.Standings}}
	if len(n.FinalStandings) > 0 {
		boards = append(boards, majorResultBoard{texts.Get("major.final", locale), n.FinalStandings})
	}
	return boards
}

func majorBoardPreview(texts *Texts, locale common.LocaleCode, boards []majorResultBoard) string {
	var sections []string
	for _, board := range boards {
		top := board.rows[:min(3, len(board.rows))]
		body := texts.Get("stats.empty", locale)
		if len(top) > 0 {
			body = resultStandingsText(common.MatchResultNotification{Standings: top}, texts, locale, false)
		}
		sections = append(sections, bold(board.label)+"\n"+body)
	}
	return strings.Join(sections, "\n\n")
}

func appendMajorTextDetails(text string, boards []majorResultBoard, texts *Texts, locale common.LocaleCode) string {
	for _, board := range boards {
		if len(board.rows) <= 3 {
			continue
		}
		prefix := "\n\n<b>" + board.label + " · " + texts.Get("major.more", locale) + "</b>\n"
		var rows []string
		for _, row := range board.rows[3:] {
			rows = append(rows, fmt.Sprintf("%d. %s — %d", row.Rank, escapeHTML(truncate(row.DisplayName, 24)), row.Points))
		}
		// Collapsed Telegram quotes can show their first lines.
		details := prefix + "<blockquote expandable><tg-spoiler>" + strings.Join(rows, "\n") + "</tg-spoiler></blockquote>"
		if len(text)+len(details) <= 4096 {
			text += details
		}
	}
	return text
}

func appendMajorRichBoards(blocks []any, boards []majorResultBoard, texts *Texts, locale common.LocaleCode) []any {
	for _, board := range boards {
		top := min(3, len(board.rows))
		blocks = append(blocks, richParagraph(bold(board.label)))
		if top == 0 {
			blocks = append(blocks, richParagraph(texts.Get("stats.empty", locale)))
			continue
		}
		blocks = append(blocks, notificationTable(texts, locale, board.rows[:top]))
		if rest := board.rows[top:]; len(rest) > 0 {
			blocks = append(blocks, richDetails(texts.Get("major.more", locale), []any{notificationTable(texts, locale, rest)}))
		}
	}
	return blocks
}

func finalMVPText(texts *Texts, locale common.LocaleCode, winners []common.StandingNotification) string {
	if len(winners) == 0 {
		return ""
	}
	names := make([]string, 0, len(winners))
	for _, winner := range winners {
		names = append(names, escapeHTML(truncate(winner.DisplayName, 28)))
	}
	return fmt.Sprintf("%s · %s", bold(texts.Get("major.mvp", locale)), strings.Join(names, ", "))
}

func appendMajorEventRecap(blocks []any, n common.EventFinishedNotification, texts *Texts, locale common.LocaleCode) []any {
	if len(n.FinalStandings) > 0 {
		blocks = appendMajorRichBoards(blocks, []majorResultBoard{{label: texts.Get("major.final", locale), rows: n.FinalStandings}}, texts, locale)
	}
	if mvp := finalMVPText(texts, locale, n.FinalMVPs); mvp != "" {
		blocks = append(blocks, richParagraph(mvp))
	}
	return blocks
}
