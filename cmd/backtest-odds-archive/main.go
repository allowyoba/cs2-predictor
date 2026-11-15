// Command backtest-odds-archive builds training rows without a bot database connection.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"time"

	"github.com/google/uuid"

	"cs2predictor/internal/adapter/oddspapi"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/oddsmodel"
	"cs2predictor/internal/platform/common"
)

type archiveRecord struct {
	FixtureID   string                 `json:"fixture_id"`
	FirstTeam   string                 `json:"first_team_id"`
	SecondTeam  string                 `json:"second_team_id"`
	StartsAt    time.Time              `json:"starts_at"`
	AvailableAt time.Time              `json:"available_at"`
	Kind        competition.SeriesKind `json:"format"`
	Size        int                    `json:"size"`
	First       int                    `json:"first"`
	Second      int                    `json:"second"`
	Odds        json.RawMessage        `json:"odds_history"`
}

func main() {
	since := flag.String("since", "", "first evaluation date in UTC (YYYY-MM-DD)")
	book := flag.String("bookmaker", "pinnacle", "bookmaker slug in the archive")
	flag.Parse()
	from, err := time.Parse(time.DateOnly, *since)
	if err == nil && flag.NArg() == 0 && *book != "" {
		err = run(os.Stdin, os.Stdout, from, *book)
	} else {
		err = fmt.Errorf("usage: backtest-odds-archive -since YYYY-MM-DD [-bookmaker SLUG] < fixtures.jsonl")
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(input io.Reader, output io.Writer, from time.Time, book string) error {
	decoder := json.NewDecoder(input)
	seen := make(map[string]struct{})
	var history []oddsmodel.Match
	for number := 1; ; number++ {
		var record archiveRecord
		err := decoder.Decode(&record)
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("archive record %d: %w", number, err)
		}
		if _, duplicate := seen[record.FixtureID]; duplicate {
			return fmt.Errorf("archive record %d repeats a fixture", number)
		}
		match, err := record.match(book)
		if err != nil {
			return fmt.Errorf("archive record %d: %w", number, err)
		}
		seen[record.FixtureID] = struct{}{}
		history = append(history, match)
	}
	return oddsmodel.ExportTraining(output, history, from)
}

func (r archiveRecord) match(book string) (oddsmodel.Match, error) {
	if r.FixtureID == "" || r.FirstTeam == "" || r.SecondTeam == "" || r.FirstTeam == r.SecondTeam ||
		r.StartsAt.IsZero() || !r.AvailableAt.After(r.StartsAt) {
		return oddsmodel.Match{}, fmt.Errorf("invalid fixture, teams or result availability")
	}
	format, err := competition.NewSeriesFormat(r.Kind, r.Size)
	final := competition.MatchScore{First: r.First, Second: r.Second}
	if err != nil || oddsmodel.MapLimit(format) == 0 || !slices.Contains(format.PossibleScores(), final) {
		return oddsmodel.Match{}, fmt.Errorf("invalid series format or final score")
	}
	match := oddsmodel.Match{
		First: archiveTeamID(r.FirstTeam), Second: archiveTeamID(r.SecondTeam),
		StartedAt: r.StartsAt, AvailableAt: r.AvailableAt, Format: format, Final: final,
	}
	if len(r.Odds) > 0 && string(r.Odds) != "null" {
		quote, err := oddspapi.HistoricalCS2ScoreQuote(r.Odds, r.FixtureID, book, format, r.StartsAt.Add(-oddsmodel.PrematchHorizon))
		if err != nil {
			return oddsmodel.Match{}, err
		}
		if quote != nil {
			match.MarketPrices = quote.Prices
			match.MarketObservedAt = quote.ObservedAt
		}
	}
	return match, nil
}

func archiveTeamID(key string) common.TeamID {
	return common.TeamID{Value: uuid.NewSHA1(uuid.NameSpaceOID, []byte("oddspapi-cs2:"+key))}
}
