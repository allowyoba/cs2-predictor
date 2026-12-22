package telegram

import (
	"bytes"
	"context"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/election"
	"cs2predictor/internal/platform/common"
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
