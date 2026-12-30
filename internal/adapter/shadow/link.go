package shadow

import (
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/oddsmodel"
	"strings"
	"time"
)

type linkBook struct {
	Key     string
	Markets []struct {
		Key, Period string
		Updated     time.Time `json:"last_update"`
		Outcomes    []struct {
			Name  string
			Price float64
		}
	}
}

func (f Fixture) winnerLines(id string, books []linkBook, now time.Time) []oddsmodel.WinnerLine {
	var lines []oddsmodel.WinnerLine
	for _, book := range books {
		for _, market := range book.Markets {
			if market.Period != "" && market.Period != "full" {
				continue
			}
			line := oddsmodel.WinnerLine{Provider: "ODDSLINK", Bookmaker: book.Key, EventID: id, Tournament: f.Tournament, Market: market.Key, UpdatedAt: market.Updated, ReceivedAt: now}
			if market.Key != "h2h" && market.Key != "h2h_3_way" {
				continue
			}
			if len(market.Outcomes) != map[string]int{"h2h": 2, "h2h_3_way": 3}[market.Key] {
				continue
			}
			for _, outcome := range market.Outcomes {
				switch strings.TrimSpace(outcome.Name) {
				case f.Home:
					line.First = outcome.Price
				case f.Away:
					line.Second = outcome.Price
				case "Draw":
					line.Draw = outcome.Price
				}
			}
			if _, n := oddsmodel.WinnerConsensus([]oddsmodel.WinnerLine{line}, now, market.Key == "h2h_3_way"); n == 1 {
				lines = append(lines, line)
			}
		}
	}
	return lines
}

func (t Target) winnerLines(rows []Fixture) []oddsmodel.WinnerLine {
	a, b := enrichment.NormalizeTeamName(t.Home), enrichment.NormalizeTeamName(t.Away)
	var lines []oddsmodel.WinnerLine
	for _, row := range rows {
		if !t.matches(row, a, b) {
			continue
		}
		reversed := enrichment.NormalizeTeamName(row.Home) != a
		for _, line := range row.Lines {
			if (t.Kind == "FIXED_MAPS" && t.Size == 2) != (line.Market == "h2h_3_way") {
				continue
			}
			if reversed {
				line.First, line.Second = line.Second, line.First
			}
			lines = append(lines, line)
		}
	}
	return lines
}

// One sample can cover both normal publication at T-30 and evaluation at T-15.
func (t Target) linkDue(now time.Time) bool {
	lead := t.Start.Sub(now)
	if lead <= 15*time.Minute {
		return false
	}
	if lead > 38*time.Minute {
		return t.Observed.IsZero() && lead > 55*time.Minute
	}
	if t.Observed.Before(t.Start.Add(-45 * time.Minute)) {
		return true
	}
	if lead > 22*time.Minute || !t.Observed.Before(t.Start.Add(-22*time.Minute)) {
		return false
	}
	_, n := oddsmodel.WinnerConsensus(t.Lines, t.Start.Add(-15*time.Minute), t.Kind == "FIXED_MAPS" && t.Size == 2)
	return n == 0
}
