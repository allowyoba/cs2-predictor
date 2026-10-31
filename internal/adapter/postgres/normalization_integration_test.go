//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/enrichment"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/platform/common"
	"github.com/jackc/pgx/v5/pgxpool"
)

func normalizationFixture(t *testing.T) (*pgxpool.Pool, context.Context, competition.Match) {
	t.Helper()
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	now := time.Now().UTC()
	id := common.ChatID{Value: -883}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Locale: common.LocaleRU, Timezone: "UTC", Title: "normalization", Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Provider: "PANDASCORE", ExternalID: "normalization", Name: "normalization", Status: competition.EventUpcoming}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	m := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "normalized-match", Status: competition.MatchNotStarted, Format: format, ScheduledAt: &now,
		FirstTeam: &competition.Team{ID: common.NewTeamID(), ExternalID: "norm-a", Name: "A"}, SecondTeam: &competition.Team{ID: common.NewTeamID(), ExternalID: "norm-b", Name: "B"},
		Streams: []competition.Stream{{URL: "https://example.com/one", Language: "en", Official: true}}, Maps: []competition.MapScore{{Position: 1, Name: "Nuke", First: 13, Second: 10}}}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	return pool, ctx, m
}

func TestNormalizedMatchDetailsDoNotRewriteUnchangedFacts(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	read := func(table string) string {
		t.Helper()
		var id string
		// The table names are fixed test constants, never user data.
		if err := pool.QueryRow(ctx, "SELECT string_agg(ctid::text,',' ORDER BY ctid) FROM "+table+" WHERE match_id=$1", m.ID.Value).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	tables := []string{"match_stream", "match_team", "match_map_score"}
	old := map[string]string{}
	for _, table := range tables {
		old[table] = read(table)
	}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	for _, table := range tables {
		if read(table) != old[table] {
			t.Fatalf("unchanged %s row was rewritten", table)
		}
	}
	m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
	m.Maps = []competition.MapScore{{Position: 2, Name: "Dust2", First: 16, Second: 14}}
	m.Streams = nil
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	loaded, err := catalog.FindMatch(ctx, m.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(loaded.Streams) != 0 || len(loaded.Maps) != 1 || loaded.Maps[0].Position != 2 || loaded.FirstTeam.ID != m.FirstTeam.ID {
		t.Fatalf("replacement lost facts: %+v", loaded)
	}
}

func TestStageFallbackIsEventScopedAndCannotCrossEvents(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	stage := "Final"
	m.Stage = &stage
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	second := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Provider: "PANDASCORE", ExternalID: "normalization-2", Name: "second", Status: competition.EventUpcoming}
	if _, err := catalog.SaveEvent(ctx, second); err != nil {
		t.Fatal(err)
	}
	other := m
	other.ID = common.NewMatchID()
	other.EventID = second.ID
	other.ExternalID = "normalization-2"
	if _, err := catalog.SaveMatch(ctx, other); err != nil {
		t.Fatalf("same fallback in another event: %v", err)
	}
	_, err := pool.Exec(ctx, `UPDATE esport_match SET stage_id=(SELECT stage_id FROM esport_match WHERE id=$2) WHERE id=$1`, m.ID.Value, other.ID.Value)
	if err == nil {
		t.Fatal("accepted a stage from another event")
	}
}

func TestOddsCannotBeAddedAfterFirstPollAndPartialMarketsAreRejected(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	polls := pg.NewPredictionRepository(pool)
	p := prediction.Poll{ID: common.NewPollID(), ChatID: common.ChatID{Value: -883}, MatchID: m.ID, Status: prediction.PollOpen, ClosesAt: time.Now()}
	for i, score := range m.Format.PossibleScores() {
		p.Options = append(p.Options, prediction.Option{Index: i, Score: score})
	}
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	p.Odds = &prediction.OddsSnapshot{FixtureID: "fixture", Bookmaker: "book", FormatKind: m.Format.Kind, FormatSize: m.Format.Size, Prices: map[string]int{"2:0": 164, "2:1": 300, "0:2": 400, "1:2": 500}}
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	loaded, err := polls.FindPoll(ctx, p.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Odds != nil {
		t.Fatal("late odds changed a standard poll")
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `INSERT INTO poll_odds_snapshot VALUES($1,'fixture','book','BEST_OF',3)`, p.ID.Value); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err == nil {
		t.Fatal("committed a snapshot without all option prices")
	}
}

func TestProviderRetentionCannotResetCurrentQuota(t *testing.T) {
	pool, ctx := newTestPool(t)
	odds := pg.NewOddsRepository(pool)
	retention := pg.NewRetentionRepository(pool)
	now := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for _, key := range []string{"expired", "live"} {
		until := now.Add(time.Hour)
		if key == "expired" {
			until = now.Add(-time.Hour)
		}
		if err := odds.CacheResponse(ctx, key, []byte("[]"), until); err != nil {
			t.Fatal(err)
		}
	}
	if ok, err := odds.ReserveRequest(ctx, "test", now, 1, 1); err != nil || !ok {
		t.Fatalf("reserve %v %v", ok, err)
	}
	if _, err := retention.DeleteExpiredProviderState(ctx, now); err != nil {
		t.Fatal(err)
	}
	if ok, err := odds.ReserveRequest(ctx, "test", now, 1, 1); err != nil || ok {
		t.Fatalf("cleanup reset quota %v %v", ok, err)
	}
	if body, err := odds.CachedResponse(ctx, "live", now); err != nil || len(body) == 0 {
		t.Fatal("removed valid payload")
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM provider_http_cache`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("cache count %d %v", count, err)
	}
}

func TestReverseTeamIndexOnScaledData(t *testing.T) {
	pool, ctx := newTestPool(t)
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, `SET temp_buffers='32MB'; CREATE TEMP TABLE audit_match_team(match_id uuid,position integer,team_id uuid,PRIMARY KEY(match_id,position),UNIQUE(match_id,team_id));
 INSERT INTO audit_match_team SELECT md5(((i-1)/2)::text)::uuid,1+(i-1)%2,md5((i%10000)::text)::uuid FROM generate_series(1,200000) i;
 ANALYZE audit_match_team`); err != nil {
		t.Fatal(err)
	}
	defer func() { _, _ = conn.Exec(ctx, `DROP TABLE audit_match_team`) }()
	explain := func() string {
		t.Helper()
		var raw []byte
		if err := conn.QueryRow(ctx, `EXPLAIN(ANALYZE,BUFFERS,FORMAT JSON) SELECT match_id FROM audit_match_team WHERE team_id=md5('42')::uuid`).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	_ = explain()
	before := explain()
	if _, err := conn.Exec(ctx, `CREATE INDEX audit_team_match_idx ON audit_match_team(team_id,match_id) INCLUDE(position)`); err != nil {
		t.Fatal(err)
	}
	_ = explain()
	after := explain()
	if !strings.Contains(before, "Seq Scan") || !strings.Contains(after, "audit_team_match_idx") {
		t.Fatalf("unexpected access paths before=%s after=%s", before, after)
	}
	type planSummary struct {
		Plan struct {
			Type   string `json:"Node Type"`
			Blocks int    `json:"Shared Hit Blocks"`
			Local  int    `json:"Local Hit Blocks"`
		}
		Execution float64 `json:"Execution Time"`
	}
	var a, b []planSummary
	if err := json.Unmarshal([]byte(before), &a); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(after), &b); err != nil {
		t.Fatal(err)
	}
	t.Logf("200000 match-team facts: before=%s %.3fms local_hits=%d; after=%s %.3fms local_hits=%d", a[0].Plan.Type, a[0].Execution, a[0].Plan.Local, b[0].Plan.Type, b[0].Execution, b[0].Plan.Local)
}

func TestCandidateLeaderIsDerivedAndOperatorDecisionIsPreserved(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	req := enrichment.TeamMatchRequest{ID: common.NewRequestID(), ExternalName: "unknown-team", Source: enrichment.SourceHLTV, Status: enrichment.TeamMatchPending, BestTeamID: &m.FirstTeam.ID, BestScore: 70, CreatedAt: time.Now()}
	if err := repo.CreateRequest(ctx, req, []enrichment.TeamMatchCandidate{{TeamID: m.FirstTeam.ID, Score: 70, Kind: enrichment.CandidateKindFuzzy}}); err != nil {
		t.Fatal(err)
	}
	if err := repo.AddCandidate(ctx, req.ID, enrichment.TeamMatchCandidate{TeamID: m.SecondTeam.ID, Score: 90, Kind: enrichment.CandidateKindFuzzy}); err != nil {
		t.Fatal(err)
	}
	loaded, _, err := repo.FindRequest(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.BestTeamID == nil || *loaded.BestTeamID != m.SecondTeam.ID || loaded.BestScore != 90 {
		t.Fatalf("stale candidate projection: %+v", loaded)
	}
	if err := repo.Resolve(ctx, req.ID, enrichment.TeamMatchConfirmed, &m.FirstTeam.ID, time.Now()); err != nil {
		t.Fatal(err)
	}
	loaded, _, err = repo.FindRequest(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.BestTeamID == nil || *loaded.BestTeamID != m.FirstTeam.ID {
		t.Fatal("ranking overwrote operator decision")
	}
}

func TestRosterReplacementRollsBackIfOnePlayerIsInvalid(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewRosterRepository(pool)
	player, err := repo.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "normalization-player", competition.Player{Nickname: "known"})
	if err != nil {
		t.Fatal(err)
	}
	if err := repo.ReplaceRoster(ctx, m.FirstTeam.ID, []competition.RosterMember{{Player: player}}); err != nil {
		t.Fatal(err)
	}
	err = repo.ReplaceRoster(ctx, m.FirstTeam.ID, []competition.RosterMember{{Player: competition.Player{ID: common.NewPlayerID(), Nickname: "missing"}}})
	if err == nil {
		t.Fatal("accepted missing player")
	}
	members, err := repo.Roster(ctx, m.FirstTeam.ID)
	if err != nil || len(members) != 1 || members[0].Player.ID != player.ID {
		t.Fatalf("failed replacement lost original roster: %+v %v", members, err)
	}
}
