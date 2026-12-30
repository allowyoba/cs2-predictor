package aipredictor

import (
	"cybersport-predictor/internal/domain/competition"
	"testing"
)

func TestConfidenceBoundsAndLegacyForecast(t *testing.T) {
	input := Input{Allowed: []competition.MatchScore{{First: 2, Second: 1}}}
	answer := Answer{First: 2, Second: 1, Reason: "Ranking", Facts: []string{}, Missing: []string{}}
	if err := answer.Validate(input); err != nil {
		t.Fatal("legacy forecast rejected", err)
	}
	for _, value := range []int{-1, 0, 64, 100, 101} {
		answer.Confidence = &value
		if err := answer.Validate(input); (err == nil) != (value >= 0 && value <= 100) {
			t.Fatalf("confidence=%d: %v", value, err)
		}
	}
}
