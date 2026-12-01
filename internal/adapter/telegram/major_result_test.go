package telegram

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

func TestMajorResultOnePostWithTwoTopThrees(t *testing.T) {
	for _, plain := range []bool{false, true} {
		t.Run(fmt.Sprint(plain), func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, chats := newTestHandler(t, server)
			ctx := context.Background()
			id := common.ChatID{Value: -1001}
			if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, Timezone: "UTC", ResultPlainText: plain}); err != nil {
				t.Fatal(err)
			}
			n := common.MatchResultNotification{
				ChatID: id.Value, EventID: common.NewEventID().Value.String(), MajorFinal: true,
				EventName: "Major", FirstTeam: "A", SecondTeam: "B", Score: "2:1",
			}
			for rank := 1; rank <= 4; rank++ {
				n.Standings = append(n.Standings, common.StandingNotification{Rank: rank, DisplayName: fmt.Sprint("General Player ", rank)})
				n.FinalStandings = append(n.FinalStandings, common.StandingNotification{Rank: rank, DisplayName: fmt.Sprint("Final Player ", rank)})
			}
			pub := NewMatchResultPublisher(h.Client, chats, h.Texts, "testbot")
			if err := pub.sendResult(ctx, n); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 {
				t.Fatalf("want one send, got %v", *calls)
			}
			call := (*calls)[0]
			if plain {
				text := stringValue(call["text"])
				visible, hidden, _ := strings.Cut(text, "<blockquote expandable>")
				if call["__method"] != "sendMessage" || strings.Count(text, "<blockquote expandable><tg-spoiler>") != 2 ||
					!strings.Contains(visible, "General Player 3") || !strings.Contains(visible, "Final Player 3") ||
					strings.Contains(visible, "Player 4") || !strings.Contains(hidden, "Final Player 4") {
					t.Fatalf("unexpected text preview: %v", call)
				}
			} else {
				rich, _ := call["rich_message"].(map[string]any)
				blocks, _ := rich["blocks"].([]any)
				open, folded := 0, 0
				for _, item := range blocks {
					block, _ := item.(map[string]any)
					switch block["type"] {
					case "table":
						cells, _ := block["cells"].([]any)
						if len(cells) != 4 {
							t.Fatalf("expected header plus three visible rows: %v", block)
						}
						open++
					case "details":
						folded++
					}
				}
				if call["__method"] != "sendRichMessage" || open != 2 || folded != 2 {
					t.Fatalf("unexpected rich preview: %v", call)
				}
			}
		})
	}
}

type fullMajorTestChats struct {
	*fakeChats
}

func (fullMajorTestChats) MajorFinalFullLists(context.Context, common.ChatID, common.EventID) (bool, error) {
	return true, nil
}

func (fullMajorTestChats) SetMajorFinalFullLists(context.Context, common.ChatID, common.EventID, bool) (bool, error) {
	return true, nil
}

func TestMajorFullListsPublishFinalFirstWithoutFolding(t *testing.T) {
	for _, plain := range []bool{false, true} {
		t.Run(fmt.Sprint(plain), func(t *testing.T) {
			server, calls := newRecordingServer(t)
			defer server.Close()
			h, chats := newTestHandler(t, server)
			ctx := context.Background()
			id := common.ChatID{Value: -1001}
			if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, Timezone: "UTC", ResultPlainText: plain}); err != nil {
				t.Fatal(err)
			}
			n := common.MatchResultNotification{
				ChatID: id.Value, EventID: common.NewEventID().Value.String(), MajorFinal: true,
				EventName: "Major", FirstTeam: "A", SecondTeam: "B", Score: "2:1",
			}
			for rank := 1; rank <= 4; rank++ {
				n.Standings = append(n.Standings, common.StandingNotification{Rank: rank, DisplayName: fmt.Sprint("General Player ", rank)})
				n.FinalStandings = append(n.FinalStandings, common.StandingNotification{Rank: rank, DisplayName: fmt.Sprint("Final Player ", rank)})
			}
			pub := NewMatchResultPublisher(h.Client, fullMajorTestChats{chats}, h.Texts, "testbot")
			if err := pub.sendResult(ctx, n); err != nil {
				t.Fatal(err)
			}
			if len(*calls) != 1 {
				t.Fatalf("want one send, got %v", *calls)
			}
			call := (*calls)[0]
			if plain {
				text := stringValue(call["text"])
				assertFullMajorOrder(t, text)
				if strings.Contains(text, "<blockquote") {
					t.Fatalf("unexpected collapsed text: %s", text)
				}
				return
			}
			rich, _ := call["rich_message"].(map[string]any)
			blocks, _ := rich["blocks"].([]any)
			for _, item := range blocks {
				if block, ok := item.(map[string]any); ok && block["type"] == "details" {
					t.Fatalf("unexpected collapsed standings: %v", block)
				}
			}
			assertFullMajorOrder(t, fmt.Sprint(blocks))
		})
	}
}

func assertFullMajorOrder(t *testing.T, data string) {
	t.Helper()
	final := strings.Index(data, "Final Player 4")
	general := strings.Index(data, "General Player 4")
	if final < 0 || general < 0 || final >= general {
		t.Fatalf("want full final standings before full general standings: %s", data)
	}
}
