package telegram

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type resultInspection struct {
	common.DeadLetterStore
	sample common.DeliveryHealth
	reads  int
}

func (r *resultInspection) DeliveryHealth() (common.DeliveryHealth, bool) { return r.sample, true }
func (r *resultInspection) DeliveryIssues(_ context.Context, id common.ChatID, offset, limit int) ([]common.DeliveryIssue, error) {
	r.reads++
	if offset != 0 {
		return nil, nil
	}
	records := make([]common.DeliveryIssue, limit)
	msg, topic := int64(44), int64(7)
	for i := range records {
		records[i] = common.DeliveryIssue{First: "<A>", Second: "B", Reason: "review", Link: common.TelegramMessageURL(id.Value, &msg, &topic)}
	}
	return records, nil
}

func TestDeliveryViewRequiresPrivateOperatorAndFreshData(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, _ := newTestHandler(t, server)
	user := common.UserID{Value: 42}
	fake := &resultInspection{sample: common.DeliveryHealth{At: h.Clock.Now(), Published: 1000, Late: 1, DetectionSamples: 7, DetectionP95: 24, Votes: 875, MissingVotes: 12, AwardErrors: 31}}
	h.DeliveryHealth = fake
	target := sendTarget(common.ChatID(user), nil)
	if err := h.deliveryView(t.Context(), target, user, common.LocaleEN); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("ordinary participant read status")
	}
	h.TeamMatchOperatorChatIDs = []int64{user.Value}
	if err := h.deliveryView(t.Context(), sendTarget(common.ChatID{Value: -42}, nil), user, common.LocaleEN); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("group read status")
	}
	for _, locale := range []common.LocaleCode{common.LocaleEN, common.LocaleRU} {
		if err := h.deliveryView(t.Context(), target, user, locale); err != nil {
			t.Fatal(err)
		}
		body := (*calls)[len(*calls)-1]["text"].(string)
		if !strings.Contains(body, "875") || !strings.Contains(body, "· 12") || !strings.Contains(body, "· 31") {
			t.Fatal("missing vote integrity information")
		}
		if !strings.Contains(strings.ReplaceAll(body, ",", "."), "99.90%") || !strings.Contains(body, "24 ") || !strings.Contains(body, "p95 · —") || strings.Contains(body, "delivery.") {
			t.Fatal("misleading sample")
		}
	}
	fake.sample.At = fake.sample.At.Add(-4 * time.Minute)
	if err := h.deliveryView(t.Context(), target, user, common.LocaleEN); err != nil {
		t.Fatal(err)
	}
	if strings.Contains((*calls)[len(*calls)-1]["text"].(string), "p95") {
		t.Fatal("stale data")
	}
}

func TestDeliveryIssuePagesFollowManagedScope(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	user := common.UserID{Value: 42}
	group := common.ChatID{Value: -1000000000883}
	target := sendTarget(common.ChatID(user), nil)
	fake := &resultInspection{}
	h.DeadLetters = fake
	roles := membershipByGroup{group: chat.RoleAdministrator}
	chats.settings[group.Value] = chat.Settings{ChatID: group, Active: true, Title: "<group>"}
	if err := chats.SetDMSession(t.Context(), user, group); err != nil {
		t.Fatal(err)
	}
	h.Authorization = chat.NewAuthorizationService(chats, roles)
	read := func(data string) error { return h.deliveryIssues(t.Context(), target, user, common.LocaleRU, data) }
	if err := read("list"); !errors.Is(err, chat.ErrAccessDenied) {
		t.Fatal("group admin saw operator data")
	}
	h.TeamMatchOperatorChatIDs = []int64{user.Value}
	if err := read("list"); err != nil {
		t.Fatal(err)
	}
	call := (*calls)[len(*calls)-1]
	if strings.Contains(call["text"].(string), "<A>") || strings.Contains(call["text"].(string), "<group>") {
		t.Fatal("markup injection")
	}
	page := strconv.FormatInt(group.Value, 36) + ":1"
	keys, _ := json.Marshal(call["reply_markup"])
	if !strings.Contains(string(keys), "ops:delivery:"+page) || !strings.Contains(string(keys), "/883/7/44") {
		t.Fatal("incorrect topic or page")
	}
	if err := read(page); err != nil {
		t.Fatal(err)
	}
	for _, data := range []string{"-1:0", "bad", strings.TrimSuffix(page, "1") + "-1"} {
		if err := read(data); !errors.Is(err, chat.ErrAccessDenied) {
			t.Fatal("invalid group stamp accepted")
		}
	}
	roles[group] = chat.RoleLeft
	if err := read(page); !errors.Is(err, chat.ErrAccessDenied) || fake.reads != 2 {
		t.Fatal("revoked group access bypassed")
	}
}
