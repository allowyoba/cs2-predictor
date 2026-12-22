package telegram

import (
	"context"
	"time"

	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/platform/common"
)

func publishDigest(ctx context.Context, client *Client, chats chat.Repository, receipts common.PublishedPostStore, event common.OutboxMessage, kind, key string, revision int64, payload map[string]any, blocks []any, texts *Texts, locale common.LocaleCode) error {
	if receipts == nil {
		return sendToChat(richContext(ctx, blocks), client, chats, payload)
	}
	deliveryKey := event.ID.String()
	if raw, err := receipts.Delivery(ctx, deliveryKey); err != nil || raw != nil {
		return err
	}
	target := common.PublishedPost{ChatID: chatIDFromPayload(payload), TopicID: postTopic(payload), Key: "digest:" + kind + ":" + key}
	if guard, ok := chats.(interface {
		DigestCurrent(context.Context, int64, string, string, int64) (bool, error)
	}); ok {
		current, err := guard.DigestCurrent(ctx, target.ChatID, kind, key, revision)
		if err != nil {
			return err
		}
		if !current {
			return &common.DiscardedError{Reason: "digest disabled or superseded"}
		}
	}
	post, err := receipts.FindPost(ctx, target)
	if err != nil {
		return err
	}
	if post.MessageID > 0 {
		note := texts.Get("digest.updated", locale)
		payload["text"] = note + "\n" + stringValue(payload["text"])
		blocks = append([]any{richParagraph(note)}, blocks...)
	}
	if err := publishPost(richContext(ctx, blocks), client, chats, payload, &post); err != nil {
		return err
	}
	receiptCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	return receipts.SavePostDelivery(receiptCtx, deliveryKey, post)
}
