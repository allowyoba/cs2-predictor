package opendota

import (
	"context"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"net/http"
	"sort"
	"strconv"
	"time"
)

type Provider struct {
	BaseURL string
	Client  *http.Client
	Clock   common.Clock
}
type team struct {
	ID        int64   `json:"team_id"`
	Name      string  `json:"name"`
	Rating    float64 `json:"rating"`
	LastMatch int64   `json:"last_match_time"`
	Logo      string  `json:"logo_url"`
}

func (p *Provider) FetchRankings(ctx context.Context) ([]enrichment.RankedTeam, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.BaseURL+"/teams", nil)
	if err != nil {
		return nil, err
	}
	resp, err := p.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("opendota HTTP %d", resp.StatusCode)
	}
	var teams []team
	if err := json.NewDecoder(io.LimitReader(resp.Body, 16<<20)).Decode(&teams); err != nil {
		return nil, err
	}
	sort.Slice(teams, func(i, j int) bool {
		if teams[i].Rating == teams[j].Rating {
			return teams[i].ID < teams[j].ID
		}
		return teams[i].Rating > teams[j].Rating
	})
	now := p.Clock.Now().UTC()
	var out []enrichment.RankedTeam
	for _, t := range teams {
		if t.ID <= 0 || t.Name == "" || t.LastMatch < now.Add(-90*24*time.Hour).Unix() || t.Rating <= 0 || math.IsNaN(t.Rating) || math.IsInf(t.Rating, 0) {
			continue
		}
		rank, points := len(out)+1, int(math.Round(t.Rating))
		out = append(out, enrichment.RankedTeam{Identity: enrichment.TeamIdentity{ExternalID: strconv.FormatInt(t.ID, 10), Name: t.Name, LogoURL: t.Logo}, GlobalRank: &rank, Points: &points, PublishedAt: now, Source: enrichment.SourceOpenDota})
		if len(out) == 200 {
			break
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("opendota returned no active rated teams")
	}
	return out, nil
}
