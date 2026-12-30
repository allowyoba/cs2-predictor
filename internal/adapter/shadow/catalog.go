package shadow

import (
	"context"
	"cybersport-predictor/internal/domain/oddsmodel"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"cybersport-predictor/internal/platform/quota"
)

type Fixture struct {
	Lines                        []oddsmodel.WinnerLine `json:"lines,omitempty"`
	Home, Away, Tournament, Game string
	Start                        time.Time
	BestOf                       int
}

type Catalog struct {
	Client      Client
	Source, Key string
}

// Fixtures is a diagnostic catalog. Missing format or game never implies a match.
func (c Catalog) load(ctx context.Context, game string, account quota.Allowance) ([]Fixture, error) {
	if strings.TrimSpace(c.Key) == "" {
		return nil, ErrDeferred
	}
	var endpoint string
	var parse func([]byte, time.Time) ([]Fixture, error)
	switch c.Source {
	case "PROPLINE":
		endpoint = "https://api.prop-line.com/v1/sports/esports/events"
		parse = propEvents
	case "MOVIODDS":
		endpoint = "https://moviodds.com/catalog?sport=esports"
		parse = moviEvents
	case "ODDSLINK":
		if game != "cs2" && game != "dota2" {
			return nil, ErrInvalid
		}
		now := time.Now().UTC()
		params := url.Values{"markets": {"h2h,h2h_3_way"}, "oddsFormat": {"decimal"}, "periods": {"full"}, "commenceTimeFrom": {now.Add(time.Minute).Format(time.RFC3339)}, "commenceTimeTo": {now.AddDate(0, 0, 7).Format(time.RFC3339)}}
		endpoint = "https://oddslink.app/v1/sports/" + game + "/odds?" + params.Encode()
		parse = linkEvents
	default:
		return nil, ErrInvalid
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, ErrInvalid
	}
	req.Header.Set("X-API-Key", c.Key)
	body, err := c.Client.fetch(ctx, req, quota.Request{Provider: c.Source, Units: 1, MaxBytes: 2_000_000, Account: account})
	if err != nil {
		return nil, err
	}
	return parse(body, time.Now().UTC())
}

func propEvents(b []byte, now time.Time) ([]Fixture, error) {
	var events []struct {
		Home       string    `json:"home_team"`
		Away       string    `json:"away_team"`
		Start      time.Time `json:"commence_time"`
		Outright   bool      `json:"is_outright"`
		Live       bool
		Tournament string
	}
	if json.Unmarshal(b, &events) != nil || events == nil {
		return nil, ErrInvalid
	}
	var out []Fixture
	for _, e := range events {
		if !e.Live && !e.Outright && e.Start.After(now) && e.Home != "" && e.Away != "" {
			out = append(out, Fixture{Home: e.Home, Away: e.Away, Tournament: e.Tournament, Start: e.Start})
		}
	}
	return out, nil
}

func moviEvents(b []byte, now time.Time) ([]Fixture, error) {
	var result struct {
		Fixtures []struct {
			Home, Away, League, Sport string
			Start                     time.Time `json:"kickoff_utc"`
			Estimated                 bool      `json:"kickoff_estimated"`
			Live                      bool      `json:"in_play"`
			Virtual                   bool
		}
	}
	if json.Unmarshal(b, &result) != nil || result.Fixtures == nil {
		return nil, ErrInvalid
	}
	var out []Fixture
	for _, e := range result.Fixtures {
		if e.Sport == "esports" && !e.Live && !e.Estimated && !e.Virtual && e.Start.After(now) && e.Home != "" && e.Away != "" {
			out = append(out, Fixture{Home: e.Home, Away: e.Away, Tournament: e.League, Start: e.Start})
		}
	}
	return out, nil
}

func linkEvents(b []byte, now time.Time) ([]Fixture, error) {
	var events []struct {
		ID         string
		Bookmakers []linkBook
		Home       string    `json:"home_team"`
		Away       string    `json:"away_team"`
		Start      time.Time `json:"commence_time"`
		Live       bool      `json:"is_live"`
		Game       string    `json:"sport_key"`
		Status     string
		Tournament struct{ Title string }
		BestOf     int `json:"best_of"`
	}
	if json.Unmarshal(b, &events) != nil || events == nil {
		return nil, ErrInvalid
	}
	var out []Fixture
	for _, e := range events {
		if !e.Live && e.Status == "scheduled" && e.Start.After(now) && e.Home != "" && e.Away != "" {
			row := Fixture{Home: e.Home, Away: e.Away, Tournament: e.Tournament.Title, Game: e.Game, Start: e.Start, BestOf: e.BestOf}
			row.Lines = row.winnerLines(e.ID, e.Bookmakers, now)
			out = append(out, row)
		}
	}
	return out, nil
}
