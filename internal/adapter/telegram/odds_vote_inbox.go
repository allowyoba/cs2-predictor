package telegram

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

type oddsVoteInbox interface {
	EnqueueOddsVote(context.Context, int64, int64, uuid.UUID, common.ChatID, prediction.Vote) error
	ApplyOddsVote(context.Context, int64, int64) error
}

type oddsVoteLease struct {
	botID, updateID int64
	token           uuid.UUID
	committed       bool
}

func oddsVoteCallback(cb *CallbackQuery) bool {
	if cb == nil || cb.Data == nil {
		return false
	}
	_, action := splitCallbackScope(*cb.Data)
	return strings.HasPrefix(action, "odds:vote:")
}

func attachOddsLease(update *Update, botID int64, token uuid.UUID) *oddsVoteLease {
	if botID <= 0 || !oddsVoteCallback(update.CallbackQuery) || update.Message != nil || update.PollAnswer != nil || update.Poll != nil || update.MyChatMember != nil || update.PreCheckoutQuery != nil || update.WidgetQuery != nil || update.SharedWidgetQuery != nil {
		return nil
	}
	lease := &oddsVoteLease{botID: botID, updateID: update.UpdateID, token: token}
	cb := *update.CallbackQuery
	cb.oddsLease = lease
	update.CallbackQuery = &cb
	return lease
}

func saveContestVote(ctx context.Context, store oddsContestStore, lease *oddsVoteLease, chat common.ChatID, v prediction.Vote) error {
	if lease == nil {
		return store.SaveOddsVote(ctx, chat, v)
	}
	inbox, ok := store.(oddsVoteInbox)
	if !ok {
		return errors.New("odds vote inbox unavailable")
	}
	if err := inbox.EnqueueOddsVote(ctx, lease.botID, lease.updateID, lease.token, chat, v); err != nil {
		return err
	}
	lease.committed = true
	fast, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	return inbox.ApplyOddsVote(fast, lease.botID, lease.updateID)
}
