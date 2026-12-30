//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"log/slog"
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/platform/common"
)

type releaseAlertSwitches struct {
	common.NotifySwitchboard
	fail bool
}

func (s *releaseAlertSwitches) NotifyEnabled(_ context.Context, _ common.NotifyScope, subject int64, _ string) (bool, error) {
	if s.fail && subject == 20 {
		return false, errors.New("temporary preference lookup failure")
	}
	return true, nil
}

func TestReleaseAnnouncementRetriesAfterPartialFanOut(t *testing.T) {
	pool, ctx := newTestPool(t)
	switches := &releaseAlertSwitches{fail: true}
	alerter := &app.AdminAlerter{
		Releases: pg.NewEnrichmentRepository(pool), Outbox: pg.NewOutbox(pool),
		Switches: switches, ChatIDs: []int64{10, 20}, Log: slog.Default(),
		RunTx: func(ctx context.Context, fn func(context.Context) error) error {
			return pg.RunInTx(ctx, pool, fn)
		},
	}
	const version, commit = "test-release-fan-out", "partial-failure"
	assertQueued := func(want int) {
		t.Helper()
		var count int
		err := pool.QueryRow(ctx, `SELECT count(*) FROM outbox_event
			WHERE aggregate_type = 'RELEASE' AND aggregate_id = $1`, version+"-"+commit).Scan(&count)
		if err != nil || count != want {
			t.Fatalf("queued alerts = %d, want %d (error: %v)", count, want, err)
		}
	}
	if err := alerter.AnnounceRelease(ctx, version, commit); err == nil {
		t.Fatal("expected failure during fan-out")
	}
	assertQueued(0)
	switches.fail = false
	if err := alerter.AnnounceRelease(ctx, version, commit); err != nil {
		t.Fatal(err)
	}
	assertQueued(2)
	if err := alerter.AnnounceRelease(ctx, version, commit); err != nil {
		t.Fatal(err)
	}
	assertQueued(2)
}
