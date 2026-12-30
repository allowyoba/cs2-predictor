package telegram

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/oddsmodel"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type testPreviews struct {
	q      *prediction.OddsSnapshot
	notice *int64
	calls  int
	game   competition.GameCode
}

func (s *testPreviews) FreezePreview(context.Context, prediction.Poll, competition.Match, bool) (*prediction.OddsSnapshot, error) {
	s.calls++
	return s.q, nil
}
func (s *testPreviews) PendingMarketNotice(context.Context, common.PollID, time.Time) (*prediction.OddsSnapshot, error) {
	if s.notice != nil {
		return nil, nil
	}
	return s.q, nil
}
func (s *testPreviews) MarkMarketPreview(_ context.Context, _ common.PollID, id int64) error {
	s.notice = &id
	return nil
}
func (s *testPreviews) EstimateForPoll(_ context.Context, _ common.PollID, _ competition.Match, game competition.GameCode) (*oddsmodel.Snapshot, error) {
	s.game = game
	return &oddsmodel.Snapshot{Probabilities: map[string]float64{"1:0": 0.8, "0:1": 0.2}}, nil
}

func TestMarketPreviewSwitchesAndLateNotice(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	now := time.Now().UTC()
	format, _ := competition.NewSeriesFormat(competition.BestOf, 1)
	store := &testPreviews{q: &prediction.OddsSnapshot{Bookmaker: "test & book", FixtureID: "test", Prices: map[string]int{"1:0": 135, "0:1": 400}, FormatKind: format.Kind, FormatSize: format.Size, ObservedAt: now}}
	gateway := &PollGateway{chats: chats, texts: h.Texts, InternalOdds: store, Market: store}
	id := common.ChatID{Value: -812}
	chats.settings[id.Value] = chat.Settings{ChatID: id, Active: true, Locale: common.LocaleEN}
	msg := int64(33)
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: id, ClosesAt: now.Add(time.Hour), Status: prediction.PollOpen, TelegramMessageID: &msg}
	for i, s := range format.PossibleScores() {
		poll.Options = append(poll.Options, prediction.Option{Index: i, Score: s})
	}
	text := func() string {
		prefs, err := gateway.pollPreferences(t.Context(), poll.ChatID)
		if err != nil {
			t.Fatal(err)
		}
		return gateway.previewDescription(t.Context(), poll, competition.Match{Format: format}, competition.GameCS2, common.LocaleEN, "details", prefs)
	}
	toggle := func(k common.ChatNotificationKind, v bool) {
		t.Helper()
		if err := chats.SetNotifyEnabled(t.Context(), common.ScopeChat, id.Value, string(k), v); err != nil {
			t.Fatal(err)
		}
	}
	if text() != "details" || store.calls > 0 {
		t.Fatal("previews must be opt-in")
	}
	toggle(common.ChatMarketOdds, true)
	if s := text(); !strings.Contains(s, "test &amp; book") || !strings.Contains(s, "1:0 1.35") || strings.Contains(s, "1.25") {
		t.Fatal("market preview")
	}
	toggle(common.ChatModelOdds, true)
	if s := text(); !strings.Contains(s, "1:0 1.25") || !strings.Contains(s, "1:0 1.35") {
		t.Fatal("both sources")
	}
	if line := gateway.internalOddsLine(t.Context(), poll, competition.Match{Format: format}, competition.GameDota2, common.LocaleEN); store.game != competition.GameDota2 || !strings.Contains(line, "1.25") {
		t.Fatal("missing Dota preview")
	}
	store.q.ObservedAt = poll.ClosesAt
	if strings.Contains(text(), "1.35") {
		t.Fatal("late price displayed")
	}
	store.q.ObservedAt = now
	toggle(common.ChatMarketOdds, false)
	if s := text(); !strings.Contains(s, "1:0 1.25") || strings.Contains(s, "1.35") {
		t.Fatal("internal only")
	}
	toggle(common.ChatMarketOdds, true)

	policies := &oddsModesStore{poll: &poll}
	pub := OddsNoticePublisher{Client: h.Client, Clock: common.FixedClock(now), Chats: chats, Texts: h.Texts, Polls: policies, Store: policies, Market: store}
	raw, _ := json.Marshal(prediction.OddsNotice{PollID: poll.ID.Value.String(), ChatID: id.Value, Market: true})
	send := func() {
		t.Helper()
		if err := pub.Publish(t.Context(), common.OutboxMessage{Payload: string(raw)}); err != nil {
			t.Fatal(err)
		}
	}
	send()
	if len(*calls) != 0 {
		t.Fatal("follow-up was not enabled")
	}
	toggle(common.ChatMarketLate, true)
	send()
	send()
	if len(*calls) != 1 || store.notice == nil || policies.notice != nil || poll.Odds != nil || poll.OddsMode != "" {
		t.Fatal("notice replay or policy side effect")
	}
	if !strings.Contains(stringValue((*calls)[0]["text"]), "1.35") {
		t.Fatal("prices missing")
	}
}

func TestPollDescriptionRetainsCompleteHTML(t *testing.T) {
	text := pollDescription("Prices\n<b>" + strings.Repeat("Б", 1100) + "</b>")
	if text != "Prices…" {
		t.Fatal("partially truncated HTML")
	}
}
