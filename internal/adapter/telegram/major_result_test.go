package telegram

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/scoring"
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

type majorLayoutTestChats struct {
	*fakeChats
	layout scoring.MajorFinalLayout
}

func (c majorLayoutTestChats) MajorFinalLayout(context.Context, common.ChatID, common.EventID) (scoring.MajorFinalLayout, error) {
	return c.layout, nil
}

func (majorLayoutTestChats) SetMajorFinalLayout(context.Context, common.ChatID, common.EventID, scoring.MajorFinalLayout) (bool, error) {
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
			pub := NewMatchResultPublisher(h.Client, majorLayoutTestChats{chats, scoring.MajorFinalFull}, h.Texts, "testbot")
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

func TestMajorFocusShowsFullFinalAndFoldsWholeMajor(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	ctx := context.Background()
	id := common.ChatID{Value: -1001}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN, Timezone: "UTC", ResultPlainText: true}); err != nil {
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
	pub := NewMatchResultPublisher(h.Client, majorLayoutTestChats{chats, scoring.MajorFinalFocus}, h.Texts, "testbot")
	if err := pub.sendResult(ctx, n); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || (*calls)[0]["__method"] != "sendRichMessage" {
		t.Fatalf("want exactly one rich post: %v", *calls)
	}
	rich := (*calls)[0]["rich_message"].(map[string]any)
	blocks := rich["blocks"].([]any)
	var open, folded int
	for _, item := range blocks {
		block := item.(map[string]any)
		switch block["type"] {
		case "table":
			if folded != 0 || !strings.Contains(fmt.Sprint(block), "Final Player 4") || strings.Contains(fmt.Sprint(block), "General Player") {
				t.Fatalf("want complete final table before the folded one: %v", block)
			}
			open++
		case "details":
			if open != 1 || block["summary"] != h.Texts.Get("major.all", common.LocaleEN) ||
				!strings.Contains(fmt.Sprint(block), "General Player 1") || !strings.Contains(fmt.Sprint(block), "General Player 4") {
				t.Fatalf("unexpected overall fold: %v", block)
			}
			folded++
		}
	}
	if open != 1 || folded != 1 {
		t.Fatalf("want an open and a folded table: %v", blocks)
	}
}
