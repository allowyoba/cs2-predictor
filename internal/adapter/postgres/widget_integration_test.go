//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/widget"
	"github.com/google/uuid"
	"testing"
	"time"
)

func TestWidgetSessionsPersistBindingAndExpire(t *testing.T) {
	pool, ctx := newTestPool(t)
	if _, err := pool.Exec(ctx, `INSERT INTO telegram_chat(id,title) VALUES(-100,'Widget chat')`); err != nil {
		t.Fatal(err)
	}
	repo := pg.NewWidgetRepository(pool)
	id := uuid.NewString()
	session := widget.Session{ID: id, SourceChatID: -100, TargetChatID: 42, OwnerID: 42, ExpiresAt: time.Now().Add(time.Hour), View: widget.View{Kind: "leaderboard", Title: "Board", Panels: []widget.Panel{{Title: "Players", Rows: []widget.Row{{Name: "Member", Points: 4}}}}}}
	if err := repo.Save(ctx, session); err != nil {
		t.Fatal(err)
	}
	if err := repo.Sent(ctx, id, 123); err != nil {
		t.Fatal(err)
	}
	saved, err := repo.Find(ctx, id)
	if err != nil || saved == nil || saved.MessageID != 123 || saved.OwnerID != 42 || saved.View.Panels[0].Rows[0].Name != "Member" {
		t.Fatalf("session %+v %v", saved, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE message_widget SET expires_at=now()-interval '1 hour' WHERE id=$1`, id); err != nil {
		t.Fatal(err)
	}
	session.ID = uuid.NewString()
	if err := repo.Save(ctx, session); err != nil {
		t.Fatal(err)
	}
	saved, err = repo.Find(ctx, id)
	if err != nil || saved != nil {
		t.Fatal("expired widget not cleaned up")
	}
}

func TestWidgetMigrationUpdatesGroupTargetButPreservesPrivateRecipient(t *testing.T) {
	pool, ctx := newTestPool(t)
	if _, err := pool.Exec(ctx, `INSERT INTO telegram_chat(id,title) VALUES(-100,'Old')`); err != nil {
		t.Fatal(err)
	}
	repo := pg.NewWidgetRepository(pool)
	groupID, privateID := uuid.NewString(), uuid.NewString()
	for _, s := range []widget.Session{{ID: groupID, SourceChatID: -100, TargetChatID: -100, ExpiresAt: time.Now().Add(time.Hour)}, {ID: privateID, SourceChatID: -100, TargetChatID: 42, OwnerID: 42, ExpiresAt: time.Now().Add(time.Hour)}} {
		if err := repo.Save(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := pg.NewChatRepository(pool).MigrateChatID(ctx, common.ChatID{Value: -100}, common.ChatID{Value: -200}); err != nil {
		t.Fatal(err)
	}
	group, err := repo.Find(ctx, groupID)
	if err != nil || group == nil || group.SourceChatID != -200 || group.TargetChatID != -200 {
		t.Fatalf("group binding %+v %v", group, err)
	}
	private, err := repo.Find(ctx, privateID)
	if err != nil || private == nil || private.SourceChatID != -200 || private.TargetChatID != 42 || private.OwnerID != 42 {
		t.Fatalf("private binding %+v %v", private, err)
	}
}
