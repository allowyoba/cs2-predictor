package prediction

import (
	"fmt"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/competition"
)

func TestPreviewColumnsKeepScoresTogether(t *testing.T) {
	for _, size := range []int{1, 2, 3, 5, 7} {
		format := competition.SeriesFormat{Kind: competition.BestOf, Size: size}
		if size == 2 {
			format.Kind = competition.FixedMaps
		}
		options := format.PossibleScores()
		prices := map[string]int{}
		probabilities := map[string]float64{}
		for i, s := range options {
			prices[s.String()] = 200 + i*100
			probabilities[s.String()] = 1 / float64(2+i)
		}
		for _, reverse := range []bool{false, true} {
			model := PreviewValues(format, reverse, nil, probabilities)
			provider := PreviewValues(format, reverse, prices, nil)
			if len(provider) != len(options) || len(model) != len(options) {
				t.Fatal("missing score")
			}
			var expected []string
			for i, score := range options {
				j := i
				if reverse {
					j = len(options) - 1 - i
				}
				price := fmt.Sprintf("%d.00", 2+j)
				if provider[i] != model[i] || provider[i].Score != score.String() || provider[i].Price != price {
					t.Fatalf("misaligned prices in %s, reversed=%t", format.Label(), reverse)
				}
				expected = append(expected, score.String()+" "+price)
			}
			if PreviewPrices(format, reverse, prices, nil) != strings.Join(expected, " · ") {
				t.Fatal("wrong Telegram labels")
			}
		}
		delete(prices, options[0].String())
		probabilities[options[len(options)-1].String()] = 0
		if len(PreviewValues(format, false, prices, nil)) > 0 || len(PreviewValues(format, false, nil, probabilities)) > 0 {
			t.Fatal("incomplete column")
		}
	}
}
