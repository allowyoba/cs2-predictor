package telegram

import (
	"context"
	"encoding/json"
	"time"

	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
)

type matchPollAttempts interface {
	ClaimMatchPoll(context.Context, common.PollID) (string, error)
	RecordMatchPollReceipt(context.Context, common.PollID, string, string, int64) error
	FinishMatchPoll(context.Context, common.PollID, string, bool) error
}

func sendMatchPollOnce(ctx context.Context, store matchPollAttempts, id common.PollID, send func() (json.RawMessage, error)) (json.RawMessage, error) {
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
		MessageID int64 `json:"message_id"`
		Poll      struct {
			ID string `json:"id"`
		} `json:"poll"`
	}
	if json.Unmarshal(raw, &receipt) != nil || receipt.MessageID <= 0 || receipt.Poll.ID == "" {
		return nil, prediction.ErrPollUnconfirmed
	}
	persist, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if store.RecordMatchPollReceipt(persist, id, token, receipt.Poll.ID, receipt.MessageID) != nil {
		return nil, prediction.ErrPollUnconfirmed
	}
	if store.FinishMatchPoll(ctx, id, token, true) != nil {
		return nil, prediction.ErrPollUnconfirmed
	}
	return raw, nil
}
