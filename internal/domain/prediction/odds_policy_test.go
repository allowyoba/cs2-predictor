package prediction

import (
	"testing"
	"time"
)

func TestOddsPolicyWindowsAndDefaults(t *testing.T) {
	p := DefaultOddsPolicy()
	if p.Mode != OddsInfo || p.Enabled || !p.ShowOdds() || !p.ShowStandard() || p.Validate() != nil {
		t.Fatalf("default %+v", p)
	}
	p.Rankings = "SINGLE"
	p.Primary = "ODDS"
	if p.ShowStandard() || !p.ShowOdds() {
		t.Fatal("single odds display")
	}
	p.Primary = "STANDARD"
	if !p.ShowStandard() || p.ShowOdds() {
		t.Fatal("single standard display")
	}
	now := time.Now()
	for _, tt := range []struct {
		left time.Duration
		want int
	}{{25 * time.Hour, 0}, {24 * time.Hour, 1}, {6 * time.Hour, 2}, {3 * time.Hour, 3}, {time.Hour, 4}} {
		if got := OddsWindow(now.Add(tt.left), now); got != tt.want {
			t.Fatalf("window %s: %d", tt.left, got)
		}
	}
}
