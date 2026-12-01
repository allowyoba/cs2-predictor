package telegram

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
	"github.com/google/uuid"
)

type majorResultBoard struct {
	label string
	rows  []common.StandingNotification
}

func majorMatchBoards(texts *Texts, locale common.LocaleCode, n common.MatchResultNotification) []majorResultBoard {
	return majorBoards(texts, locale, n.Standings, n.FinalStandings)
}

func majorBoards(texts *Texts, locale common.LocaleCode, all, final []common.StandingNotification) []majorResultBoard {
	boards := make([]majorResultBoard, 0, 2)
	if len(final) > 0 {
		boards = append(boards, majorResultBoard{texts.Get("major.final", locale), final})
	}
	return append(boards, majorResultBoard{texts.Get("major.all", locale), all})
}

func majorFullLists(ctx context.Context, repository any, chatID int64, rawEventID string) (bool, error) {
	store, ok := repository.(scoring.MajorFinalFormatStore)
	id, err := uuid.Parse(rawEventID)
	if !ok || err != nil {
		return false, nil
	}
	return store.MajorFinalFullLists(ctx, common.ChatID{Value: chatID}, common.EventID{Value: id})
}

func majorBoardPreview(texts *Texts, locale common.LocaleCode, boards []majorResultBoard, full bool) string {
	var sections []string
	for _, board := range boards {
		rows := board.rows
		if !full {
			rows = rows[:min(3, len(rows))]
		}
		body := texts.Get("stats.empty", locale)
		if len(rows) > 0 {
			body = resultStandingsText(common.MatchResultNotification{Standings: rows[:min(3, len(rows))]}, texts, locale, false)
			for _, row := range rows[min(3, len(rows)):] {
				body += fmt.Sprintf("\n%d. %s — %d (%+d)", row.Rank, escapeHTML(truncate(row.DisplayName, 24)), row.Points, row.PointsDelta)
			}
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

func appendMajorRichBoards(blocks []any, boards []majorResultBoard, texts *Texts, locale common.LocaleCode, full bool) []any {
	for _, board := range boards {
		top := min(3, len(board.rows))
		blocks = append(blocks, richParagraph(bold(board.label)))
		if top == 0 {
			blocks = append(blocks, richParagraph(texts.Get("stats.empty", locale)))
			continue
		}
		if full {
			for rows := range slices.Chunk(board.rows, 40) {
				blocks = append(blocks, notificationTable(texts, locale, rows))
			}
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

func majorEventRecapBoards(blocks []any, n common.EventFinishedNotification, texts *Texts, locale common.LocaleCode, oddsOnly, full bool) []any {
	if len(n.FinalStandings) == 0 {
		return appendRankingBlock(texts, locale, blocks, n.Standings, oddsOnly)
	}
	if oddsOnly {
		blocks = appendMajorRichBoards(blocks, []majorResultBoard{{texts.Get("major.final", locale), n.FinalStandings}}, texts, locale, full)
		return appendRankingBlock(texts, locale, blocks, n.Standings, true)
	}
	return appendMajorRichBoards(blocks, majorBoards(texts, locale, n.Standings, n.FinalStandings), texts, locale, full)
}
