package prediction

import (
	"context"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"fmt"
	"strings"
	"time"
)

const MarketMaxAge = 30 * time.Minute

const OddsStake = 1000

const InternalOddsSourcePrefix = "internal:"

// Prices are decimal odds in hundredths, frozen in the poll's team order.
type OddsSnapshot struct {
	Probabilities map[string]float64     `json:"probabilities,omitempty"`
	TrainedBefore *time.Time             `json:"trainedBefore,omitempty"`
	ObservedAt    time.Time              `json:"observedAt,omitempty"`
	FormatKind    competition.SeriesKind `json:"formatKind"`
	FormatSize    int                    `json:"formatSize"`
	FixtureID     string                 `json:"fixtureId"`
	Bookmaker     string                 `json:"bookmaker"`
	Prices        map[string]int         `json:"prices"`
}

func (o *OddsSnapshot) IsInternal() bool {
	return o != nil && strings.HasPrefix(o.Bookmaker, InternalOddsSourcePrefix)
}

func (o *OddsSnapshot) Complete(scores []competition.MatchScore) bool {
	if o == nil || o.FixtureID == "" || o.Bookmaker == "" {
		return false
	}
	for _, score := range scores {
		if o.Prices[score.String()] <= 100 {
			return false
		}
	}
	return len(scores) > 0
}

func (o *OddsSnapshot) Matches(format competition.SeriesFormat) bool {
	return o != nil && o.FormatKind == format.Kind && o.FormatSize == format.Size && o.Complete(format.PossibleScores())
}

func (o *OddsSnapshot) Label(score competition.MatchScore) string {
	if o == nil {
		return score.String()
	}
	price := o.Prices[score.String()]
	return fmt.Sprintf("%s (%d.%02d)", score.String(), price/100, price%100)
}

type OddsPreparer interface {
	PrepareOdds(context.Context, competition.Match, common.ChatID) (*OddsSnapshot, error)
}

type OddsProvider interface {
	MatchOdds(context.Context, competition.Match, competition.GameCode) (*OddsSnapshot, error)
}

type OddsSettings interface {
	OddsEnabled(context.Context, common.ChatID) (bool, error)
	SetOddsEnabled(context.Context, common.ChatID, bool) error
	FreezeOddsMode(context.Context, common.ChatID, common.EventID) (bool, error)
}

type PreviewColumn []struct {
	Score string
	Price string
}

func (c PreviewColumn) String() string {
	labels := make([]string, len(c))
	for i, value := range c {
		labels[i] = value.Score + " " + value.Price
	}
	return strings.Join(labels, " · ")
}

func PreviewPrices(format competition.SeriesFormat, reverse bool, prices map[string]int, probabilities map[string]float64) string {
	return PreviewValues(format, reverse, prices, probabilities).String()
}

// PreviewValues keeps the published score aligned with a complete set of prices.
func PreviewValues(format competition.SeriesFormat, reverse bool, prices map[string]int, probabilities map[string]float64) PreviewColumn {
	if prices == nil && probabilities == nil {
		return nil
	}
	scores := format.PossibleScores()
	values := make(PreviewColumn, len(scores))
	for i, score := range scores {
		key := score
		if reverse {
			key.First, key.Second = key.Second, key.First
		}
		price := float64(prices[key.String()]) / 100
		if probabilities != nil {
			p := probabilities[key.String()]
			if !(p > 0 && p <= 1) {
				return nil
			}
			price = 1 / p
		} else if price <= 1 {
			return nil
		}
		values[i].Score = score.String()
		values[i].Price = fmt.Sprintf("%.2f", price)
	}
	return values
}
