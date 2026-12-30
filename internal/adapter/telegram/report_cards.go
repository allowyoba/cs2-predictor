package telegram

import (
	"context"
	"strconv"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func rankingCard(texts *Texts, locale common.LocaleCode, title, period string, odds bool) matchcard.Scene {
	detail := texts.Get("card.standings.detail", locale)
	if odds {
		detail = texts.Get("odds.title", locale)
	}
	return matchcard.Scene{Kind: "ranking", Header: title, Footer: period, Detail: detail, English: locale.Language() == "en"}
}

func withDigestCard(ctx context.Context, m *CardManager, texts *Texts, id int64, locale common.LocaleCode, period string, rows []common.DigestStanding, odds bool) context.Context {
	if m == nil || len(rows) == 0 {
		return ctx
	}
	s := rankingCard(texts, locale, texts.Get("card.standings.title", locale), period, odds)
	for _, r := range rows[:min(3, len(rows))] {
		s.Entries = append(s.Entries, matchcard.Entry{Name: r.DisplayName, Rank: r.Rank, Points: r.Points})
	}
	return withCard(ctx, m, common.ChatID{Value: id}, s)
}

type hiddenStandingsKey struct{}

func (p *EventFinishedPublisher) standingsCard(ctx context.Context, n common.EventFinishedNotification, locale common.LocaleCode, layout resultBoardLayout, oddsOnly bool) context.Context {
	if p.Cards == nil {
		return ctx
	}
	rows := n.Standings
	title := p.texts.Get("card.standings.final", locale)
	if layout.hidden(majorResultBoard{}) {
		if len(n.FinalStandings) == 0 || layout.hidden(majorResultBoard{final: true}) {
			// Only a previously attached photo needs a cover. New reports stay text-only.
			cover := matchcard.Scene{Kind: "ranking", Header: title, Footer: n.EventName, Detail: p.texts.Get("card.standings.caption", locale)}
			return context.WithValue(ctx, hiddenStandingsKey{}, cover)
		}
		rows = n.FinalStandings
		title = p.texts.Get("major.final", locale)
	}
	if len(rows) == 0 {
		return ctx
	}
	s := rankingCard(p.texts, locale, title, n.EventName, oddsOnly)
	for _, r := range rows[:min(3, len(rows))] {
		s.Entries = append(s.Entries, matchcard.Entry{Name: r.DisplayName, Rank: r.Rank, Points: r.Points, Previous: r.PreviousRank})
	}
	return withCard(ctx, p.Cards, common.ChatID{Value: n.ChatID}, s)
}

func (h *UpdateHandler) leaderboardCard(ctx context.Context, id common.ChatID, locale common.LocaleCode, period string, rows []scoring.UserStanding) context.Context {
	if h.Cards == nil || len(rows) == 0 {
		return ctx
	}
	s := rankingCard(h.Texts, locale, h.Texts.Get("card.standings.title", locale), period, false)
	for _, r := range rows[:min(3, len(rows))] {
		s.Entries = append(s.Entries, matchcard.Entry{Name: r.DisplayName, Rank: r.Rank, Points: r.Points, Previous: r.PreviousRank})
	}
	return withCard(ctx, h.Cards, id, s)
}

func milestoneCard(texts *Texts, locale common.LocaleCode, n common.MilestoneNotification) matchcard.Scene {
	key := "card.milestone.exact"
	if n.Kind == scoring.MilestoneCorrect || n.Kind == scoring.MilestoneGold {
		key = "card.milestone." + n.Kind
	}
	return matchcard.Scene{Kind: "milestone", Header: texts.Get("card.milestone.title", locale), First: n.DisplayName,
		Footer: texts.Get(key, locale), Score: strconv.Itoa(n.Milestone), English: locale.Language() == "en"}
}
