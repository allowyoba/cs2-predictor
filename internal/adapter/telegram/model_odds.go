package telegram

import (
	"context"
	"strings"

	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type internalOddsEstimator interface {
	EstimateForPoll(context.Context, common.PollID, competition.Match, competition.GameCode) (*oddsmodel.Snapshot, error)
}

type marketPreviewStore interface {
	FreezePreview(context.Context, prediction.Poll, competition.Match, bool) (*prediction.OddsSnapshot, error)
}

func (g *PollGateway) previewDescription(ctx context.Context, poll prediction.Poll, match competition.Match, game competition.GameCode, locale common.LocaleCode, description string, switches map[string]bool) string {
	if switches[string(common.ChatModelOdds)] {
		if line := g.internalOddsLine(ctx, poll, match, game, locale); line != "" {
			description = line + "\n" + description
		}
	}
	if switches[string(common.ChatMarketOdds)] && (poll.Odds == nil || poll.Odds.IsInternal()) {
		line := g.marketLine(ctx, poll, match, locale, switches[string(common.ChatMarketLate)])
		description = line + "\n" + description
	}
	return description
}

func (g *PollGateway) marketLine(ctx context.Context, poll prediction.Poll, match competition.Match, locale common.LocaleCode, late bool) string {
	if g.Market != nil {
		q, err := g.Market.FreezePreview(ctx, poll, match, late)
		if err == nil && q.Matches(match.Format) && !q.IsInternal() && !q.ObservedAt.IsZero() && q.ObservedAt.Before(poll.ClosesAt) {
			labels := prediction.PreviewPrices(match.Format, false, q.Prices, nil)
			return g.texts.Get("odds.market_preview", locale, escapeHTML(q.Bookmaker), q.ObservedAt.UTC().Format("02.01 15:04 UTC"), labels)
		}
		if err == nil && late {
			return g.texts.Get("odds.market_wait", locale)
		}
	}
	return g.texts.Get("odds.market_missing", locale)
}

// Truncate on whole lines to keep HTML tags and entities balanced.
func pollDescription(description string) string {
	if len([]rune(description)) <= telegramPollDescriptionLimit {
		return description
	}
	text := string([]rune(description)[:telegramPollDescriptionLimit-1])
	if i := strings.LastIndexByte(text, '\n'); i > 0 {
		return text[:i] + "…"
	}
	return escapeHTML(truncate(plainCardText(description), telegramPollDescriptionLimit))
}

func (g *PollGateway) internalOddsLine(ctx context.Context, poll prediction.Poll, match competition.Match, game competition.GameCode, locale common.LocaleCode) string {
	if poll.OddsMode == prediction.OddsInstant || g.InternalOdds == nil || (game != competition.GameCS2 && game != competition.GameDota2) || poll.Odds.IsInternal() {
		return ""
	}
	snapshot, err := g.InternalOdds.EstimateForPoll(ctx, poll.ID, match, game)
	if err != nil {
		loggerFrom(ctx, g.log).Warn("internal odds unavailable", "match", match.ID.Value, "error", err)
		return ""
	}
	if snapshot == nil {
		return ""
	}
	labels := prediction.PreviewPrices(match.Format, false, nil, snapshot.Probabilities)
	if labels == "" {
		return ""
	}
	return g.texts.Get("odds.model_preview", locale, labels)
}

func oddsSourceLabel(texts *Texts, locale common.LocaleCode, odds *prediction.OddsSnapshot) string {
	if odds.IsInternal() {
		return texts.Get("odds.source.internal", locale)
	}
	return escapeHTML(odds.Bookmaker)
}

func showOddsDisclosure(poll prediction.Poll, prefs map[string]bool) bool {
	if poll.OddsMode == prediction.OddsInfo {
		return prefs[string(common.ChatOddsInfo)]
	}
	return poll.OddsMode != ""
}
