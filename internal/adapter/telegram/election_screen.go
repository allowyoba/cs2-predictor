package telegram

import (
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/domain/scoring"
	"fmt"
	"strconv"
	"strings"
)

func (h *UpdateHandler) electionView(ctx context.Context, target replyTarget, settings chat.Settings, raw string) error {
	now := h.Clock.Now().In(chat.ZoneOrDefault(settings.Timezone))
	year := now.Year()
	if raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil || n < 2000 || n > now.Year() {
			return newValidationError("invalid election year")
		}
		year = n
	}
	lines := []string{bold(h.Texts.Get("election.preview", settings.Locale, year)), h.Texts.Get("election.rules", settings.Locale)}
	ballot, err := h.currentElection(ctx, settings.ChatID.Value, year)
	if err != nil {
		return err
	}
	var candidates []election.Candidate
	if ballot != nil {
		candidates = ballot.Candidates
		status := h.Texts.Get("election.queued", settings.Locale)
		if ballot.Finished {
			status = h.Texts.Get("election.finished", settings.Locale)
		} else if ballot.PollID != "" {
			status = h.Texts.Get("election.active", settings.Locale, ballot.Deadline.In(chat.ZoneOrDefault(settings.Timezone)).Format("02.01.2006 15:04 MST"))
		}
		lines = append(lines, "", h.Texts.Get("election.status", settings.Locale, ballot.Round, status))
	} else {
		rows, err := h.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForYear(year))
		if err != nil {
			return err
		}
		candidates = election.Ranking(rows, settings.ChatID.Value, year)
	}
	if len(candidates) < 3 && (ballot == nil || ballot.Round == 1) {
		lines = append(lines, "", h.Texts.Get("election.insufficient", settings.Locale, len(candidates)))
	}
	lines = append(lines, h.electionCandidateLines(settings, candidates, ballot)...)
	rows := [][]InlineButton{{button(strconv.Itoa(now.Year()-1), "settings:year:"+strconv.Itoa(now.Year()-1)), button(strconv.Itoa(now.Year()), "settings:year:"+strconv.Itoa(now.Year()))}, {h.backButton(settings.Locale, "settings:notifycat:standings")}}
	view := electionWidgetView(election.Ballot{Year: year, Candidates: candidates}, settings.Locale, h.Texts)
	ctx = withWidget(ctx, h.Widgets, settings.ChatID, view)
	sceneBallot := election.Ballot{Year: year, Candidates: candidates}
	if ballot != nil {
		sceneBallot = *ballot
	}
	if len(candidates) > 0 {
		ctx = withCard(ctx, h.Cards, settings.ChatID, electionCard(sceneBallot, settings.Locale))
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, strings.Join(lines, "\n")), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) currentElection(ctx context.Context, chatID int64, year int) (*election.Ballot, error) {
	if h.Elections == nil {
		return nil, nil
	}
	ballot, err := h.Elections.Find(ctx, chatID, year, 2)
	if err != nil || ballot != nil {
		return ballot, err
	}
	return h.Elections.Find(ctx, chatID, year, 1)
}
func (h *UpdateHandler) electionCandidateLines(settings chat.Settings, candidates []election.Candidate, ballot *election.Ballot) []string {
	var lines []string
	for i, c := range candidates {
		if i >= 10 {
			break
		}
		accuracy := 0
		if c.Predictions > 0 {
			accuracy = c.Correct * 100 / c.Predictions
		}
		tag := strconv.Itoa(i + 1)
		if ballot != nil && ballot.Round > 0 {
			tag = fmt.Sprintf("%c", 'A'+i)
		}
		line := fmt.Sprintf("%s. %s · %.1f/100", tag, h.Texts.Get("election.candidate", settings.Locale, escapeHTML(truncate(c.Name, 60)), c.Points, accuracy, c.Exact, c.Podiums), c.Score)
		if ballot != nil && ballot.Closed && i < len(ballot.Counts) {
			line += fmt.Sprintf(" · %d 🗳", ballot.Counts[i])
		}
		lines = append(lines, line)
	}
	return lines
}
