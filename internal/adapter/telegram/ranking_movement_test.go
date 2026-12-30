package telegram

import (
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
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
		{number(4), nil, number(4), "#4"},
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

func TestNeutralChangesAndCountForms(t *testing.T) {
	texts, err := LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	prev := 4
	if movementIndicator(4, &prev, texts, common.LocaleRU) != "" || resultPoints(0, 0) != "0" || resultPoints(0, -1) != "0 (-1)" {
		t.Fatal("neutral movement must preserve totals")
	}
	for _, tc := range []struct {
		n      int
		ru, en string
	}{
		{1, "За 1 день", "Over 1 day"}, {2, "За 2 дня", "Over 2 days"}, {11, "За 11 дней", "Over 11 days"}, {21, "За 21 день", "Over 21 days"}, {114, "За 114 дней", "Over 114 days"},
	} {
		for locale, want := range map[common.LocaleCode]string{common.LocaleRU: tc.ru, common.LocaleEN: tc.en} {
			if got := texts.counted("milestone.over_days", locale, tc.n, tc.n); got != want {
				t.Errorf("%q want %q", got, want)
			}
		}
	}
}
