package opendota

import (
	"context"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestRankingsExcludeInactiveTeamsAndKeepLogos(t *testing.T) {
	now := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `[{"team_id":1,"name":"old","rating":9999,"last_match_time":0},{"team_id":2,"name":"active","rating":1550.5,"last_match_time":%d,"logo_url":"https://example.com/logo.png"}]`, now.Unix())
	}))
	defer server.Close()
	p := &Provider{BaseURL: server.URL, Client: server.Client(), Clock: common.FixedClock(now)}
	rows, err := p.FetchRankings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].Source != enrichment.SourceOpenDota || *rows[0].GlobalRank != 1 || rows[0].Identity.ExternalID != "2" || rows[0].Identity.LogoURL == "" {
		t.Fatalf("rankings: %+v", rows)
	}
}
