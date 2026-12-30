package telegram

import (
	"bytes"
	"context"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestAnnualNativePollContract(t *testing.T) {
	var calls []map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		if err := json.NewDecoder(r.Body).Decode(&m); err != nil {
			t.Error(err)
		}
		calls = append(calls, m)
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/sendPoll") {
			_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":42,"poll":{"id":"annual-poll"}}}`))
		} else {
			_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
		}
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	g := &ElectionGateway{Client: h.Client, Chats: chats, Texts: h.Texts}
	topic := int64(10)
	b := election.Ballot{ChatID: -100, Year: 2026, Round: 1, TopicID: &topic, Deadline: time.Now().Add(72 * time.Hour), Candidates: []election.Candidate{}}
	for i := int64(1); i <= 3; i++ {
		b.Candidates = append(b.Candidates, election.Candidate{UserID: i, Name: "Same name", Points: 100, Predictions: 50, Correct: 30, Exact: 10, Podiums: 1})
	}
	id, msg, err := g.OpenElection(context.Background(), chat.Settings{ChatID: common.ChatID{Value: -100}, Locale: common.LocaleRU}, b)
	if err != nil || id != "annual-poll" || msg != 42 {
		t.Fatalf("open %s %d %v calls=%+v", id, msg, err, calls)
	}
	if len(calls) != 1 {
		t.Fatal("pinned before persistence")
	}
	b.MessageID = msg
	g.PresentElection(context.Background(), chat.Settings{}, b)
	m := calls[0]
	if m["is_anonymous"] != true || m["allows_revoting"] != true || m["hide_results_until_closes"] != true || m["shuffle_options"] != true || m["allows_multiple_answers"] != false || m["close_date"] != float64(b.Deadline.Unix()) {
		t.Fatalf("native contract: %+v", m)
	}
	options := m["options"].([]any)
	if len(options) != 3 || options[0].(map[string]any)["text"] == options[1].(map[string]any)["text"] {
		t.Fatal("ambiguous finalists")
	}
	if len(calls) != 2 || calls[1]["disable_notification"] != true {
		t.Fatalf("silent pin: %+v", calls)
	}
}

type electionMediaPreferences struct {
	*fakeChats
	mode string
}

func (p electionMediaPreferences) PollMediaMode(context.Context, common.ChatID) (string, error) {
	return p.mode, nil
}

func TestElectionMediaRespectsPollSettings(t *testing.T) {
	server, _ := newRecordingServer(t)
	defer server.Close()
	handler, chats := newTestHandler(t, server)
	ctx := context.Background()
	ballot := election.Ballot{Year: 2026, ChatID: -1, Candidates: []election.Candidate{{Name: "Игрок 東京選手"}, {Name: "Test"}}}
	for _, tc := range []struct{ mode, kind, magic string }{
		{"", "photo", "\x89PNG"}, {"NONE", "", ""}, {"PHOTO", "photo", "\x89PNG"}, {"ANIMATION", "animation", "GIF89a"},
	} {
		cards := &CardManager{Client: handler.Client, Switches: chats}
		if tc.mode != "" {
			cards.Switches = electionMediaPreferences{chats, tc.mode}
		}
		gateway := &ElectionGateway{Chats: chats, Client: handler.Client, Texts: handler.Texts, Cards: cards}
		payload := map[string]any{}
		if err := gateway.electionMedia(ctx, ballot, payload); err != nil {
			t.Fatal(err)
		}
		if tc.kind == "" {
			if len(payload) != 0 {
				t.Fatal("opt-out ignored")
			}
			continue
		}
		media, ok := payload["media"].(map[string]any)
		upload, attached := payload["poll_card"].(inputFile)
		if !ok || !attached || media["type"] != tc.kind || !bytes.HasPrefix(upload.Data, []byte(tc.magic)) {
			t.Fatalf("unexpected media type for mode %s", tc.mode)
		}
	}
}

func TestFinalistsMatchNativeOptionLettersAndPreviewsUseRanks(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	settings := targetTestChat(t, h, chats, common.ChatID{Value: -883})
	candidates := []election.Candidate{{Name: "Same", Points: 100}, {Name: "Same", Points: 50}, {Name: "東京選手", Points: 101}}
	for _, round := range []int{0, 1, 2} {
		b := election.Ballot{Year: 2026, Round: round, Candidates: candidates}
		if round == 2 {
			b.Candidates = candidates[:2]
		}
		scene := electionCard(b, common.LocaleRU)
		lines := h.electionCandidateLines(settings, b.Candidates, &b)
		if len(scene.Entries) != len(b.Candidates) {
			t.Fatal("wrong field size")
		}
		for i, r := range scene.Entries {
			if r.Name != candidates[i].Name || r.Points != candidates[i].Points {
				t.Fatal("wrong candidate order")
			}
			tag := string(rune('A' + i))
			rank := 0
			if round == 0 {
				tag = string(rune('1' + i))
				rank = i + 1
			}
			if !strings.HasPrefix(lines[i], tag+". ") || r.Rank != rank {
				t.Fatal("wrong candidate label")
			}
		}
	}
	h.Cards = &CardManager{Client: h.Client, Switches: chats, Log: h.Log}
	if err := h.electionView(t.Context(), sendTarget(common.ChatID{Value: 42}, nil), settings, ""); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0]["__method"] != "sendMessage" {
		t.Fatal("sent a blank card without candidates")
	}
}

type annualScreenStore struct {
	election.Store
	ballot election.Ballot
}

func (s *annualScreenStore) Find(_ context.Context, id int64, year, round int) (*election.Ballot, error) {
	if s.ballot.ChatID != id || s.ballot.Year != year || s.ballot.Round != round {
		return nil, nil
	}
	return &s.ballot, nil
}

func TestAnnualScreenDeadlineTopicAndDuplicateNames(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	settings := targetTestChat(t, h, chats, common.ChatID{Value: -1000000000883})
	now := time.Date(2027, 1, 6, 9, 0, 0, 0, time.UTC)
	h.Clock = common.FixedClock(now)
	topic := int64(9)
	store := &annualScreenStore{ballot: election.Ballot{ChatID: settings.ChatID.Value, TopicID: &topic, Year: 2026, Round: 2, Deadline: now.Add(-time.Hour), Candidates: []election.Candidate{{UserID: 1, Name: "Same"}, {UserID: 2, Name: "Same"}}, Counts: []int{2, 1}}}
	h.Elections = store
	render := func(key string, linked, totals bool) {
		t.Helper()
		if err := h.electionView(t.Context(), sendTarget(common.ChatID{Value: 42}, nil), settings, ""); err != nil {
			t.Fatal(err)
		}
		m := (*calls)[len(*calls)-1]
		text, _ := m["text"].(string)
		want := h.Texts.Get(key, settings.Locale)
		if key == "election.active" {
			want = h.Texts.Get(key, settings.Locale, store.ballot.Deadline.In(chat.ZoneOrDefault(settings.Timezone)).Format("02.01.2006 15:04 MST"))
		}
		if !strings.Contains(text, want) || !strings.Contains(text, "2026") || strings.Contains(text, "2 🗳") != totals {
			t.Fatal("unexpected year, stage or tally")
		}
		raw, _ := json.Marshal(m["reply_markup"])
		if strings.Contains(string(raw), "https://t.me/c/883/9/18") != linked {
			t.Fatal("incorrect link")
		}
		rows := electionWidgetView(store.ballot, settings.Locale, h.Texts).Panels[0].Rows
		if len(rows) != 2 || rows[0].Name != "A · Same" || rows[1].Name != "B · Same" || rows[0].Rank != 0 || strings.Contains(rows[0].Note, "2 🗳") != totals || (rows[0].Link != "") != linked {
			t.Fatal("incorrect widget totals, link or candidate label")
		}
	}
	render("election.queued", false, false)
	store.ballot.PollID, store.ballot.MessageID = "example", 18
	render("election.closing", true, false)
	store.ballot.Deadline = now.Add(24 * time.Hour)
	render("election.active", true, false)
	store.ballot.Closed = true
	render("election.closing", true, true)
	store.ballot.Finished = true
	render("election.finished", true, true)
}
