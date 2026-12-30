package telegram

import (
	"context"
	"errors"
	"time"

	"cybersport-predictor/internal/platform/common"
)

type surveyDeliveryStore interface {
	ClaimSurveyDelivery(context.Context, common.OutboxMessage) (string, error)
	ReleaseSurveyDelivery(context.Context, common.OutboxMessage, string) error
}

var errSurveyUnconfirmed = errors.New("survey_unconfirmed")

// Only a definite refusal makes it safe to call sendPoll or sendMessage again.
func sendSurveyOnce(ctx context.Context, store surveyDeliveryStore, event common.OutboxMessage, send func() error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	token, err := store.ClaimSurveyDelivery(ctx, event)
	if err != nil {
		return err
	}
	if token == "" {
		return errSurveyUnconfirmed
	}
	err = send()
	if err == nil {
		return nil
	}
	if !deliveryRefused(err) {
		return errSurveyUnconfirmed
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if releaseErr := store.ReleaseSurveyDelivery(saveCtx, event, token); releaseErr != nil {
		return errSurveyUnconfirmed
	}
	return err
}

func deliveryRefused(err error) bool {
	var unsent *notSentError
	if errors.As(err, &unsent) {
		return true
	}
	var api *APIError
	var deferred *common.DeferredError
	var discarded *common.DiscardedError
	if errors.As(err, &api) {
		switch api.ErrorCode {
		case 400, 401, 403, 404, 429:
			return true
		}
	}
	return errors.As(err, &deferred) || errors.As(err, &discarded)
}
