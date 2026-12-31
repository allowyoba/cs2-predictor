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
	"strings"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/cmd/internal/diagnostics"
	"cybersport-predictor/internal/adapter/oddspapi"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/platform/common"
)

type archiveRecord struct {
	Game        competition.GameCode   `json:"game"`
	FixtureID   string                 `json:"fixture_id"`
	FirstTeam   string                 `json:"first_team_id"`
	SecondTeam  string                 `json:"second_team_id"`
	StartsAt    time.Time              `json:"starts_at"`
	AvailableAt time.Time              `json:"available_at"`
	Kind        competition.SeriesKind `json:"format"`
	Size        int                    `json:"size"`
	First       *int                   `json:"first"`
	Second      *int                   `json:"second"`
	Odds        json.RawMessage        `json:"odds_history"`
}

func main() {
	os.Exit(execute(os.Args[1:], os.Stdin, os.Stdout, os.Stderr))
}

func execute(args []string, input io.Reader, stdout, stderr io.Writer) int {
	flags := flag.NewFlagSet("backtest-odds-archive", flag.ContinueOnError)
	discipline := flags.String("game", "CS2", "archive discipline (CS2 or DOTA2)")
	since := flags.String("since", "", "first evaluation date in UTC (YYYY-MM-DD)")
	book := flags.String("bookmaker", "pinnacle", "bookmaker slug in the archive")
	if ok, code := diagnostics.ParseFlags(flags, args, stderr); !ok {
		return code
	}
	from, err := time.Parse(time.DateOnly, *since)
	game := competition.GameCode(strings.ToUpper(strings.TrimSpace(*discipline)))
	if err != nil || strings.TrimSpace(*book) == "" || (game != competition.GameCS2 && game != competition.GameDota2) {
		_, _ = fmt.Fprintln(stderr, "usage: backtest-odds-archive -since YYYY-MM-DD [-game CS2|DOTA2] [-bookmaker SLUG] < fixtures.jsonl")
		return 1
	}
	if err := run(input, stdout, from, *book, game); err != nil {
		_, _ = fmt.Fprintln(stderr, err)
		return 1
	}
	return 0
}

func run(input io.Reader, output io.Writer, from time.Time, book string, game competition.GameCode) error {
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
			return fmt.Errorf("archive record %d: read or decode failed", number)
		}
		record.FirstTeam = strings.TrimSpace(record.FirstTeam)
		record.SecondTeam = strings.TrimSpace(record.SecondTeam)
		record.FixtureID = strings.TrimSpace(record.FixtureID)
		if record.Game == "" {
			record.Game = competition.GameCS2
		}
		if record.Game != game {
			return fmt.Errorf("archive record %d: discipline mismatch", number)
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
	if err := oddsmodel.ExportTraining(output, history, from); err != nil {
		return errors.New("write training data failed")
	}
	return nil
}

func (r archiveRecord) validFixture() bool {
	return r.FixtureID != "" && r.FirstTeam != "" &&
		r.SecondTeam != "" && r.FirstTeam != r.SecondTeam &&
		!r.StartsAt.IsZero() && r.AvailableAt.After(r.StartsAt)
}

func (r archiveRecord) match(book string) (oddsmodel.Match, error) {
	if !r.validFixture() {
		return oddsmodel.Match{}, errors.New("invalid fixture, teams or result availability")
	}
	if r.First == nil || r.Second == nil {
		return oddsmodel.Match{}, errors.New("missing final score")
	}
	format, err := competition.NewSeriesFormat(r.Kind, r.Size)
	final := competition.MatchScore{First: *r.First, Second: *r.Second}
	if err != nil || oddsmodel.MapLimit(format) == 0 || !slices.Contains(format.PossibleScores(), final) {
		return oddsmodel.Match{}, fmt.Errorf("invalid series format or final score")
	}
	match := oddsmodel.Match{
		First: archiveTeamID(r.Game, r.FirstTeam), Second: archiveTeamID(r.Game, r.SecondTeam),
		StartedAt: r.StartsAt, AvailableAt: r.AvailableAt, Format: format, Final: final,
	}
	if len(r.Odds) > 0 && string(r.Odds) != "null" {
		quote, err := oddspapi.HistoricalScoreQuote(r.Game, r.Odds, r.FixtureID, book, format, r.StartsAt.Add(-oddsmodel.PrematchHorizon))
		if err != nil {
			return oddsmodel.Match{}, errors.New("invalid odds history")
		}
		if quote != nil {
			match.MarketPrices = quote.Prices
			match.MarketObservedAt = quote.ObservedAt
		}
	}
	return match, nil
}

func archiveTeamID(game competition.GameCode, key string) common.TeamID {
	return common.TeamID{Value: uuid.NewSHA1(uuid.NameSpaceOID, []byte("oddspapi-"+strings.ToLower(string(game))+":"+key))}
}
