package telegram

import (
	"testing"
	"time"

	"cybersport-predictor/internal/platform/common"
)

func TestRankingPageRejectsMalformedPeriods(t *testing.T) {
	for _, tail := range []string{"", "z:1", "y:2026", "y:bad:0:r", "m:202613:0:m", "m:202601:-1:r", "e:bad:0", "a:1:junk", "m:202601:1:y"} {
		if _, err := parseRankingPage("rank:c:" + tail); err == nil {
			t.Fatalf("accepted %q", tail)
		}
	}
}

// The deep link is how an invited moderator arrives from outside the group,
// so anything that isn't one must fall through to the normal /start.
func TestParseInvitationDeepLink(t *testing.T) {
	token, ok := parseInvitationDeepLink("/start invite_abc123")
	if !ok || token != "abc123" {
		t.Fatalf("parseInvitationDeepLink = %q, %v; want abc123, true", token, ok)
	}
	for _, text := range []string{"/start", "/start ", "/start invite_", "/start something_else", "hello"} {
		if _, ok := parseInvitationDeepLink(text); ok {
			t.Fatalf("expected %q not to be read as an invitation", text)
		}
	}
}

// statsBackCode encodes where a leaderboard page should return to, so the
// back button after paging is the same one the user arrived through.
func TestStatsBackCode(t *testing.T) {
	cases := map[string]string{
		"rank:years":       "y",
		"rank:months:2026": "m",
		"stats:root":       "r",
		"":                 "r",
	}
	for data, want := range cases {
		if got := statsBackCode(data); got != want {
			t.Fatalf("statsBackCode(%q) = %q, want %q", data, got, want)
		}
	}
}

func TestShortWeekdayName_IsLocalisedAndAlwaysShort(t *testing.T) {
	if got := shortWeekdayName(time.Monday, common.LocaleRU); got != "пн" {
		t.Fatalf("shortWeekdayName(Monday, ru) = %q, want пн", got)
	}
	if got := shortWeekdayName(time.Monday, common.LocaleEN); got != "Mon" {
		t.Fatalf("shortWeekdayName(Monday, en) = %q, want Mon", got)
	}
	for d := time.Sunday; d <= time.Saturday; d++ {
		if name := shortWeekdayName(d, common.LocaleRU); len([]rune(name)) != 2 {
			t.Fatalf("every Russian weekday is two letters, got %q for %s", name, d)
		}
	}
}

// A release note names the commit it shipped; a full SHA would push the
// rest of the line off a phone screen.
func TestShortCommit(t *testing.T) {
	if got := shortCommit("0123456789abcdef"); got != "0123456" {
		t.Fatalf("shortCommit = %q, want 0123456", got)
	}
	for _, short := range []string{"", "abc", "0123456"} {
		if got := shortCommit(short); got != short {
			t.Fatalf("shortCommit(%q) = %q, want it left alone", short, got)
		}
	}
}
