package telegram

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

func TestCardsDefaultToPhotoAndPreserveMultipartContext(t *testing.T) {
	const caption = `<tg-emoji emoji-id="5001">🇫🇷</tg-emoji> <b>A &amp; B</b>`
	var methods []string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method := r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:]
		methods = append(methods, method)
		if method == "sendPhoto" || method == "sendAnimation" {
			if err := r.ParseMultipartForm(10 << 20); err != nil {
				t.Error(err)
				return
			}
			if r.FormValue("caption") != caption || r.FormValue("parse_mode") != "HTML" || r.FormValue("message_thread_id") != "7" || !strings.Contains(r.FormValue("reply_markup"), "callback_data") || !strings.Contains(r.FormValue("reply_parameters"), "13") {
				t.Errorf("lost fields: %v", r.MultipartForm.Value)
			}
			field := "photo"
			if method == "sendAnimation" {
				field = "animation"
			}
			file, _, err := r.FormFile(field)
			if err != nil {
				t.Error(err)
			} else {
				defer func() { _ = file.Close() }()
				data, _ := io.ReadAll(file)
				if len(data) == 0 {
					t.Error("empty upload")
				}
			}
		}
		_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":22}}`))
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	m := &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}
	source := common.ChatID{Value: -1}
	ctx := withCard(context.Background(), m, source, matchcard.Scene{Kind: "result", First: "A", Second: "B", Score: "2 : 1"})
	payload := map[string]any{"chat_id": int64(-1), "text": caption, "message_thread_id": 7, "reply_parameters": map[string]any{"message_id": 13}, "reply_markup": InlineKeyboard{InlineKeyboard: [][]InlineButton{{button("Open", "open")}}}}
	for i := 0; i < 3; i++ {
		if i > 0 {
			_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatVisualCards), i == 2)
		}
		if i == 2 {
			_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatWidgetMotion), true)
		}
		if _, err := h.Client.Call(ctx, "sendMessage", payload); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(methods, ",") != "sendPhoto,sendMessage,sendAnimation" {
		t.Fatal(methods)
	}
}
func TestCardDefiniteRefusalFallsBackButUncertainFailureDoesNot(t *testing.T) {
	for _, code := range []int{400, 0} {
		t.Run(string(rune('a'+code)), func(t *testing.T) {
			var methods []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				methods = append(methods, r.URL.Path)
				if strings.HasSuffix(r.URL.Path, "sendPhoto") {
					if code == 0 {
						_, _ = w.Write([]byte(`invalid`))
						return
					}
					_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"CHAT_SEND_PHOTOS_FORBIDDEN"}`))
					return
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatVisualCards), true)
			m := &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}
			ctx := withCard(context.Background(), m, common.ChatID{Value: -1}, matchcard.Scene{Kind: "result"})
			_, err := h.Client.Call(ctx, "sendMessage", map[string]any{"chat_id": int64(-1), "text": "Body"})
			if code == 400 && (err != nil || len(methods) != 2) {
				t.Fatalf("no safe fallback %v %v", methods, err)
			}
			if code == 0 && (err == nil || len(methods) != 1) {
				t.Fatalf("uncertain send duplicated %v %v", methods, err)
			}
		})
	}
}
func TestAnnualCardUsesBallotYearAndWinnerIdentity(t *testing.T) {
	winner := int64(2)
	scene := electionCard(election.Ballot{Year: 2025, WinnerID: &winner, Candidates: []election.Candidate{{UserID: 1, Name: "Wrong"}, {UserID: 2, Name: "Winner"}}}, common.LocaleEN)
	if scene.Kind != "award" || scene.Year != 2025 || scene.First != "Winner" || !scene.English {
		t.Fatalf("wrong award %+v", scene)
	}
	if candidateAccuracy(election.Candidate{}) != 0 {
		t.Fatal("empty sample must have zero accuracy")
	}
}
func TestMediaCallbackStartsNewMessageAndMiniAppDoesNotLeak(t *testing.T) {
	for _, field := range []string{"photo", "animation", "widget"} {
		raw := json.RawMessage(`{"id":1}`)
		m := &Message{MessageID: 9, Chat: Chat{ID: 42}}
		switch field {
		case "photo":
			m.Photo = raw
		case "animation":
			m.Animation = raw
		default:
			m.Widget = raw
		}
		if target := editTargetFromCallback(&CallbackQuery{Message: m}, common.ChatID{}); target.messageID != nil || target.chatID.Value != 42 {
			t.Fatal("attempted text edit on card")
		}
	}
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	_ = chats.SetNotifyEnabled(context.Background(), common.ScopeChat, -1, string(common.ChatVisualCards), true)
	view := common.MenuView{}
	ctx := context.WithValue(context.Background(), presentationKey{}, &presentation{chatID: 42, menu: &view})
	ctx = withCard(ctx, &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}, common.ChatID{Value: -1}, matchcard.Scene{Kind: "finalists"})
	if _, err := h.Client.Call(ctx, "editMessageText", map[string]any{"chat_id": int64(42), "text": "Preview"}); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 0 || len(view.Messages) != 1 || !strings.Contains(string(view.Messages[0]), "data:image/png;base64,") {
		t.Fatal("missing app image or Telegram side effect")
	}
}

func TestPollMediaRefusalRetriesOnlyDefiniteRejections(t *testing.T) {
	for _, description := range []string{"CHAT_SEND_PHOTOS_FORBIDDEN", "unparseable"} {
		t.Run(description, func(t *testing.T) {
			count := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				count++
				var fields map[string]any
				_ = json.NewDecoder(r.Body).Decode(&fields)
				if count == 1 {
					if description == "unparseable" {
						_, _ = w.Write([]byte(`invalid`))
					} else {
						_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"CHAT_SEND_PHOTOS_FORBIDDEN"}`))
					}
					return
				}
				if fields["media"] != nil {
					t.Error("media retained on plain poll retry")
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
			}))
			defer server.Close()
			client := NewClient(Config{BaseURL: server.URL, Token: "test"}, server.Client())
			_, err := callPoll(context.Background(), client, map[string]any{"chat_id": -1, "question": "A?", "media": map[string]any{"type": "photo", "media": "https://example.org/card"}})
			if description == "unparseable" && (err == nil || count != 1) {
				t.Fatal("ambiguous poll repeated")
			}
			if description != "unparseable" && (err != nil || count != 2) {
				t.Fatalf("plain retry failed %v", err)
			}
		})
	}
}

func TestMatchResultCardNeverIncludesStandings(t *testing.T) {
	scene := matchResultCard(context.Background(), nil, common.MatchResultNotification{FirstTeam: "A", SecondTeam: "B", Score: "2:1", Standings: []common.StandingNotification{{DisplayName: "Player", Rank: 1, Points: 10}}}, common.LocaleRU)
	if scene.Kind != "result" || len(scene.Entries) != 0 || scene.Winner != 1 {
		t.Fatalf("result contains a ranking: %+v", scene)
	}
}

func TestMatchResultKeepsNativeLeaderboardWithPhotoAndAnimation(t *testing.T) {
	for _, motion := range []bool{false, true} {
		t.Run(fmt.Sprintf("motion-%t", motion), func(t *testing.T) {
			sent := 0
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "unpinChatMessage") {
					_, _ = w.Write([]byte(`{"ok":true,"result":true}`))
					return
				}
				sent++
				if !strings.HasSuffix(r.URL.Path, "sendRichMessage") {
					t.Errorf("table not sent as rich message: %s", r.URL.Path)
				}
				if err := r.ParseMultipartForm(10 << 20); err != nil {
					t.Error(err)
					return
				}
				var rich struct {
					Blocks []map[string]any `json:"blocks"`
				}
				if err := json.Unmarshal([]byte(r.FormValue("rich_message")), &rich); err != nil {
					t.Error(err)
					return
				}
				kind := "photo"
				if motion {
					kind = "animation"
				}
				if len(rich.Blocks) < 5 || rich.Blocks[0]["type"] != kind {
					t.Errorf("missing media block: %+v", rich.Blocks)
					return
				}
				media := rich.Blocks[0][kind].(map[string]any)
				if media["media"] != "attach://card_media" {
					t.Error("media does not reference upload")
				}
				file, _, err := r.FormFile("card_media")
				if err != nil {
					t.Error(err)
				} else {
					_ = file.Close()
				}
				table := rich.Blocks[4]
				if table["type"] != "table" {
					t.Errorf("missing leaderboard table: %+v", table)
					return
				}
				cells := table["cells"].([]any)
				if len(cells) != 16 {
					t.Errorf("lost participants: %d rows", len(cells))
				}
				first := cells[1].([]any)
				if first[2].(map[string]any)["text"] != "100 (+3)" {
					t.Errorf("lost score delta: %+v", first)
				}
				if r.FormValue("message_thread_id") != "7" || !strings.Contains(r.FormValue("reply_parameters"), "13") || !strings.Contains(r.FormValue("reply_markup"), "stats:notif:event:") {
					t.Error("lost routing or statistics buttons")
				}
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":22}}`))
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			ctx := context.Background()
			id := common.ChatID{Value: -1}
			_, _ = chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleRU, ResultLeaderboardSize: 15})
			_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatVisualCards), true)
			_ = chats.SetNotifyEnabled(ctx, common.ScopeChat, -1, string(common.ChatWidgetMotion), motion)
			publisher := NewMatchResultPublisher(h.Client, chats, h.Texts, "")
			publisher.Cards = &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}
			topic, reply := int64(7), int64(13)
			notification := common.MatchResultNotification{ChatID: -1, TopicID: &topic, ReplyToMessageID: &reply, EventID: common.NewEventID().Value.String(), EventName: "Event", FirstTeam: "A", SecondTeam: "B", Score: "2:1", Format: "BO3"}
			for i := 0; i < 15; i++ {
				notification.Standings = append(notification.Standings, common.StandingNotification{Rank: i + 1, DisplayName: strings.Repeat("ДлинноеИмя", 4), Points: 100 - i, PointsDelta: 3, Predictions: 40, CorrectPredictions: 20, ExactPredictions: 10})
			}
			payload, err := json.Marshal(notification)
			if err != nil {
				t.Fatal(err)
			}
			if err := publisher.Publish(ctx, common.OutboxMessage{Type: "telegram.match-result", Payload: string(payload)}); err != nil {
				t.Fatal(err)
			}
			if sent != 1 {
				t.Fatalf("result split into %d messages", sent)
			}
		})
	}
}

func TestAnimationRefusedUsesStillBeforeText(t *testing.T) {
	for _, poll := range []bool{false, true} {
		t.Run(fmt.Sprintf("poll=%t", poll), func(t *testing.T) {
			var methods []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if err := r.ParseMultipartForm(10 << 20); err != nil {
					t.Error("expected a file upload")
					return
				}
				field := "photo"
				if poll {
					field = "poll_card"
				}
				if !poll && strings.HasSuffix(r.URL.Path, "sendAnimation") {
					field = "animation"
				}
				f, _, err := r.FormFile(field)
				if err != nil {
					t.Error("missing attachment")
					return
				}
				defer func() { _ = f.Close() }()
				data, _ := io.ReadAll(f)
				if len(data) < 4 {
					t.Error("truncated media")
					return
				}
				if string(data[:3]) == "GIF" {
					methods = append(methods, "animation")
					_, _ = w.Write([]byte(`{"ok":false,"error_code":400,"description":"CHAT_SEND_ANIMATIONS_FORBIDDEN"}`))
					return
				}
				if string(data[1:4]) != "PNG" {
					t.Error("expected PNG fallback")
				}
				if poll && (!strings.Contains(r.FormValue("media"), "photo") || r.FormValue("_still_scene") != "") {
					t.Error("incorrect fallback media")
				}
				methods = append(methods, "photo")
				_, _ = w.Write([]byte(`{"ok":true,"result":{"message_id":1}}`))
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			cards := &CardManager{Client: h.Client, Switches: chats, Log: slog.Default()}
			ctx := context.Background()
			id := common.ChatID{Value: -1}
			if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, id.Value, string(common.ChatWidgetMotion), true); err != nil {
				t.Fatal(err)
			}
			scene := matchcard.Scene{Kind: "finalists", Entries: []matchcard.Entry{{Name: "選手"}}}
			payload := map[string]any{"chat_id": id.Value}
			var err error
			if poll {
				if err := cards.attachScene(ctx, payload, scene, true); err != nil {
					t.Fatal(err)
				}
				_, err = callPoll(ctx, h.Client, payload)
				still, renderErr := matchcard.DefaultRenderer.Render(ctx, scene, false)
				if renderErr != nil || payload["_media_kind"] != "photo" || payload["_media_key"] != mediaKey(still.Data) {
					t.Fatal("fallback cached under the animation key")
				}
			} else {
				payload["text"] = "Body"
				_, err = h.Client.Call(withCard(ctx, cards, id, scene), "sendMessage", payload)
			}
			if err != nil || strings.Join(methods, ",") != "animation,photo" {
				t.Fatal("expected one successful static fallback")
			}
		})
	}
}

func TestTelegramAndPublicCardsUseTheSameResult(t *testing.T) {
	match := competition.Match{
		Status: competition.MatchFinished, FirstTeam: &competition.Team{Name: "A"}, SecondTeam: &competition.Team{Name: "B"},
		Format: competition.SeriesFormat{Kind: competition.FixedMaps, Size: 2}, Score: &competition.MatchScore{First: 1, Second: 1},
	}
	public := matchcard.MatchScene(match, competition.Event{Name: "Cup", Game: competition.GameCS2}, time.UTC, false, matchcard.Logo{}, matchcard.Logo{})
	for _, score := range []string{"1:1", "1 - 1"} {
		sent := matchResultCard(t.Context(), nil, common.MatchResultNotification{
			EventName: "Cup", Game: "CS2", Format: "BO2", Score: score, FirstTeam: "A", SecondTeam: "B",
		}, common.LocaleRU)
		if public.Winner != sent.Winner || public.Score != sent.Score || public.Series != sent.Series || public.Header != sent.Header {
			t.Errorf("inconsistent result: %+v", sent)
		}
	}
}
