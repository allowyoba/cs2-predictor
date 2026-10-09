package telegram

import (
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/platform/common"
	"testing"
)

func TestRankingMovementFormatting(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	number := func(n int) *int { return &n }
	for _, tc := range []struct {
		rank, points, previous *int
		want                   string
	}{
		{number(5), number(1100), number(7), "#5 ↑2 (1100)"},
		{number(8), nil, number(5), "#8 ↓3"},
		{number(4), nil, number(4), "#4 →0"},
		{number(5), nil, nil, "#5"},
		{nil, number(1100), number(7), "(1100)"},
		{nil, nil, number(7), "Н/Д"},
	} {
		if got := formatRankingSide(texts, common.LocaleRU, tc.rank, tc.points, tc.previous); got != tc.want {
			t.Fatalf("got %q, want %q", got, tc.want)
		}
	}
	first, second := common.NewTeamID(), common.NewTeamID()
	ranks := map[common.TeamID]enrichment.TeamRanking{first: {GlobalRank: number(5), PreviousGlobalRank: number(7)}, second: {GlobalRank: number(8), PreviousGlobalRank: number(5)}}
	if got := formatRankingCombined(texts, common.LocaleRU, ranks, &competition.Team{ID: first}, &competition.Team{ID: second}); got != "#5 ↑2 · #8 ↓3" {
		t.Fatalf("two sides: %q", got)
	}
}
