package telegram

import (
	"context"
	"fmt"
	"strings"

	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/oddsmodel"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

type internalOddsEstimator interface {
	EstimateForPoll(context.Context, common.PollID, competition.Match) (*oddsmodel.Snapshot, error)
}

func (g *PollGateway) internalOddsLine(ctx context.Context, poll prediction.Poll, match competition.Match, game competition.GameCode, locale common.LocaleCode) string {
	if g.InternalOdds == nil || game != competition.GameCS2 || poll.Odds.IsInternal() {
		return ""
	}
	prefs, ok := g.chats.(common.NotifySwitchboard)
	if !ok {
		return ""
	}
	on, err := prefs.NotifyEnabled(ctx, common.ScopeChat, poll.ChatID.Value, string(common.ChatModelOdds))
	if err != nil || !on {
		return ""
	}
	snapshot, err := g.InternalOdds.EstimateForPoll(ctx, poll.ID, match)
	if err != nil {
		loggerFrom(ctx, g.log).Warn("internal odds unavailable", "match", match.ID.Value, "error", err)
		return ""
	}
	if snapshot == nil {
		return ""
	}
	labels := make([]string, 0, len(snapshot.Probabilities))
	for _, score := range match.Format.PossibleScores() {
		p := snapshot.Probabilities[score.String()]
		if p <= 0 || p > 1 {
			return ""
		}
		labels = append(labels, fmt.Sprintf("%s %.2f", score, 1/p))
	}
	return g.texts.Get("odds.model_preview", locale, strings.Join(labels, " · "))
}

func oddsSourceLabel(texts *Texts, locale common.LocaleCode, odds *prediction.OddsSnapshot) string {
	if odds.IsInternal() {
		return texts.Get("odds.source.internal", locale)
	}
	return escapeHTML(odds.Bookmaker)
}

func (g *PollGateway) showOddsDisclosure(ctx context.Context, poll prediction.Poll) bool {
	if poll.OddsMode != prediction.OddsInfo {
		return poll.OddsMode != ""
	}
	prefs, ok := g.chats.(common.NotifySwitchboard)
	if !ok {
		return false
	}
	on, err := prefs.NotifyEnabled(ctx, common.ScopeChat, poll.ChatID.Value, string(common.ChatOddsInfo))
	if err != nil {
		loggerFrom(ctx, g.log).Warn("informational odds preference unavailable", "chat", poll.ChatID.Value, "error", err)
	}
	return err == nil && on
}
