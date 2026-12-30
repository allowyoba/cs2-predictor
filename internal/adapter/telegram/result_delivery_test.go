package telegram

import (
	"context"
	"cybersport-predictor/internal/platform/common"
	"encoding/json"
	"errors"
	"github.com/google/uuid"
	"testing"
)

type deliveryReceiptFake struct {
	raw    json.RawMessage
	unpins int
}

func (f *deliveryReceiptFake) Delivery(context.Context, string) (json.RawMessage, error) {
	return f.raw, nil
}
func (f *deliveryReceiptFake) SaveDelivery(ctx context.Context, _ string, raw json.RawMessage) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	f.raw = raw
	return nil
}
func (f *deliveryReceiptFake) QueueUnpin(context.Context, int64, *int64) error {
	f.unpins++
	if f.unpins == 1 {
		return errors.New("queue unavailable")
	}
	return nil
}
func TestResultRetryDoesNotResendWhenUnpinQueueFails(t *testing.T) {
	server, calls := newRecordingServer(t)
	defer server.Close()
	h, chats := newTestHandler(t, server)
	receipt := &deliveryReceiptFake{}
	p := NewMatchResultPublisher(h.Client, chats, h.Texts, "")
	p.Receipts = receipt
	p.PinQueue = receipt
	id := int64(7)
	raw, err := json.Marshal(common.MatchResultNotification{ChatID: -100, ReplyToMessageID: &id, FirstTeam: "A", SecondTeam: "B", Score: "2:1"})
	if err != nil {
		t.Fatal(err)
	}
	message := common.OutboxMessage{ID: uuid.New(), Payload: string(raw)}
	if err := p.Publish(context.Background(), message); err == nil {
		t.Fatal("expected queue failure")
	}
	if err := p.Publish(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	if len(*calls) != 1 || receipt.unpins != 2 {
		t.Fatalf("result was resent: %v attempts=%d", *calls, receipt.unpins)
	}
}

func TestResultReceiptSurvivesCancellationAfterSend(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	receipt := &deliveryReceiptFake{}
	p := MatchResultPublisher{Receipts: receipt, PinQueue: receipt}
	if err := p.finishResult(ctx, "result", common.MatchResultNotification{}, common.PublishedPost{}); err == nil {
		t.Fatal("expected queue failure")
	}
	if receipt.raw == nil {
		t.Fatal("delivery receipt was not saved")
	}
}
