package telegram

import (
	"context"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/platform/common"
)

type standingsPublisher struct {
	Cards    *CardManager
	Receipts common.PublishedPostStore
	client   *Client
	chats    chat.Repository
	texts    *Texts
}

func (p *standingsPublisher) publishDigest(ctx context.Context, event common.OutboxMessage, kind, key string, revision int64, payload map[string]any, blocks []any, locale common.LocaleCode) error {
	allowed := func() (bool, error) {
		guard, ok := p.chats.(interface {
			DigestCurrent(context.Context, int64, string, string, int64) (bool, error)
		})
		if !ok {
			return true, nil
		}
		return guard.DigestCurrent(ctx, chatIDFromPayload(payload), kind, key, revision)
	}
	return p.publishStandings(ctx, event, "digest:"+kind+":"+key, payload, blocks, locale, allowed)
}

func (p *EventFinishedPublisher) publishTable(ctx context.Context, event common.OutboxMessage, n common.EventFinishedNotification, locale common.LocaleCode, payload map[string]any, blocks []any) error {
	var key string
	var allowed func() (bool, error)
	if event.AggregateType == "EVENT" {
		if n.EventID != "" {
			id, err := uuid.Parse(n.EventID)
			if err != nil || id == uuid.Nil || id.String() != event.AggregateID {
				return &common.DiscardedError{Reason: "tournament reference mismatch"}
			}
			key = "event:" + id.String()
		}
		allowed = func() (bool, error) {
			switches, ok := p.chats.(common.NotifySwitchboard)
			if !ok {
				return false, nil
			}
			return switches.NotifyEnabled(ctx, common.ScopeChat, n.ChatID, string(common.ChatNotifyEventFinished))
		}
	}
	// A requested replay has its own receipt but never replaces the automatic table.
	return p.publishStandings(ctx, event, key, payload, blocks, locale, allowed)
}

func (p *standingsPublisher) publishStandings(ctx context.Context, event common.OutboxMessage, key string, payload map[string]any, blocks []any, locale common.LocaleCode, allowed func() (bool, error)) error {
	deliveryKey := event.ID.String()
	if p.Receipts != nil {
		if raw, err := p.Receipts.Delivery(ctx, deliveryKey); err != nil || raw != nil {
			return err
		}
	}
	if allowed != nil {
		current, err := allowed()
		if err != nil {
			return err
		}
		if !current {
			return &common.DiscardedError{Reason: "standings disabled or superseded"}
		}
	}
	post := common.PublishedPost{ChatID: chatIDFromPayload(payload), TopicID: postTopic(payload), Key: key}
	if p.Receipts != nil && key != "" {
		var err error
		post, err = p.Receipts.FindPost(ctx, post)
		if err != nil {
			return err
		}
	}
	if post.MessageID > 0 {
		note := p.texts.Get("digest.updated", locale)
		payload["text"] = note + "\n" + stringValue(payload["text"])
		if len(blocks) > 0 {
			blocks = append([]any{richParagraph(note)}, blocks...)
		}
	}
	if len(blocks) > 0 {
		ctx = richContext(ctx, blocks)
	}
	if err := publishPost(ctx, p.client, p.chats, payload, &post); err != nil || p.Receipts == nil {
		return err
	}
	receiptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return p.Receipts.SavePostDelivery(receiptCtx, deliveryKey, post)
}
