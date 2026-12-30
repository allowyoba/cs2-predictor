package matchcard

import (
	"bytes"
	"image/gif"
	"image/png"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/competition"
)

func TestMatchStatusReplacesStaleTimesAndScores(t *testing.T) {
	at := time.Date(2026, 8, 12, 14, 30, 0, 0, time.UTC)
	draw := &competition.MatchScore{First: 1, Second: 1}
	away := &competition.MatchScore{Second: 2}
	for _, tc := range []struct {
		status         competition.MatchStatus
		score          *competition.MatchScore
		center, ru, en string
		winner         int
	}{
		{competition.MatchCancelled, away, "—", "Матч отменён", "Match cancelled", 0},
		{competition.MatchPostponed, away, "—", "Матч перенесён", "Match postponed", 0},
		{competition.MatchForfeit, nil, "—", "Технический результат", "Forfeit", 0},
		{competition.MatchForfeit, &competition.MatchScore{}, "—", "Технический результат", "Forfeit", 0},
		{competition.MatchForfeit, away, "0 : 2", "Технический результат", "Forfeit", 2},
		{competition.MatchFinished, nil, "—", "Счёт уточняется", "Score pending", 0},
		{competition.MatchFinished, draw, "1 : 1", "", "", 0},
	} {
		match := competition.Match{
			Status: tc.status, ScheduledAt: &at, Score: tc.score,
			FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"},
			Format: competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2},
		}
		for _, english := range []bool{false, true} {
			s := MatchScene(match, competition.Event{Name: "Cup", Game: competition.GameCS2}, time.UTC, english, Logo{}, Logo{})
			label := tc.ru
			if english {
				label = tc.en
			}
			if s.Kind != "result" || s.Score != tc.center || s.Winner != tc.winner || s.StatusLabel != label ||
				s.Footer != "" || s.Detail != "" || s.Series != "BO2" || s.First != "A" || s.Second != "B" {
				t.Fatalf("%s, english=%t: %+v", tc.status, english, s)
			}
		}
	}
}

func TestMatchFirstFrameContainsStatusWithoutLogos(t *testing.T) {
	m := competition.Match{
		Status: competition.MatchForfeit, FirstTeam: &competition.Team{Name: strings.Repeat("Название ", 9)},
		SecondTeam: &competition.Team{Name: "A"}, Format: competition.SeriesFormat{Kind: competition.BestOf, Size: 3},
	}
	r := NewRenderer()
	scene := MatchScene(m, competition.Event{Name: "Cup", Game: competition.GameCS2}, time.UTC, false, Logo{}, Logo{})
	still, err := r.Render(t.Context(), scene, false)
	if err != nil {
		t.Fatal(err)
	}
	frame, err := png.Decode(bytes.NewReader(still.Data))
	if err != nil {
		t.Fatal(err)
	}
	motion, err := r.Render(t.Context(), scene, true)
	if err != nil {
		t.Fatal(err)
	}
	first, err := gif.Decode(bytes.NewReader(motion.Data))
	if err != nil {
		t.Fatal(err)
	}
	if first.Bounds() != frame.Bounds() || frame.Bounds().Dy() <= 360 {
		t.Fatalf("status missing: %v vs %v", first.Bounds(), frame.Bounds())
	}
	for y := 380; y < frame.Bounds().Dy(); y++ {
		for x := 0; x < frame.Bounds().Dx(); x++ {
			if frame.At(x, y) == gold && first.At(x, y) == gold {
				return
			}
		}
	}
	t.Fatal("status text missing from PNG or GIF first frame")
}
