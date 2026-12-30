package pandascore

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"cybersport-predictor/internal/domain/competition"
)

// Enqueues one non-empty page for CS2's /upcoming and empty pages
// everywhere else (including all of Dota2's endpoints), asserts the single
// mapped event and the exact Authorization header sent.
func TestUpcomingEvents_ContractShape(t *testing.T) {
	var gotAuth string
	callCount := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotAuth = r.Header.Get("Authorization")
		callCount++
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/csgo/") && strings.Contains(r.URL.Path, "/upcoming") {
			_, _ = w.Write([]byte(`[{"id":1201,"name":"Playoffs","begin_at":"2027-01-01T10:00:00Z","end_at":"2027-01-10T10:00:00Z","tier":"s","serie_id":12,"serie":{"id":12,"name":"Cologne","full_name":"Cologne","year":2027,"begin_at":"2027-01-01T10:00:00Z","end_at":"2027-01-10T10:00:00Z"},"league":{"id":77,"name":"IEM"}}]`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	config := DefaultConfig()
	config.BaseURL = server.URL
	config.Token = "panda-token"
	provider := NewProvider(config, server.Client())

	events, err := provider.UpcomingEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 1 || events[0].Name != "IEM 2027 Cologne" {
		t.Fatalf("events = %+v, want single 'IEM 2027 Cologne'", events)
	}
	if events[0].Game != competition.GameCS2 {
		t.Fatalf("event game = %q, want CS2", events[0].Game)
	}
	if events[0].Tier != competition.TierS {
		t.Fatalf("event tier = %q, want S", events[0].Tier)
	}
	if gotAuth != "Bearer panda-token" {
		t.Fatalf("Authorization header = %q, want %q", gotAuth, "Bearer panda-token")
	}
	if callCount != 6 { // (upcoming + running + past) x (CS2 + Dota2)
		t.Fatalf("expected 6 requests (upcoming/running/past for each of 2 games), got %d", callCount)
	}
}

func TestUpcomingEvents_RequiresToken(t *testing.T) {
	config := DefaultConfig()
	config.Token = ""
	provider := NewProvider(config, http.DefaultClient)
	if _, err := provider.UpcomingEvents(context.Background()); err == nil {
		t.Fatal("expected error when token is not configured")
	}
}

// Pagination stops once a short page is returned and X-Total is respected
// when present.
func TestFetchPages_StopsOnShortPage(t *testing.T) {
	pages := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pages++
		w.Header().Set("Content-Type", "application/json")
		if pages == 1 {
			_, _ = w.Write([]byte(`[{"id":1,"name":"A"},{"id":2,"name":"B"}]`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	config := DefaultConfig()
	config.BaseURL = server.URL
	config.Token = "t"
	config.PageSize = 2
	provider := NewProvider(config, server.Client())

	dtos, err := fetchPages[seriesDTO](context.Background(), provider, "/csgo/series/upcoming", -1)
	if err != nil {
		t.Fatal(err)
	}
	if len(dtos) != 2 {
		t.Fatalf("expected 2 items from a single full page then stop, got %d (pages=%d)", len(dtos), pages)
	}
	if pages != 2 { // one full page (loop continues since batch==pageSize), then one short/empty page ends it
		t.Fatalf("expected 2 requests, got %d", pages)
	}
}

// A non-2xx response (e.g. 401 with a JSON error object, not an array) must
// surface a clear HTTP-status error instead of a confusing JSON-decode
// error from trying to unmarshal an object into a []T.
func TestFetchPages_NonOKStatusReturnsClearError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":"invalid token"}`))
	}))
	defer server.Close()

	config := DefaultConfig()
	config.BaseURL = server.URL
	config.Token = "bad-token"
	provider := NewProvider(config, server.Client())

	_, err := fetchPages[seriesDTO](context.Background(), provider, "/csgo/series/upcoming", -1)
	if err == nil {
		t.Fatal("expected an error for a 401 response")
	}
	if !strings.Contains(err.Error(), "401") {
		t.Fatalf("error = %q, want it to mention the HTTP status", err.Error())
	}
	if strings.Contains(err.Error(), "cannot unmarshal") {
		t.Fatalf("error = %q, should not be a raw JSON-decode error", err.Error())
	}
}

// TestUpcomingEvents_FetchesBothGamesAndTagsThemCorrectly covers the
// multi-game fan-out itself: CS2 hits /csgo/... with the cs-2 filter,
// Dota2 hits /dota2/... with no filter at all, and each returned event
// carries its own Game.
func TestUpcomingEvents_FetchesBothGamesAndTagsThemCorrectly(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if !strings.Contains(r.URL.Path, "/upcoming") {
			_, _ = w.Write([]byte(`[]`))
			return
		}
		switch {
		case strings.Contains(r.URL.Path, "/csgo/"):
			if !strings.Contains(r.URL.RawQuery, "filter[videogame_title]=cs-2") {
				t.Errorf("CS2 request missing videogame_title filter: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`[{"id":1,"serie_id":1,"serie":{"id":1,"name":"CS2 Major"}}]`))
		case strings.Contains(r.URL.Path, "/dota2/"):
			if strings.Contains(r.URL.RawQuery, "videogame_title") {
				t.Errorf("Dota2 request must not carry a videogame_title filter: %s", r.URL.RawQuery)
			}
			_, _ = w.Write([]byte(`[{"id":2,"serie_id":2,"serie":{"id":2,"name":"The International"}}]`))
		default:
			t.Errorf("unexpected path: %s", r.URL.Path)
		}
	}))
	defer server.Close()

	config := DefaultConfig()
	config.BaseURL = server.URL
	config.Token = "t"
	provider := NewProvider(config, server.Client())

	events, err := provider.UpcomingEvents(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(events) != 2 {
		t.Fatalf("events = %+v, want exactly 2 (one per game)", events)
	}
	byGame := map[competition.GameCode]competition.Event{}
	for _, e := range events {
		byGame[e.Game] = e
	}
	if byGame[competition.GameCS2].Name != "CS2 Major" {
		t.Fatalf("CS2 event = %+v, want name 'CS2 Major'", byGame[competition.GameCS2])
	}
	if byGame[competition.GameDota2].Name != "The International" {
		t.Fatalf("Dota2 event = %+v, want name 'The International'", byGame[competition.GameDota2])
	}
	// The two games' UUIDs must never collide even if PandaScore reused
	// the same numeric serie id across games.
	if byGame[competition.GameCS2].ID == byGame[competition.GameDota2].ID {
		t.Fatal("CS2 and Dota2 events must not share an ID")
	}
}

// Every query parameter has to go through gameSpec.endpoint, because only
// it knows whether the query string is already open. Concatenating one at a
// call site produced "/dota2/tournaments/past&sort=-end_at" — a path, not a
// query — which PandaScore answers with 404 "Route not found". CS2 hid it:
// its videogame_title filter had already added the "?".
func TestGameSpec_Endpoint(t *testing.T) {
	cs2 := gameSpec{code: competition.GameCS2, pathPrefix: "csgo", filter: "filter[videogame_title]=cs-2"}
	dota := gameSpec{code: competition.GameDota2, pathPrefix: "dota2"}

	cases := []struct {
		name string
		game gameSpec
		path string
		args []string
		want string
	}{
		{"filtered game, no extra parameters", cs2, "/csgo/tournaments/upcoming", nil,
			"/csgo/tournaments/upcoming?filter[videogame_title]=cs-2"},
		{"unfiltered game, no extra parameters", dota, "/dota2/tournaments/upcoming", nil,
			"/dota2/tournaments/upcoming"},
		{"filtered game plus a sort", cs2, "/csgo/tournaments/past", []string{"sort=-end_at"},
			"/csgo/tournaments/past?filter[videogame_title]=cs-2&sort=-end_at"},
		{"unfiltered game plus a sort opens the query itself", dota, "/dota2/tournaments/past", []string{"sort=-end_at"},
			"/dota2/tournaments/past?sort=-end_at"},
		{"several parameters", dota, "/dota2/matches", []string{"filter[serie_id]=1,2", "sort=-end_at"},
			"/dota2/matches?filter[serie_id]=1,2&sort=-end_at"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.game.endpoint(c.path, c.args...); got != c.want {
				t.Errorf("endpoint() = %q, want %q", got, c.want)
			}
		})
	}
}

// The end-to-end counterpart: whatever the provider asks for, the path must
// stay a path. A stray "&" in it is what made Dota 2's past tournaments 404
// on every sync since the game was added.
func TestUpcomingEvents_NeverPutsQueryParametersInThePath(t *testing.T) {
	var paths []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if strings.ContainsAny(r.URL.Path, "&?=") {
			t.Errorf("query parameter leaked into the path: %q", r.URL.Path)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	config := DefaultConfig()
	config.BaseURL = server.URL
	config.Token = "t"
	if _, err := NewProvider(config, server.Client()).UpcomingEvents(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(paths, "/dota2/tournaments/past") {
		t.Fatalf("expected a clean Dota2 past-tournaments path, got %v", paths)
	}
}

// The Counter-Strike roster request must not carry the videogame_title
// filter. PandaScore rejects it on /{game}/teams with HTTP 400 ("Provided
// attributes don't exist for this resource"), so every CS2 roster — and
// with it every CS2 crest the full team object would have filled in —
// silently failed, while Dota 2, which has no such filter, worked fine.
func TestRosters_DoesNotSendTheGameFilterToTheTeamsEndpoint(t *testing.T) {
	var gotQueries []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQueries = append(gotQueries, r.URL.RawQuery)
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.RawQuery, "videogame_title") {
			// Exactly what the real API does with it.
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(`{"error":"Parameter Error","message":"Provided attributes do not exist for this resource."}`))
			return
		}
		_, _ = w.Write([]byte(`[{"id":3210,"name":"Astralis","image_url":"https://cdn/astralis.png","location":"DK",
			"players":[{"id":11,"name":"device","first_name":"Nicolai","last_name":"Reedtz","nationality":"DK"}]}]`))
	}))
	defer server.Close()

	config := DefaultConfig()
	config.BaseURL = server.URL
	config.Token = "panda-token"
	provider := NewProvider(config, server.Client())

	rosters, err := provider.Rosters(context.Background(), competition.GameCS2, []string{"3210"})
	if err != nil {
		t.Fatalf("the Counter-Strike roster request failed: %v", err)
	}
	for _, query := range gotQueries {
		if strings.Contains(query, "videogame_title") {
			t.Fatalf("the teams endpoint was sent the game filter it rejects: %s", query)
		}
	}
	if len(rosters) != 1 || rosters[0].ExternalTeamID != "3210" {
		t.Fatalf("expected one roster for team 3210, got %+v", rosters)
	}
	if len(rosters[0].Players) != 1 || rosters[0].Players[0].Nickname != "device" {
		t.Fatalf("expected the roster read back, got %+v", rosters[0].Players)
	}
	// The crest rides along on the same response — the reason CS2 teams had
	// a country stored and no picture.
	if rosters[0].LogoURL != "https://cdn/astralis.png" || rosters[0].Location != "DK" {
		t.Fatalf("expected the crest and country off the full team object, got %+v", rosters[0])
	}
}

// Dota 2 has no game filter to leave out, and must still work.
func TestRosters_WorksForAGameWithNoFilter(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.Contains(r.URL.Path, "/dota2/teams") {
			_, _ = w.Write([]byte(`[{"id":1804,"name":"Team Yandex","players":[{"id":9,"name":"Yatoro"}]}]`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	}))
	defer server.Close()

	config := DefaultConfig()
	config.BaseURL = server.URL
	config.Token = "panda-token"
	provider := NewProvider(config, server.Client())

	rosters, err := provider.Rosters(context.Background(), competition.GameDota2, []string{"1804"})
	if err != nil {
		t.Fatal(err)
	}
	if len(rosters) != 1 || len(rosters[0].Players) != 1 {
		t.Fatalf("expected one Dota 2 roster, got %+v", rosters)
	}
}

func TestUpcomingEventsKeepsRunningTournamentsWhenUpcomingFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/csgo/tournaments/running":
			_, _ = w.Write([]byte(`[{"id":1,"serie_id":1,"serie":{"id":1,"name":"Running CS2"}}]`))
		case "/csgo/tournaments/upcoming":
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
		case "/csgo/tournaments/past":
			t.Error("past statuses are ambiguous without the upcoming list")
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer server.Close()
	config := DefaultConfig()
	config.BaseURL, config.Token = server.URL, "t"
	events, err := NewProvider(config, server.Client()).UpcomingEvents(context.Background())
	if err == nil || len(events) != 1 || events[0].Status != competition.EventRunning {
		t.Fatalf("want running event and partial error, got %+v: %v", events, err)
	}
}

func TestUpcomingEventsKeepsCompletedPagesWhenPaginationFails(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/csgo/tournaments/running":
			if r.URL.Query().Get("page") == "1" {
				_, _ = w.Write([]byte(`[{"id":1,"serie_id":1,"serie":{"id":1,"name":"Running CS2"}}]`))
				return
			}
			_, _ = w.Write([]byte(`invalid json`))
		case "/csgo/tournaments/upcoming", "/csgo/tournaments/past":
			t.Error("lower-priority lists must be skipped when running is incomplete")
		default:
			_, _ = w.Write([]byte(`[]`))
		}
	}))
	defer server.Close()
	config := DefaultConfig()
	config.BaseURL, config.Token, config.PageSize = server.URL, "t", 1
	events, err := NewProvider(config, server.Client()).UpcomingEvents(context.Background())
	if err == nil || !strings.Contains(err.Error(), "page 2") ||
		len(events) != 1 || events[0].Status != competition.EventRunning {
		t.Fatalf("want running event and page 2 error, got %+v: %v", events, err)
	}
}

func TestRosterSeparatesEmptyAndInvalidPlayers(t *testing.T) {
	if r := mapRoster(teamRosterDTO{}); r.FilteredPlayers != 0 || len(r.Players) != 0 {
		t.Fatal("empty roster")
	}
	r := mapRoster(teamRosterDTO{Players: []playerDTO{{ID: 1, Name: "valid"}, {Name: "missing id"}, {ID: 3, Name: " "}}})
	if r.FilteredPlayers != 2 || len(r.Players) != 1 {
		t.Fatal("filtered player accounting")
	}
}
