package telegram

import (
	"context"
	"fmt"
	"strings"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

// The achievements shelf in somebody's own cabinet: the milestones they have
// passed, and how far the next one is.
//
// Counted across every chat, unlike the congratulation itself. A milestone
// announced in a room is that room's moment; the shelf is the person's, and
// splitting their own record by which group they happened to be predicting
// in would make it smaller than what they actually did.

// achievementsView renders the shelf.
func (h *UpdateHandler) achievementsView(ctx context.Context, target replyTarget, userID common.UserID, locale common.LocaleCode) error {
	back := "d:profile"
	kb := &InlineKeyboard{InlineKeyboard: [][]InlineButton{{h.backButton(locale, back)}}}
	if h.Milestones == nil {
		return h.respond(ctx, target, h.Texts.Get("achievements.empty", locale), kb)
	}

	total, err := h.Milestones.UserExactTotal(ctx, userID)
	if err != nil {
		return err
	}
	reached, err := h.Milestones.UserMilestones(ctx, userID)
	if err != nil {
		return err
	}

	lines := []string{bold(h.Texts.Get("achievements.title", locale))}
	finalAwards, err := h.eventAchievementLines(ctx, userID, locale)
	if err != nil {
		return err
	}
	lines = append(lines, finalAwards...)
	if personal, ok := h.Scoring.(scoring.PersonalRepository); ok {
		stats, err := personal.UserStats(ctx, userID, scoring.AllTime())
		if err != nil {
			return err
		}
		if stats != nil {
			lines = append(lines, "", h.Texts.Get("achievements.correct_total", locale, stats.CorrectPredictions))
			if medals := medalSummary(*stats); medals != "" {
				lines = append(lines, "", h.Texts.Get("achievements.medals", locale), medals)
			}
			for _, goal := range []struct {
				roundKey, firstKey string
				count, first       int
			}{
				{"achievements.round.correct", "achievements.first.correct", stats.CorrectPredictions, 1000},
				{"achievements.round.gold", "achievements.first.gold", stats.GoldMedals, 10},
			} {
				reached := scoring.RoundMilestone(0, goal.count, goal.first)
				if reached > 0 {
					lines = append(lines, h.Texts.Get(goal.roundKey, locale, reached))
				} else {
					lines = append(lines, h.Texts.Get(goal.firstKey, locale, goal.first-goal.count))
				}
			}
		}
	}
	lines = append(lines, "", h.Texts.Get("achievements.exact_total", locale, total))
	if next, ok := scoring.NextMilestone(total); ok {
		lines = append(lines, h.Texts.Get("achievements.next", locale, next, next-total))
	} else {
		lines = append(lines, h.Texts.Get("achievements.complete", locale))
	}
	if total == 0 {
		// The ladder alone doesn't say why it starts at ten, and a shelf
		// somebody has just opened for the first time is exactly where that
		// belongs.
		lines = append(lines, "", h.Texts.Get("achievements.empty", locale))
	}
	lines = append(lines, "", milestoneLadder(h.Texts, locale, total, reached))
	return h.respond(ctx, target, strings.Join(lines, "\n"), kb)
}

// milestoneLadder shows earned exact-score badges and the next goal.
func milestoneLadder(texts *Texts, locale common.LocaleCode, total int, reached []scoring.MilestoneRecord) string {
	earnedAt := map[int]time.Time{}
	for _, record := range reached {
		// The first time a milestone was reached anywhere is the one worth
		// dating: passing the same number again in a second chat is the same
		// achievement, not a new one.
		key := record.Milestone
		if existing, seen := earnedAt[key]; !seen || record.ReachedAt.Before(existing) {
			earnedAt[key] = record.ReachedAt
		}
	}
	var rungs []string
	next, _ := scoring.NextMilestone(total)
	for _, milestone := range scoring.ExactMilestones {
		switch {
		case !earnedAt[milestone].IsZero():
			rungs = append(rungs, "🏅 "+texts.Get("achievements.reached", locale, milestone, earnedAt[milestone].Format("02.01.2006")))
		case total >= milestone:
			// Reached before the shelf existed: earned, just never dated.
			rungs = append(rungs, "🏅 "+fmt.Sprint(milestone))
		case milestone == next:
			rungs = append(rungs, "▫️ "+fmt.Sprint(milestone))
		}
	}
	return strings.Join(rungs, "\n")
}

func (h *UpdateHandler) eventAchievementLines(ctx context.Context, userID common.UserID, locale common.LocaleCode) ([]string, error) {
	lines, err := h.finalMVPAchievementLines(ctx, userID, locale)
	if err != nil {
		return nil, err
	}
	if h.Elections != nil {
		awards, err := h.Elections.Awards(ctx, userID.Value)
		if err != nil {
			return nil, err
		}
		for _, award := range awards {
			lines = append(lines, h.Texts.Get("election.award", locale, award.Year, escapeHTML(award.ChatTitle)))
		}
	}

	return lines, nil
}
