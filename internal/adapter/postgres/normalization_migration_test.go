//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"testing"
)

func TestNormalizationMigrationPreservesPopulatedSnapshotsBothWays(t *testing.T) {
	pool, ctx := newTestPool(t)
	if err := pg.MigrateDownTo(ctx, sharedDSN, 72); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pg.Migrate(ctx, sharedDSN); err != nil {
			t.Errorf("restore latest schema: %v", err)
		}
	})
	_, err := pool.Exec(ctx, `
 INSERT INTO telegram_user(id,display_name) VALUES(881,'migration fixture');
 INSERT INTO telegram_chat(id,title) VALUES(-881,'migration fixture');
 INSERT INTO tournament_event(id,game_id,provider_id,external_id,name,status)
 SELECT '11111111-1111-1111-1111-111111111111',g.id,p.id,'migration-event','fixture','UPCOMING' FROM game g CROSS JOIN data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE';
 INSERT INTO team(id,game_id,provider_id,external_id,name)
 SELECT '33333333-3333-3333-3333-333333333333',g.id,p.id,'migration-team','fixture' FROM game g CROSS JOIN data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE';
 INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size,map_scores)
 SELECT '22222222-2222-2222-2222-222222222222','11111111-1111-1111-1111-111111111111',id,'migration-match','NOT_STARTED','BEST_OF',3,
 '[{"position":1,"name":"Nuke","first":13,"second":10}]' FROM data_provider WHERE code='PANDASCORE';
 INSERT INTO match_poll(id,chat_id,match_id,status,closes_at,odds_snapshot) VALUES
 ('55555555-5555-5555-5555-555555555555',-881,'22222222-2222-2222-2222-222222222222','OPEN',now(),
 '{"fixtureId":"migration-fixture","bookmaker":"migration-book","formatKind":"BEST_OF","formatSize":3,"prices":{"2:0":164,"2:1":300,"0:2":400,"1:2":500}}');
 INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES
 ('55555555-5555-5555-5555-555555555555',0,2,0),('55555555-5555-5555-5555-555555555555',1,2,1),
 ('55555555-5555-5555-5555-555555555555',2,0,2),('55555555-5555-5555-5555-555555555555',3,1,2);
 INSERT INTO moderator_invitation(token,chat_id,permissions,created_by,expires_at) VALUES('migration-token',-881,'manage_events,view_stats',881,now()+interval '1 day');
 INSERT INTO team_ranking(team_id,source,global_rank,published_at,raw_payload) VALUES('33333333-3333-3333-3333-333333333333','HLTV',1,now(),'{"GlobalRank":1}');
 `)
	if err != nil {
		t.Fatal(err)
	}
	verifyRows := func() {
		t.Helper()
		var prices, maps, perms, rank int
		if err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM poll_option_odds),(SELECT count(*) FROM match_map_score),(SELECT count(*) FROM moderator_invitation_permission),(SELECT global_rank FROM team_ranking LIMIT 1)`).Scan(&prices, &maps, &perms, &rank); err != nil {
			t.Fatal(err)
		}
		if prices != 4 || maps != 1 || perms != 2 || rank != 1 {
			t.Fatalf("backfill lost data prices=%d maps=%d permissions=%d rank=%d", prices, maps, perms, rank)
		}
	}
	if err := pg.Migrate(ctx, sharedDSN); err != nil {
		t.Fatal(err)
	}
	verifyRows()
	if err := pg.MigrateDownTo(ctx, sharedDSN, 72); err != nil {
		t.Fatal(err)
	}
	var odds int
	var name string
	if err := pool.QueryRow(ctx, `SELECT (odds_snapshot->'prices'->>'2:0')::integer FROM match_poll`).Scan(&odds); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT map_scores->0->>'name' FROM esport_match`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if odds != 164 || name != "Nuke" {
		t.Fatalf("rollback lost facts odds=%d map=%s", odds, name)
	}
	if err := pg.Migrate(ctx, sharedDSN); err != nil {
		t.Fatal(err)
	}
	verifyRows()
}
