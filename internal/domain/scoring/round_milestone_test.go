package scoring

import "testing"

func TestRoundMilestone(t *testing.T) {
	for _, tc := range []struct{ before, after, first, want int }{
		{998, 999, 1000, 0}, {999, 1000, 1000, 1000}, {1000, 1001, 1000, 0},
		{1999, 2000, 1000, 2000}, {2000, 9999, 1000, 5000}, {9999, 10000, 1000, 10000},
		{9, 10, 10, 10}, {19, 20, 10, 20}, {49, 50, 10, 50}, {99, 100, 10, 100},
		{1000, 900, 1000, 0}, {0, 1000, 0, 0},
	} {
		if got := RoundMilestone(tc.before, tc.after, tc.first); got != tc.want {
			t.Fatalf("%+v got %d", tc, got)
		}
	}
}
