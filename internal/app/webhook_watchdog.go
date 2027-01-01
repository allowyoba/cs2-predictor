package app

import (
	"context"
	"log/slog"
	"slices"
	"time"

	"cybersport-predictor/internal/platform/common"
)

// WebhookWatchdog checks whether Telegram can still deliver updates. Readiness and
// provider health alone won't catch DNS, TLS or proxy failures on that path.
//
// Alert on errors that are still happening, not an isolated delivery failure during a
// deploy.
type WebhookWatchdog struct {
	Inspector common.WebhookInspector
	Alerter   *AdminAlerter
	Metrics   *Metrics
	Clock     common.Clock
	Log       *slog.Logger
	// PendingThreshold is how many updates Telegram may be holding before
	// that alone counts as broken, whatever the error history says.
	// Backlogs clear in seconds when delivery works.
	PendingThreshold int

	lastErrorAt time.Time
	// consecutive counts checks that each saw a NEWER failure than the one
	// before, i.e. delivery is failing continuously rather than having
	// failed once during a restart.
	consecutive int
	broken      bool
}

// WebhookFailuresBeforeAlert is how many consecutive checks must each see a
// new delivery failure before the administrators hear about it. Two, with
// the check running every few minutes, distinguishes "the bot restarted"
// from "Telegram cannot reach us".
const WebhookFailuresBeforeAlert = 2

func (w *WebhookWatchdog) Check(ctx context.Context) {
	info, err := w.Inspector.WebhookInfo(ctx)
	if err != nil {
		// Telegram itself being unreachable is a different problem, and
		// one the provider health path already reports on.
		w.Log.Warn("webhook status check failed", "reason", common.OperationalFailure(err))
		return
	}
	missingPollUpdates := w.recordSubscription(info)

	if info.LastErrorAt.After(w.lastErrorAt) {
		if !w.lastErrorAt.IsZero() {
			w.consecutive++
		} else {
			// First observation: there is no way to tell an error from ten
			// minutes ago apart from one from ten days ago being reported
			// for the first time, so start counting rather than alerting.
			w.consecutive = 1
		}
		w.lastErrorAt = info.LastErrorAt
	} else {
		w.consecutive = 0
	}

	backlogged := w.PendingThreshold > 0 && info.PendingUpdateCount >= w.PendingThreshold
	if missingPollUpdates {
		info.LastErrorMessage = "Webhook allowed_updates must include poll and poll_answer"
	}
	failing := missingPollUpdates || backlogged || w.consecutive >= WebhookFailuresBeforeAlert
	switch {
	case failing && !w.broken:
		w.broken = true
		w.Log.Error("telegram cannot deliver updates to this bot",
			"pending", info.PendingUpdateCount, "missingPollUpdates", missingPollUpdates)
		if w.Alerter != nil {
			w.Alerter.WebhookBroken(ctx, info.PendingUpdateCount, info.LastErrorMessage)
		}
	case !failing && w.broken:
		w.broken = false
		w.Log.Info("telegram webhook delivery recovered")
		if w.Alerter != nil {
			w.Alerter.WebhookRecovered(ctx)
		}
	}
	if w.Metrics != nil {
		w.Metrics.WebhookState.WithLabelValues("failing").Set(boolGauge(w.broken))
	}
}

func boolGauge(b bool) float64 {
	if b {
		return 1
	}
	return 0
}

func (w *WebhookWatchdog) recordSubscription(info common.WebhookInfo) bool {
	missing := len(info.AllowedUpdates) > 0 && (!slices.Contains(info.AllowedUpdates, "poll") || !slices.Contains(info.AllowedUpdates, "poll_answer"))
	if w.Metrics != nil {
		w.Metrics.WebhookState.WithLabelValues("missing_poll_updates").Set(boolGauge(missing))
		w.Metrics.WebhookState.WithLabelValues("pending_updates").Set(float64(info.PendingUpdateCount))
	}
	return missing
}
