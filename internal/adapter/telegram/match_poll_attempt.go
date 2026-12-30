package telegram

import (
	"context"
	"encoding/json"
	"time"

	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type matchPollAttempts interface {
	ClaimMatchPoll(context.Context, common.PollID) (string, error)
	RecordMatchPollReceipt(context.Context, common.PollID, string, string, int64, *prediction.Publication) error
	FinishMatchPoll(context.Context, common.PollID, string, bool) error
}

func sendMatchPollOnce(ctx context.Context, store matchPollAttempts, id common.PollID, pub prediction.Publication, send func() (json.RawMessage, error)) (json.RawMessage, error) {
	if store == nil {
		return send()
	}
	token, err := store.ClaimMatchPoll(ctx, id)
	if err != nil {
		return nil, err
	}
	if token == "" {
		return nil, prediction.ErrPollUnconfirmed
	}
	raw, err := send()
	if err != nil {
		if !deliveryRefused(err) {
			return nil, prediction.ErrPollUnconfirmed
		}
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
		defer cancel()
		if store.FinishMatchPoll(cleanup, id, token, false) != nil {
			return nil, prediction.ErrPollUnconfirmed
		}
		return nil, err
	}
	var receipt struct {
		MessageID int64        `json:"message_id"`
		Poll      ElectionPoll `json:"poll"`
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.MessageID <= 0 || receipt.Poll.ID == "" {
		return nil, prediction.ErrPollUnconfirmed
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	snapshot := publicationSnapshot(pub, receipt.Poll)
	if store.RecordMatchPollReceipt(persist, id, token, receipt.Poll.ID, receipt.MessageID, snapshot) != nil {
		return nil, prediction.ErrPollUnconfirmed
	}
	if store.FinishMatchPoll(ctx, id, token, true) != nil {
		return nil, prediction.ErrPollUnconfirmed
	}
	return raw, nil
}

func publicationSnapshot(pub prediction.Publication, sent ElectionPoll) *prediction.Publication {
	var snapshot *prediction.Publication
	labels := make([]map[string]string, len(pub.Options))
	for i, o := range pub.Options {
		labels[i] = map[string]string{"text": pub.Odds.Label(o.Score)}
	}
	if ids := pollOptionIDs(labels, sent.Options); len(ids) > 0 && !sent.IsClosed && !sent.Multiple && (sent.Anonymous == nil || !*sent.Anonymous) {
		pub.Options = append([]prediction.Option(nil), pub.Options...)
		for i, key := range ids {
			pub.Options[i].PersistentID = key
		}
		snapshot = &pub
	}
	return snapshot
}
