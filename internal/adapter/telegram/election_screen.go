package telegram

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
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
	ballot, err := election.SelectedBallot(ctx, h.Elections, settings.ChatID.Value, year, raw == "" && now.Month() == time.January)
	if err != nil {
		return err
	}
	if ballot == nil {
		rows, err := h.Scoring.Leaderboard(ctx, settings.ChatID, scoring.ForYear(year))
		if err != nil {
			return err
		}
		ballot = &election.Ballot{Year: year, Candidates: election.Ranking(rows, settings.ChatID.Value, year)}
	}
	return h.renderElection(ctx, target, settings, *ballot, now)
}

func (h *UpdateHandler) electionStatus(b election.Ballot, locale common.LocaleCode, now time.Time) string {
	switch {
	case b.Finished && (b.Closed || b.PollID == ""):
		return h.Texts.Get("election.finished", locale)
	case b.VotingOpen(now):
		return h.Texts.Get("election.active", locale, b.Deadline.In(now.Location()).Format("02.01.2006 15:04 MST"))
	case b.PollID != "" || b.Closed:
		return h.Texts.Get("election.closing", locale)
	default:
		return h.Texts.Get("election.queued", locale)
	}
}

func (h *UpdateHandler) renderElection(ctx context.Context, target replyTarget, settings chat.Settings, b election.Ballot, now time.Time) error {
	locale := settings.Locale
	title := "election.preview"
	if b.Round != 0 {
		title = "election.question"
	}
	lines := []string{bold(h.Texts.Get(title, locale, b.Year)), h.Texts.Get("election.rules", locale)}
	if b.Round != 0 {
		lines = append(lines, "", h.Texts.Get("election.status", locale, b.Round, h.electionStatus(b, locale, now)))
	}
	if len(b.Candidates) < 3 && b.Round != 2 {
		lines = append(lines, "", h.Texts.Get("election.insufficient", locale, len(b.Candidates)))
		b.Round = 0
	}
	lines = append(lines, h.electionCandidateLines(settings, b.Candidates, &b)...)
	prev, current := strconv.Itoa(now.Year()-1), strconv.Itoa(now.Year())
	rows := [][]InlineButton{
		{button(prev, "cfg:year:"+prev), button(current, "cfg:year:"+current)},
		{h.backButton(locale, "cfg:notifycat:standings")},
	}
	if link := common.TelegramMessageURL(b.ChatID, &b.MessageID, b.TopicID); b.PollID != "" && link != "" {
		rows = append([][]InlineButton{{urlButton(h.Texts.Get("upcoming.poll", locale), link)}}, rows...)
	}
	if !b.Closed || !b.Finished {
		b.WinnerID = nil
	}
	if len(b.Candidates) > 0 {
		ctx = withWidget(ctx, h.Widgets, settings.ChatID, electionWidgetView(b, locale, h.Texts))
		ctx = withCard(ctx, h.Cards, settings.ChatID, electionCard(b, locale))
	}
	return h.respond(ctx, target, managedScreenContext(target, settings, strings.Join(lines, "\n")), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) electionCandidateLines(settings chat.Settings, candidates []election.Candidate, ballot *election.Ballot) []string {
	var lines []string
	for i, c := range candidates {
		if i >= 10 {
			break
		}
		accuracy := candidateAccuracy(c)
		tag := strconv.Itoa(i + 1)
		if ballot != nil && ballot.HasFinalists() {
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
