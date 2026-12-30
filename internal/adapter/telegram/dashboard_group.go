package telegram

import (
	"context"
	"strings"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

type resultCatalog interface {
	RecentChatResults(context.Context, common.ChatID) ([]competition.Match, error)
}

func dashboardHome(target replyTarget, group common.ChatID) string {
	if target.chatID.Value > 0 {
		return dashboardRoute("home", group)
	}
	return "g:home"
}

func (h *UpdateHandler) groupDashboard(ctx context.Context, target replyTarget, s chat.Settings) error {
	l := s.Locale
	rows := [][]InlineButton{
		{button(h.Texts.Get("dashboard.matches", l), "g:matches"), button(h.Texts.Get("menu.stats", l), "g:rank")},
		{button(h.Texts.Get("dashboard.events", l), "g:events"), button(h.Texts.Get("dashboard.results", l), "g:results")},
		{button(h.Texts.Get("menu.rules", l), "g:rules")},
	}
	if url, ok := h.groupStartLink(s.ChatID, "profile_"); ok {
		rows[2] = append(rows[2], urlButton(h.Texts.Get("dashboard.profile", l)+" ↗", url))
	}
	lines := []string{h.Texts.Get("menu.title", l)}
	if len(s.EnabledGames) == 0 {
		lines = append(lines, h.Texts.Get("menu.setup_games", l))
	} else {
		now := h.Clock.Now()
		matches, err := h.Catalog.FindChatMatches(ctx, s.ChatID, "", now, 2)
		if err != nil {
			lines = append(lines, h.Texts.Get("dashboard.retry", l))
			rows = append(rows, []InlineButton{button(h.Texts.Get("day.refresh", l), "g:home")})
		} else {
			for _, m := range matches {
				if m.ScheduledAt == nil || (m.FirstTeam == nil && m.SecondTeam == nil) {
					continue
				}
				game, at := upcomingKickoff(m, now, chatZone(s))
				when := at.Format("02.01 15:04")
				if game.Status == competition.MatchRunning {
					when = "LIVE"
				}
				if game.Status == competition.MatchPostponed {
					when = h.Texts.Get("dashboard.postponed", l)
				}
				lines = append(lines, when+" · "+escapeHTML(dashboardName(formatTeamCompact(m.FirstTeam), 18)+" — "+dashboardName(formatTeamCompact(m.SecondTeam), 18)))
				if len(lines) == 3 {
					break
				}
			}
			if len(lines) == 1 {
				lines = append(lines, h.Texts.Get("dashboard.none", l))
			}
		}
	}
	return h.respond(ctx, target, strings.Join(lines, "\n"), &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) groupResults(ctx context.Context, target replyTarget, s chat.Settings) error {
	lines := []string{bold(h.Texts.Get("dashboard.results", s.Locale))}
	if source, ok := h.Catalog.(resultCatalog); ok {
		games, err := source.RecentChatResults(ctx, s.ChatID)
		if err != nil {
			return err
		}
		for _, m := range games {
			if !m.ParticipantsKnown() || m.Score == nil {
				continue
			}
			lines = append(lines, escapeHTML(truncate(m.FirstTeam.Name, 20))+" "+bold(m.Score.String())+" "+escapeHTML(truncate(m.SecondTeam.Name, 20)))
		}
	}
	if len(lines) == 1 {
		lines = append(lines, h.Texts.Get("dashboard.no_results", s.Locale))
	}
	return h.respond(ctx, target, strings.Join(lines, "\n"), h.statsExit(s.Locale, "g:home"))
}

func (h *UpdateHandler) dashboardRanking(ctx context.Context, target replyTarget, s chat.Settings, viewer common.UserID, odds bool) error {
	policy, err := h.oddsRankingPolicy(ctx, s.ChatID)
	if err != nil {
		return err
	}
	reader, available := h.Odds.(oddsPeriodReader)
	odds = !policy.ShowStandard() || (odds && policy.ShowOdds() && available)
	var board []scoring.UserStanding
	if odds {
		if available {
			board, err = reader.OddsLeaderboardPeriod(ctx, s.ChatID, scoring.AllTime())
		}
	} else {
		board, err = h.Scoring.Leaderboard(ctx, s.ChatID, scoring.AllTime())
	}
	if err != nil {
		return err
	}
	if target.chatID.Value <= 0 {
		viewer = common.UserID{}
	}
	text := h.dashboardBoard(s, board, viewer, odds)
	var rows [][]InlineButton
	if policy.ShowStandard() && policy.ShowOdds() && available && policy.Enabled {
		a, b := h.Texts.Get("dashboard.points", s.Locale), h.Texts.Get("dashboard.odds", s.Locale)
		if odds {
			b = "✓ " + b
		} else {
			a = "✓ " + a
		}
		rows = append(rows, []InlineButton{button(a, "g:rank"), button(b, "g:odds")})
	}
	back := dashboardHome(target, s.ChatID)
	rows = append(rows, []InlineButton{button(h.Texts.Get("stats.all", s.Locale), "g:stats")}, []InlineButton{h.backButton(s.Locale, back)})
	return h.respond(ctx, target, text, &InlineKeyboard{InlineKeyboard: rows})
}

func (h *UpdateHandler) dashboardBoard(s chat.Settings, board []scoring.UserStanding, viewer common.UserID, odds bool) string {
	title := bold(h.Texts.Get("menu.stats", s.Locale))
	if odds {
		title = h.Texts.Get("odds.title", s.Locale)
	}
	lines := []string{title + " · " + escapeHTML(truncate(s.Title, 40))}
	if len(board) == 0 {
		lines = append(lines, h.Texts.Get("stats.empty", s.Locale))
	} else {
		render := func(list []scoring.UserStanding) string {
			if odds {
				return oddsDetails(list, s.Locale)
			}
			return leaderboardRows(list, viewer, false)
		}
		n := min(5, len(board))
		lines = append(lines, render(board[:n]))
		if viewer.Value > 0 {
			for _, r := range board[n:] {
				if r.UserID == viewer {
					lines = append(lines, render([]scoring.UserStanding{r}))
					break
				}
			}
		}
	}
	return strings.Join(lines, "\n")
}
