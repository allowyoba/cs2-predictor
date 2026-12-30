package telegram

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func TestUpcomingAndAnnualResultsRespectCards(t *testing.T) {
	for _, tc := range []struct {
		name, method                            string
		election, edit, motion, disabled, empty bool
	}{
		{name: "upcoming", method: "sendPhoto"},
		{name: "upcoming in menu", method: "editMessageText", edit: true},
		{name: "upcoming animated", method: "sendAnimation", motion: true},
		{name: "upcoming disabled", method: "sendMessage", disabled: true},
		{name: "empty schedule", method: "sendMessage", empty: true},
		{name: "runoff", method: "sendPhoto", election: true},
		{name: "runoff animated", method: "sendAnimation", election: true, motion: true},
		{name: "no votes", method: "sendPhoto", election: true, empty: true},
		{name: "runoff disabled", method: "sendMessage", election: true, disabled: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var sent atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/unpinChatMessage") {
					_, _ = io.WriteString(w, `{"ok":true,"result":true}`)
					return
				}
				sent.Add(1)
				if !strings.HasSuffix(r.URL.Path, "/"+tc.method) {
					t.Errorf("wrong delivery method, expected %s", tc.method)
				}
				if strings.HasPrefix(r.Header.Get("Content-Type"), "multipart/") {
					if err := r.ParseMultipartForm(8 << 20); err != nil {
						t.Error("expected attachment")
						return
					}
					field, magic := "photo", "\x89PNG"
					if tc.motion {
						field, magic = "animation", "GIF89a"
					}
					if tc.edit {
						field = "card_media"
						if r.FormValue("message_id") != "12" || !strings.Contains(r.FormValue("rich_message"), "attach://card_media") || !strings.Contains(r.FormValue("rich_message"), "Alpha") {
							t.Error("menu edit lost image or text")
						}
					} else if r.FormValue("message_thread_id") != "7" || !strings.Contains(r.FormValue("caption"), "Alpha") {
						t.Error("missing topic or caption")
					}
					if !tc.election && !strings.Contains(r.FormValue("reply_markup"), "g:home") {
						t.Error("lost navigation")
					}
					f, _, err := r.FormFile(field)
					if err != nil {
						t.Error("missing upload")
						return
					}
					defer func() { _ = f.Close() }()
					b, err := io.ReadAll(f)
					if err != nil || !bytes.HasPrefix(b, []byte(magic)) {
						t.Error("wrong media format")
					}
				} else if tc.method != "sendMessage" {
					t.Error("expected multipart upload")
				}
				_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":12}}`)
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			settings := targetTestChat(t, h, chats, common.ChatID{Value: -883})
			id := settings.ChatID
			ctx := t.Context()
			h.Cards = &CardManager{Client: h.Client, Switches: chats, Log: h.Log}
			if tc.disabled {
				if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatVisualCards), false); err != nil {
					t.Fatal(err)
				}
			}
			if tc.motion {
				if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatWidgetMotion), true); err != nil {
					t.Fatal(err)
				}
			}
			topic := int64(7)
			if tc.election {
				g := ElectionGateway{Client: h.Client, Chats: chats, Cards: h.Cards, Texts: h.Texts}
				counts := []int{2, 2, 1}
				if tc.empty {
					counts = []int{0, 0, 0}
				}
				payload, err := json.Marshal(election.Ballot{ChatID: id.Value, TopicID: &topic, Year: 2026, Round: 1, Closed: true, Counts: counts, Candidates: []election.Candidate{{Name: "Alpha", UserID: 1}, {Name: "Bravo", UserID: 2}, {Name: "Charlie", UserID: 3}}})
				if err != nil {
					t.Fatal(err)
				}
				if err = g.Publish(ctx, common.OutboxMessage{Payload: string(payload)}); err != nil {
					t.Fatal(err)
				}
			} else {
				event := common.NewEventID()
				when := h.Clock.Now().Add(time.Hour)
				h.Subscriptions = &dataSubs{subs: []subscription.EventSubscription{{EventID: event}}}
				catalog := &dataCatalog{events: map[common.EventID]competition.Event{event: {ID: event, Name: "Cup"}}}
				if !tc.empty {
					catalog.unstartedMatches = map[common.EventID][]competition.Match{event: {{ID: common.NewMatchID(), EventID: event, ScheduledAt: &when, Status: competition.MatchNotStarted, FirstTeam: &competition.Team{Name: "Alpha"}}}}
				}
				h.Catalog = catalog
				target := sendTarget(id, &topic)
				if tc.edit {
					msg := int64(12)
					target.messageID = &msg
				}
				if err := h.upcoming(ctx, target, settings); err != nil {
					t.Fatal(err)
				}
			}
			if sent.Load() != 1 {
				t.Error("expected exactly one message")
			}
		})
	}
}

func TestAnnualResultsHideTalliesUntilClosed(t *testing.T) {
	b := election.Ballot{Year: 2026, Round: 1, Counts: []int{2, 2, 1}, Candidates: []election.Candidate{{Name: "A", Points: 40}, {Name: "B", Points: 35}, {Name: "C", Points: 10}}}
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		b.Closed = false
		b.Round = 1
		b.Counts = []int{2, 2, 1}
		open := electionCard(b, locale)
		if open.Kind != "finalists" || open.Entries[0].Votes != 0 {
			t.Fatal("votes visible before close")
		}
		b.Closed = true
		tied := electionCard(b, locale)
		if tied.Kind != "ballot" || tied.Entries[0].Votes != 2 || tied.Entries[2].Votes != 1 || tied.Entries[0].Points != 40 {
			t.Fatal("wrong tally or points")
		}
		b.Round = 2
		final := electionCard(b, locale)
		if final.Footer == tied.Footer || final.Kind != "ballot" {
			t.Fatal("runoff tie implies another round")
		}
		b.Counts = []int{0, 0, 0}
		if none := electionCard(b, locale); none.Footer == final.Footer || none.Kind != "ballot" {
			t.Fatal("no-vote round implies a winner")
		}
		b.Counts = []int{0}
		if scene := electionCard(b, locale); scene.Kind == "ballot" {
			t.Fatal("partial result shown")
		}
	}
}

func TestUpcomingCardUsesLocalTimeAndMatchStatus(t *testing.T) {
	at := time.Date(2026, 12, 22, 22, 30, 0, 0, time.UTC)
	settings := chat.Settings{Timezone: "Europe/Moscow", Locale: common.LocaleRU}
	zone := chatZone(settings)
	matches := make([]upcomingMatch, 7)
	for i := range matches {
		matches[i] = upcomingMatch{when: at.In(zone), match: competition.Match{FirstTeam: &competition.Team{Name: "Alpha"}, Status: competition.MatchNotStarted}}
	}
	matches[1].match.Status = competition.MatchRunning
	matches[2].match.Status = competition.MatchPostponed
	server, _ := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	h.Clock = common.FixedClock(at.Add(time.Minute))
	future := at.Add(time.Hour)
	m := matches[3].match
	m.ScheduledAt, m.ActualStartedAt = &future, &at
	early := h.nearestUpcoming(settings, []competition.Match{m}, nil, false, zone)
	if len(early) != 1 || early[0].match.Status != competition.MatchRunning || !early[0].when.Equal(at) || m.Status != competition.MatchNotStarted {
		t.Fatal("wrong time or status after an early start")
	}
	matches[3] = early[0]
	for _, locale := range []common.LocaleCode{common.LocaleRU, common.LocaleEN} {
		settings.Locale = locale
		scene := upcomingCard(matches, settings, "<b>Cup</b>")
		if len(scene.Scores) != scheduleLimit || !strings.Contains(scene.Header, settings.Timezone) || strings.Contains(scene.Footer, "<") {
			t.Fatal("incorrect heading or preview size")
		}
		row := scene.Scores[0]
		if row.First != "Alpha" || row.Second != "TBD" || row.Date != "23.12" || row.Score != "01:30" {
			t.Fatal("wrong date, time or side")
		}
		if scene.Scores[1].Score == row.Score || scene.Scores[3].Score != scene.Scores[1].Score || scene.Scores[2].Score == row.Score || scene.Scores[2].Score == scene.Scores[1].Score {
			t.Fatal("misleading kickoff for live or postponed match")
		}
	}
}

func TestAnnualRecapRequiresVerifiedWinnerAndTotals(t *testing.T) {
	winner, other := int64(1), int64(2)
	b := election.Ballot{Round: 1, Candidates: []election.Candidate{{UserID: winner}, {UserID: other}}}
	for _, tc := range []struct {
		closed bool
		counts []int
		chosen *int64
		valid  bool
	}{
		{false, []int{1, 1}, nil, false},
		{true, []int{1}, nil, false},
		{true, []int{1, -1}, &winner, false},
		{true, []int{3, 1}, &other, false},
		{true, []int{1, 1}, &winner, false},
		{true, []int{0, 0}, &winner, false},
		{true, []int{3, 1}, nil, false},
		{true, []int{3, 1}, &winner, true},
		{true, []int{0, 0}, nil, true},
		{true, []int{2, 2}, nil, true},
	} {
		b.Closed, b.Counts, b.WinnerID = tc.closed, tc.counts, tc.chosen
		if _, ok := finalElectionLeaders(b); ok != tc.valid {
			t.Error("wrong ballot validation")
		}
		if tc.valid {
			continue
		}
		payload, err := json.Marshal(b)
		if err != nil {
			t.Fatal(err)
		}
		g := ElectionGateway{}
		if err := g.Publish(t.Context(), common.OutboxMessage{Payload: string(payload)}); err == nil {
			t.Error("invalid outcome was accepted")
		}
	}
}
