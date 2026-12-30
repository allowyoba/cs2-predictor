//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"testing"
)

func TestReliabilityMigrationPreservesLegacyData(t *testing.T) {
	pool, ctx := newTestPool(t)
	if err := pg.MigrateDownTo(ctx, sharedDSN, 82); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pg.Migrate(ctx, sharedDSN); err != nil {
			t.Error(err)
		}
	})
	_, err := pool.Exec(ctx, `
 INSERT INTO telegram_chat(id,title) VALUES(-883,'legacy'),(-884,'untouched');
 INSERT INTO notification_preference(scope,subject_id,kind,enabled) VALUES('chat',-883,'poll_media',true),('chat',-883,'widget_motion',true),('chat',-883,'poll_mp4',true);
 INSERT INTO tournament_event(id,game_id,provider_id,external_id,name,status)
 SELECT '11111111-1111-1111-1111-111111111883',g.id,p.id,'legacy','legacy','UPCOMING' FROM game g CROSS JOIN data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE';
 INSERT INTO team(id,game_id,provider_id,external_id,name)
 SELECT '33333333-3333-3333-3333-333333333883',g.id,p.id,'legacy-a','A' FROM game g CROSS JOIN data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE';
 INSERT INTO team(id,game_id,provider_id,external_id,name)
 SELECT '44444444-4444-4444-4444-444444444883',g.id,p.id,'legacy-b','B' FROM game g CROSS JOIN data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE';
 INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size)
 SELECT '22222222-2222-2222-2222-222222222883','11111111-1111-1111-1111-111111111883',id,'legacy','NOT_STARTED','BEST_OF',3 FROM data_provider WHERE code='PANDASCORE';
 INSERT INTO ai_prediction_attempt(match_id,attempted_at) VALUES('22222222-2222-2222-2222-222222222883',now());
 INSERT INTO ai_prediction(match_id,profile,model,first_team_id,second_team_id,first_score,second_score,series_kind,series_size,context,answer,requested_at,predicted_at)
 VALUES('22222222-2222-2222-2222-222222222883','prematch-v3','legacy','33333333-3333-3333-3333-333333333883','44444444-4444-4444-4444-444444444883',2,1,'BEST_OF',3,'{}','{"first":2,"second":1,"reason":"form","reason_en":"form en","confidence":42,"facts":["fact"],"missing":["veto"]}',now(),now());
 INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) VALUES(-883,'11111111-1111-1111-1111-111111111883',now(),true);
 `)
	if err != nil {
		t.Fatal(err)
	}
	if err := pg.Migrate(ctx, sharedDSN); err != nil {
		t.Fatal(err)
	}
	var legacyDefault string
	if err := pool.QueryRow(ctx, `SELECT mode FROM chat_poll_media WHERE chat_id=-884`).Scan(&legacyDefault); err != nil || legacyDefault != "PHOTO" {
		t.Fatalf("unconfigured legacy chat should get static cards: %s %v", legacyDefault, err)
	}
	var mode, delivery, status, origin, reason string
	var confidence int
	var facts []string
	err = pool.QueryRow(ctx, `SELECT c.mode,c.delivery,a.status,s.origin,f.reason,f.confidence,(SELECT array_agg(value ORDER BY position) FROM ai_prediction_evidence e WHERE e.match_id=f.match_id AND e.kind='FACT') FROM chat_poll_media c CROSS JOIN ai_prediction_attempt a CROSS JOIN event_subscription s CROSS JOIN ai_prediction f WHERE c.chat_id=-883`).Scan(&mode, &delivery, &status, &origin, &reason, &confidence, &facts)
	if err != nil || mode != "PHOTO" || delivery != "URL" || status != "SAVED" || origin != "LEGACY" || reason != "form" || confidence != 42 || len(facts) != 1 {
		t.Fatalf("legacy data lost: %s %s %s %s %s %d %v %v", mode, delivery, status, origin, reason, confidence, facts, err)
	}
	if err := pg.MigrateDownTo(ctx, sharedDSN, 85); err != nil {
		t.Fatal(err)
	}
	// The first published normalized release did not retain the snapshot column.
	if _, err := pool.Exec(ctx, `ALTER TABLE ai_prediction DROP COLUMN answer`); err != nil {
		t.Fatal(err)
	}
	if err := pg.Migrate(ctx, sharedDSN); err != nil {
		t.Fatal(err)
	}
	// A previous image must still populate normalized fields using its original INSERT.
	_, err = pool.Exec(ctx, `CREATE TEMP TABLE legacy_prediction AS SELECT * FROM ai_prediction;
 DELETE FROM ai_prediction;
 INSERT INTO ai_prediction(match_id,profile,model,first_team_id,second_team_id,first_score,second_score,series_kind,series_size,context,answer,requested_at,predicted_at)
 SELECT match_id,profile,model,first_team_id,second_team_id,first_score,second_score,series_kind,series_size,context,answer,requested_at,predicted_at FROM legacy_prediction;`)
	if err != nil {
		t.Fatal(err)
	}
	err = pool.QueryRow(ctx, `SELECT reason,confidence,(SELECT array_agg(value ORDER BY position) FROM ai_prediction_evidence e WHERE e.match_id=f.match_id AND e.kind='FACT') FROM ai_prediction f`).Scan(&reason, &confidence, &facts)
	if err != nil || reason != "form" || confidence != 42 || len(facts) != 1 || facts[0] != "fact" {
		t.Fatalf("legacy writer normalization: %s %d %v %v", reason, confidence, facts, err)
	}
	if err := pg.MigrateDownTo(ctx, sharedDSN, 82); err != nil {
		t.Fatal(err)
	}
	var first int
	var enabled bool
	if err := pool.QueryRow(ctx, `SELECT (answer->>'first')::int FROM ai_prediction`).Scan(&first); err != nil || first != 2 {
		t.Fatalf("rollback answer %d %v", first, err)
	}
	if err := pool.QueryRow(ctx, `SELECT enabled FROM notification_preference WHERE scope='chat' AND subject_id=-883 AND kind='poll_media'`).Scan(&enabled); err != nil || !enabled {
		t.Fatalf("rollback media %v %v", enabled, err)
	}
}
