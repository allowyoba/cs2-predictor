package telegram

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"github.com/google/uuid"
)

type majorResultBoard struct {
	label string
	rows  []common.StandingNotification
	final bool
}

func majorMatchBoards(texts *Texts, locale common.LocaleCode, n common.MatchResultNotification) []majorResultBoard {
	return majorBoards(texts, locale, n.Standings, n.FinalStandings)
}

func majorBoards(texts *Texts, locale common.LocaleCode, all, final []common.StandingNotification) []majorResultBoard {
	boards := make([]majorResultBoard, 0, 2)
	if len(final) > 0 {
		boards = append(boards, majorResultBoard{texts.Get("major.final", locale), final, true})
	}
	return append(boards, majorResultBoard{texts.Get("major.all", locale), all, false})
}

func majorLayout(ctx context.Context, repository any, chatID int64, rawEventID string) (scoring.MajorFinalLayout, error) {
	store, ok := repository.(scoring.MajorFinalFormatStore)
	id, err := uuid.Parse(rawEventID)
	if !ok || err != nil {
		return scoring.MajorFinalCompact, nil
	}
	return store.MajorFinalLayout(ctx, common.ChatID{Value: chatID}, common.EventID{Value: id})
}

type resultBoardLayout struct {
	format     scoring.MajorFinalLayout
	visibility chat.ResultListVisibility
	hasFinal   bool
}

func (l resultBoardLayout) hidden(board majorResultBoard) bool {
	return l.visibility == chat.ResultListsHidden ||
		(!board.final && (l.visibility == chat.ResultListsMajorFinalOpen || (l.format == scoring.MajorFinalFocus && l.hasFinal)))
}

func (l resultBoardLayout) compact(board majorResultBoard) bool {
	return l.format == scoring.MajorFinalCompact &&
		(l.visibility != chat.ResultListsMajorFinalOpen || !board.final)
}

func majorBoardsText(texts *Texts, locale common.LocaleCode, boards []majorResultBoard, layout resultBoardLayout) string {
	var sections []string
	for _, board := range boards {
		if layout.hidden(board) && len(board.rows) > 0 {
			sections = append(sections, collapsedResultText(board.label, standingLines(board.rows)))
			continue
		}
		rows := board.rows
		if layout.compact(board) {
			rows = rows[:min(3, len(rows))]
		}
		body := texts.Get("stats.empty", locale)
		if len(rows) > 0 {
			body = resultStandingsText(common.MatchResultNotification{Standings: rows[:min(3, len(rows))]}, texts, locale, false)
			if len(rows) > 3 {
				body += "\n" + standingLines(rows[3:])
			}
		}
		sections = append(sections, bold(board.label)+"\n"+body)
	}
	for _, board := range boards {
		if !layout.hidden(board) && layout.compact(board) && len(board.rows) > 3 {
			sections = append(sections, collapsedResultText(board.label+" · "+texts.Get("major.more", locale), standingLines(board.rows[3:])))
		}
	}
	return strings.Join(sections, "\n\n")
}

func standingLines(rows []common.StandingNotification) string {
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		lines = append(lines, fmt.Sprintf("%d. %s — %s", row.Rank, escapeHTML(truncate(row.DisplayName, 24)), resultPoints(row.Points, row.PointsDelta)))
	}
	return strings.Join(lines, "\n")
}

func collapsedResultText(title, body string) string {
	return bold(title) + "\n<blockquote expandable><tg-spoiler>" + body + "</tg-spoiler></blockquote>"
}

func appendMajorRichBoards(blocks []any, boards []majorResultBoard, texts *Texts, locale common.LocaleCode, layout resultBoardLayout) []any {
	for _, board := range boards {
		if layout.hidden(board) && len(board.rows) > 0 {
			blocks = append(blocks, richDetails(board.label, majorTables(texts, locale, board.rows)))
			continue
		}
		blocks = append(blocks, richParagraph(bold(board.label)))
		if !layout.compact(board) || len(board.rows) <= 3 {
			blocks = append(blocks, majorTables(texts, locale, board.rows)...)
			continue
		}
		blocks = append(blocks, notificationTable(texts, locale, board.rows[:3]))
		blocks = append(blocks, richDetails(texts.Get("major.more", locale), majorTables(texts, locale, board.rows[3:])))
	}
	return blocks
}

func majorTables(texts *Texts, locale common.LocaleCode, rows []common.StandingNotification) []any {
	if len(rows) == 0 {
		return []any{richParagraph(texts.Get("stats.empty", locale))}
	}
	blocks := make([]any, 0, (len(rows)+39)/40)
	for page := range slices.Chunk(rows, 40) {
		blocks = append(blocks, notificationTable(texts, locale, page))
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

func eventResultBoards(n common.EventFinishedNotification, texts *Texts, locale common.LocaleCode, oddsOnly bool) []majorResultBoard {
	boards := majorBoards(texts, locale, n.Standings, n.FinalStandings)
	if oddsOnly {
		boards[len(boards)-1].label = texts.Get("odds.title", locale)
	}
	return boards
}

func configuredListVisibility(settings *chat.Settings, splitMajor bool) chat.ResultListVisibility {
	if settings == nil || (!splitMajor && settings.ResultListVisibility == chat.ResultListsMajorFinalOpen) {
		return chat.ResultListsOpen
	}
	return settings.ResultListVisibility
}
