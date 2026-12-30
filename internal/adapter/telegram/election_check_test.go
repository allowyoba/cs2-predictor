package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/election"
	"cybersport-predictor/internal/platform/common"
)

type electionCheckStore struct {
	ballot *election.Ballot
	counts []int
}

func (s *electionCheckStore) BeginElectionCheck(_ context.Context, poll string, id common.ChatID, msg int64, topic *int64) (*election.Ballot, error) {
	b := s.ballot
	if b == nil || b.PollID != poll || b.ChatID != id.Value || b.MessageID != msg || topic == nil || *topic != *b.TopicID || s.counts != nil {
		return nil, nil
	}
	return b, nil
}

func (s *electionCheckStore) CompleteElectionCheck(_ context.Context, b election.Ballot, counts []int) (bool, error) {
	if s.counts != nil || b.PollID != s.ballot.PollID {
		return false, nil
	}
	s.counts = counts
	return true, nil
}

const annualEdit = `{"message_id":42,"message_thread_id":9,"chat":{"type":"supergroup","id":-111},"edit_date":150,
 "poll":{"type":"regular","id":"ballot","question":"🏆 Player of the Year · 2026","is_closed":true,"is_anonymous":true,"allows_multiple_answers":false,
 "total_voter_count":3,"options":[{"text":"B · Test","voter_count":2},{"text":"A · Test","voter_count":1}]}}`

func TestAnnualPollEditRequiresConfirmedBallot(t *testing.T) {
	empty := strings.NewReplacer(`"voter_count":1`, `"voter_count":0`, `"voter_count":2`, `"voter_count":0`, `"total_voter_count":3`, `"total_voter_count":0`).Replace(annualEdit)
	for name, body := range map[string]string{
		"valid":      annualEdit,
		"empty":      empty,
		"incomplete": strings.Replace(annualEdit, `"total_voter_count":3`, `"total_voter_count":4`, 1),
		"renamed":    strings.Replace(annualEdit, "A · Test", "A · Other", 1),
		"repeat":     strings.Replace(annualEdit, "B · Test", "A · Test", 1),
		"year":       strings.Replace(annualEdit, "2026", "2027", 1),
		"topic":      strings.Replace(annualEdit, `"message_thread_id":9`, `"message_thread_id":8`, 1),
		"multiple":   strings.Replace(annualEdit, `"allows_multiple_answers":false`, `"allows_multiple_answers":true`, 1),
		"open":       strings.Replace(annualEdit, `"is_closed":true`, `"is_closed":false`, 1),
		"old":        strings.Replace(annualEdit, `"edit_date":150`, `"edit_date":99`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			var calls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch calls.Add(1) {
				case 1:
					if !strings.HasSuffix(r.URL.Path, "/stopPoll") {
						t.Error("expected stopPoll")
					}
					_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"poll can't be stopped"}`)
				case 2:
					var req struct {
						Markup InlineKeyboard `json:"reply_markup"`
					}
					if !strings.HasSuffix(r.URL.Path, "/editMessageReplyMarkup") || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Markup.InlineKeyboard) != 1 {
						t.Error("expected recovery button")
					}
					_, _ = io.WriteString(w, `{"ok":true,"result":`+body+`}`)
				case 3:
					var req struct {
						Markup InlineKeyboard `json:"reply_markup"`
					}
					if !strings.HasSuffix(r.URL.Path, "/editMessageReplyMarkup") || json.NewDecoder(r.Body).Decode(&req) != nil || len(req.Markup.InlineKeyboard) != 0 {
						t.Error("expected keyboard cleanup")
					}
					_, _ = io.WriteString(w, `{"ok":false,"error_code":400,"description":"message is not modified"}`)
				default:
					t.Error("duplicate call")
				}
			}))
			defer server.Close()
			h, chats := newTestHandler(t, server)
			b, _ := ballotFixture(t)
			topic := int64(9)
			b.TopicID, b.Deadline = &topic, time.Unix(100, 0)
			store := &electionCheckStore{ballot: &b}
			p := &SurveyCheckPublisher{Client: h.Client, Chats: chats, Elections: store, Texts: h.Texts}
			event := common.OutboxMessage{Type: "telegram.annual-election-check", AggregateID: b.PollID, Payload: `{"chatId":-111,"messageId":42,"topic":9}`}
			if !p.Supports(event.Type) {
				t.Fatal("check unsupported")
			}
			if err := p.Publish(t.Context(), event); err != nil {
				t.Fatal(err)
			}
			if name == "valid" {
				if err := p.Publish(t.Context(), event); err != nil || calls.Load() != 3 || !slices.Equal(store.counts, []int{1, 2}) {
					t.Fatal("wrong tally or duplicate delivery", err)
				}
			} else if store.counts != nil || calls.Load() != 2 {
				t.Fatal("unconfirmed ballot accepted")
			}
		})
	}
}

func TestAnnualCheckOnStopAndTransportErrors(t *testing.T) {
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/stopPoll") {
			t.Error("unexpected message edit")
		}
		switch calls.Add(1) {
		case 1:
			_, _ = io.WriteString(w, `{"ok":false,"error_code":429,"parameters":{"retry_after":2},"description":"rate limited"}`)
		case 2:
			_, _ = io.WriteString(w, `{"ok":false,"error_code":500,"description":"private test detail"}`)
		case 3:
			_, _ = io.WriteString(w, `{"ok":false,"error_code":403,"description":"access denied"}`)
		case 4:
			_, _ = io.WriteString(w, `{"ok":true,"result":{"id":"ballot","is_anonymous":true,"is_closed":true,"total_voter_count":0,"options":[{"text":"A · Test","voter_count":0},{"text":"B · Test","voter_count":0}]}}`)
		default:
			t.Error("duplicate stop")
		}
	}))
	defer server.Close()
	h, chats := newTestHandler(t, server)
	b, _ := ballotFixture(t)
	topic := int64(9)
	b.TopicID = &topic
	store := &electionCheckStore{ballot: &b}
	p := &SurveyCheckPublisher{Client: h.Client, Chats: chats, Elections: store, Texts: h.Texts}
	e := common.OutboxMessage{Type: "telegram.annual-election-check", AggregateID: b.PollID, Payload: `{"chatId":-111,"messageId":42,"topic":9}`}
	ctx := common.WithQueuedDelivery(t.Context())
	var wait *common.DeferredError
	var discard *common.DiscardedError
	if !errors.As(p.Publish(ctx, e), &wait) || !wait.HoldRecipient {
		t.Fatal("rate limit not deferred")
	}
	if err := p.Publish(ctx, e); err == nil || err.Error() != "telegram_500" {
		t.Fatal("unclassified response")
	}
	if !errors.As(p.Publish(ctx, e), &discard) || discard.Reason != "unavailable" || store.counts != nil {
		t.Fatal("unexpected refusal")
	}
	if err := p.Publish(ctx, e); err != nil || !slices.Equal(store.counts, []int{0, 0}) || calls.Load() != 4 {
		t.Fatal("empty confirmed tally was lost", err)
	}
}
