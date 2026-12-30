//go:build integration

package postgres_test

import (
	"testing"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/common"
)

func TestMiniAppApprovalSettingDefaultAndPersistence(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewChatRepository(pool)
	if _, err := pool.Exec(ctx, "DELETE FROM bot_setting WHERE key=$1", string(common.MiniAppApprovalRequiredKey)); err != nil {
		t.Fatal(err)
	}
	enabled, err := common.MiniAppApprovalRequired(ctx, repo)
	if err != nil || enabled {
		t.Fatalf("default=%v error=%v", enabled, err)
	}
	for _, value := range []string{"true", "false"} {
		if err := repo.SetBotSetting(ctx, common.MiniAppApprovalRequiredKey, value, common.UserID{Value: 1}); err != nil {
			t.Fatal(err)
		}
		// A new repository must see the persisted deployment-wide policy.
		enabled, err = common.MiniAppApprovalRequired(ctx, pg.NewChatRepository(pool))
		if err != nil || enabled != (value == "true") {
			t.Fatalf("value=%s enabled=%v error=%v", value, enabled, err)
		}
	}
}
