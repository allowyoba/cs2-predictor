package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type digestDestination struct {
	*fakeChats
	kind, period string
	revision     int64
	enabled      bool
}

func (d *digestDestination) DigestCurrent(_ context.Context, id int64, kind, key string, revision int64) (bool, error) {
	return d.enabled && id == -7 && d.kind == kind && d.period == key && d.revision == revision, nil
}

func TestDigestEditsItsPeriodOnceAndRechecksSubscription(t *testing.T) {
	for _, tc := range []struct{ kind, period string }{{"MONTHLY", "2026-03"}, {"ANNUAL", "2026"}} {
		t.Run(tc.kind, func(t *testing.T) {
			srv, calls := newRecordingServer(t)
			defer srv.Close()
			h, chats := newTestHandler(t, srv)
			ctx := context.Background()
			if _, err := chats.Save(ctx, chat.Settings{ChatID: common.ChatID{Value: -7}, Locale: common.LocaleEN, Active: true}); err != nil {
				t.Fatal(err)
			}
			destination := &digestDestination{fakeChats: chats, kind: tc.kind, period: tc.period, enabled: true}
			store := &postStoreStub{receipts: map[string]bool{}}
			monthly := NewMonthlyDigestPublisher(h.Client, destination, h.Texts)
			annual := NewAnnualDigestPublisher(h.Client, destination, h.Texts)
			monthly.Receipts, annual.Receipts = store, store
			topic := int64(19)
			for rev := int64(1); rev <= 3; rev++ {
				destination.revision = rev
				destination.enabled = rev != 3
				rows := []common.DigestStanding{{DisplayName: "Player", Rank: 1, Points: int(rev * 100)}}
				var pub common.OutboxPublisher = monthly
				var notification any = common.MonthlyDigestNotification{Revision: rev, ChatID: -7, TopicID: &topic, Year: 2026, Month: 3, MonthStandings: rows, YearStandings: rows}
				if tc.kind == "ANNUAL" {
					pub = annual
					notification = common.AnnualDigestNotification{Revision: rev, ChatID: -7, TopicID: &topic, Year: 2026, DecemberStandings: rows, YearStandings: rows}
				}
				raw, err := json.Marshal(notification)
				if err != nil {
					t.Fatal(err)
				}
				event := common.OutboxMessage{ID: uuid.New(), Payload: string(raw)}
				for range 2 {
					err = pub.Publish(ctx, event)
					var discarded *common.DiscardedError
					if destination.enabled && err != nil || !destination.enabled && !errors.As(err, &discarded) {
						t.Fatalf("revision %d returned %T", rev, err)
					}
				}
			}
			if len(*calls) != 2 || len(store.receipts) != 2 || store.post.TopicID != topic || store.post.Key != "digest:"+tc.kind+":"+tc.period {
				t.Fatal("incorrect period, duplicate or disabled delivery")
			}
			edit := (*calls)[1]
			body, _ := json.Marshal(edit)
			if edit["__method"] != "editMessageText" || edit["message_id"] != float64(1) || !strings.Contains(string(body), "Standings updated") || !strings.Contains(string(body), "200") {
				t.Fatal("missing updated standings on original message")
			}
		})
	}
}
