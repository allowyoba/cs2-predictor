//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5/pgxpool"
)

func normalizationFixture(t testing.TB) (*pgxpool.Pool, context.Context, competition.Match) {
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
	if _, err := pool.Exec(ctx, `INSERT INTO provider_request_budget VALUES
 ('PANDASCORE_REGULAR','2026-08-31',1),('PANDASCORE_REGULAR','2026-09-01',2),
 ('PANDASCORE_DEADLINE','2026-10-31',3)`); err != nil {
		t.Fatal(err)
	}
	if _, err := retention.DeleteExpiredProviderState(ctx, now); err != nil {
		t.Fatal(err)
	}
	var retained int
	if err := pool.QueryRow(ctx, `SELECT sum(attempts) FROM provider_request_budget
 WHERE provider IN ('PANDASCORE_REGULAR','PANDASCORE_DEADLINE')`).Scan(&retained); err != nil || retained != 5 {
		t.Fatalf("daily requests after retention=%d err=%v", retained, err)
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

func TestMatchSynchronizationSkipsUnchangedRowAndFindsLiveEvents(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	var before, after string
	if err := pool.QueryRow(ctx, `SELECT ctid::text FROM esport_match WHERE id=$1`, m.ID.Value).Scan(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT ctid::text FROM esport_match WHERE id=$1`, m.ID.Value).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before != after {
		t.Fatal("unchanged match row rewritten")
	}
	m.Status = competition.MatchRunning
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	events, err := catalog.EventsWithLiveMatches(ctx, []common.EventID{m.EventID})
	if err != nil || len(events) != 1 || events[0] != m.EventID {
		t.Fatalf("events=%v err=%v", events, err)
	}
}

func TestRankingRosterIdentityIsRevalidatedAgainstMatchProvider(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	players := pg.NewRosterRepository(pool)
	members := []competition.RosterMember{}
	for i, name := range []string{"one", "two", "three", "four", "five"} {
		player, err := players.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", name, competition.Player{Nickname: name})
		if err != nil {
			t.Fatal(err)
		}
		members = append(members, competition.RosterMember{Player: player, Position: i + 1})
	}
	if err := players.ReplaceRoster(ctx, m.FirstTeam.ID, members); err != nil {
		t.Fatal(err)
	}
	source := enrichment.SourceValveVRS
	if err := repo.SaveIdentity(ctx, m.FirstTeam.ID, source, "am", "AM", enrichment.ConfidenceRoster); err != nil {
		t.Fatal(err)
	}
	rank := enrichment.TeamRanking{TeamID: m.FirstTeam.ID, Source: source, PublishedAt: time.Now(), Roster: []string{"one", "two", "three", "four", "five"}}
	if err := repo.SaveRanking(ctx, rank); err != nil {
		t.Fatal(err)
	}
	aliases, err := repo.AllAliases(ctx)
	if err != nil || len(aliases[m.FirstTeam.ID]) != 0 {
		t.Fatalf("self-confirming aliases=%v err=%v", aliases, err)
	}
	valid := enrichment.TeamIdentity{Name: "AM", Roster: rank.Roster}
	if id, err := repo.FindVerifiedTeam(ctx, source, "am", valid, time.Now()); err != nil || id == nil || *id != m.FirstTeam.ID {
		t.Fatalf("valid identity=%v err=%v", id, err)
	}
	invalid := enrichment.TeamIdentity{Name: "AM", Roster: []string{"other1", "other2", "other3", "other4", "other5"}}
	if id, err := repo.FindVerifiedTeam(ctx, source, "am", invalid, rank.PublishedAt.Add(-time.Hour)); err != nil || id == nil {
		t.Fatalf("old snapshot invalidated current identity: %v %v", id, err)
	}
	if id, err := repo.FindVerifiedTeam(ctx, source, "am", invalid, time.Now()); err != nil || id != nil {
		t.Fatalf("invalid identity=%v err=%v", id, err)
	}
	if ranking, err := repo.FindRanking(ctx, m.FirstTeam.ID, source); err != nil || ranking != nil {
		t.Fatalf("stale ranking=%v err=%v", ranking, err)
	}
	if aliases, err := repo.Aliases(ctx, m.FirstTeam.ID); err != nil || len(aliases) != 0 {
		t.Fatalf("stale alias=%v err=%v", aliases, err)
	}
	if err := repo.SaveIdentity(ctx, m.FirstTeam.ID, source, "am", "AM", enrichment.ConfidenceManual); err != nil {
		t.Fatal(err)
	}
	if id, err := repo.FindVerifiedTeam(ctx, source, "am", invalid, time.Now()); err != nil || id == nil {
		t.Fatalf("manual identity=%v err=%v", id, err)
	}
}

func TestTeamMatchRequestConflictPreservesResolvedDecision(t *testing.T) {
	pool, ctx, _ := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	req := enrichment.TeamMatchRequest{ID: common.NewRequestID(), ExternalName: "AM", Source: enrichment.SourceValveVRS, Status: enrichment.TeamMatchRejected, CreatedAt: time.Now()}
	if err := repo.CreateRequest(ctx, req, nil); err != nil {
		t.Fatal(err)
	}
	duplicate := req
	duplicate.ID = common.NewRequestID()
	duplicate.Status = enrichment.TeamMatchPending
	if err := repo.CreateRequest(ctx, duplicate, nil); !errors.Is(err, enrichment.ErrTeamMatchRequestExists) {
		t.Fatalf("conflict=%v", err)
	}
	existing, err := repo.FindByExternalName(ctx, req.Source, req.ExternalName)
	if err != nil || existing == nil || existing.ID != req.ID || existing.Status != req.Status {
		t.Fatalf("existing=%v err=%v", existing, err)
	}
}

func TestRankingImportDoesNotReplaceMatchProviderRoster(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	rosters := pg.NewRosterRepository(pool)
	player, err := rosters.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "independent", competition.Player{Nickname: "Independent"})
	if err != nil {
		t.Fatal(err)
	}
	if err := rosters.ReplaceRoster(ctx, m.FirstTeam.ID, []competition.RosterMember{{Player: player, Position: 1}}); err != nil {
		t.Fatal(err)
	}
	ranking := enrichment.TeamRanking{TeamID: m.FirstTeam.ID, Source: enrichment.SourceValveVRS, PublishedAt: time.Now(), Roster: []string{"Unrelated"}}
	if err := rosters.ImportRankingRoster(ctx, ranking.Source, ranking); err != nil {
		t.Fatal(err)
	}
	members, err := rosters.Roster(ctx, m.FirstTeam.ID)
	if err != nil || len(members) != 1 || members[0].Player.ID != player.ID {
		t.Fatalf("roster=%v err=%v", members, err)
	}
}

func TestUserPredictionChatsIncludesGroupsBeforeFirstSettledVote(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	polls := pg.NewPredictionRepository(pool)
	chatID := common.ChatID{Value: -883}
	user := common.UserID{Value: 884}
	p := prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
		Status: prediction.PollOpen, ClosesAt: time.Now().Add(time.Hour),
	}
	for i, score := range match.Format.PossibleScores() {
		p.Options = append(p.Options, prediction.Option{Index: i, Score: score})
	}
	p, err := polls.SavePoll(ctx, p)
	if err != nil {
		t.Fatal(err)
	}
	if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: user, OptionIndex: 0, VotedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	repo := pg.NewScoringRepository(pool)
	chats, err := repo.UserPredictionChats(ctx, user)
	if err != nil || len(chats) != 1 || chats[0].ChatID != chatID || chats[0].Predictions != 0 ||
		len(chats[0].ActiveGames) != 1 || chats[0].ActiveGames[0] != competition.GameCS2 {
		t.Fatalf("want group with active vote and zero settled predictions, got %+v: %v", chats, err)
	}
	settled, err := repo.UserChatStats(ctx, user)
	if err != nil || len(settled) != 0 {
		t.Fatalf("active vote must not change settled chat statistics: %+v: %v", settled, err)
	}
}

func TestManualReviewSerializesIdentityAndResolution(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	req := enrichment.TeamMatchRequest{ID: common.NewRequestID(), ExternalName: "Review fixture", Source: enrichment.SourceValveVRS, Status: enrichment.TeamMatchPending, CreatedAt: time.Now()}
	teams := []common.TeamID{m.FirstTeam.ID, m.SecondTeam.ID}
	var candidates []enrichment.TeamMatchCandidate
	for _, team := range teams {
		candidates = append(candidates, enrichment.TeamMatchCandidate{TeamID: team, Score: 70, Kind: enrichment.CandidateKindFuzzy})
	}
	if err := repo.CreateRequest(ctx, req, candidates); err != nil {
		t.Fatal(err)
	}
	foreign := common.NewTeamID()
	if err := repo.Resolve(ctx, req.ID, enrichment.TeamMatchConfirmed, &foreign, time.Now()); !errors.Is(err, enrichment.ErrTeamMatchClosed) {
		t.Fatal("foreign candidate accepted")
	}
	key := enrichment.NormalizeTeamName(req.ExternalName)
	rollback := errors.New("rollback")
	err := pg.RunInTx(ctx, pool, func(tx context.Context) error {
		if err := repo.Resolve(tx, req.ID, enrichment.TeamMatchConfirmed, &teams[0], time.Now()); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	if mapped, err := repo.FindTeamByExternalID(ctx, req.Source, key); err != nil || mapped != nil {
		t.Fatal("identity survived rollback", err)
	}
	results := make(chan error, 8)
	for i := range 8 {
		go func() {
			results <- pg.NewEnrichmentRepository(pool).Resolve(ctx, req.ID, enrichment.TeamMatchConfirmed, &teams[i%2], time.Now())
		}()
	}
	wins := 0
	for range 8 {
		if err := <-results; err == nil {
			wins++
		} else if !errors.Is(err, enrichment.ErrTeamMatchClosed) {
			t.Fatal(err)
		}
	}
	if wins != 1 {
		t.Fatalf("committed %d decisions", wins)
	}
	if err := repo.Resolve(ctx, req.ID, enrichment.TeamMatchRejected, nil, time.Now()); !errors.Is(err, enrichment.ErrTeamMatchClosed) {
		t.Fatal("late rejection accepted")
	}
	got, _, err := repo.FindRequest(ctx, req.ID)
	if err != nil || got.Status != enrichment.TeamMatchConfirmed || got.BestTeamID == nil {
		t.Fatal("decision missing", err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM team_external_identity WHERE team_id=$1 AND provider=$2 AND external_id=$3 AND confidence='manual'`, got.BestTeamID.Value, string(req.Source), key).Scan(&count); err != nil || count != 1 {
		t.Fatal("winning identity missing", err)
	}
}

func TestSavePlayerWritesOnlyChangedFields(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewRosterRepository(pool)
	save := func(p competition.Player) competition.Player {
		t.Helper()
		got, err := repo.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "stable-player", p)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	player := competition.Player{Nickname: "First"}
	id := save(player).ID
	read := func() string {
		t.Helper()
		var got competition.Player
		var key, version string
		err := pool.QueryRow(ctx, `SELECT nickname,full_name,nationality,image_url,search_key,xmin::text
 FROM player WHERE id=$1`, id.Value).Scan(&got.Nickname, &got.FullName, &got.Nationality, &got.ImageURL, &key, &version)
		want := competition.SearchKeyBlob(player.Nickname)
		if player.FullName != "" {
			want += competition.SearchKeyBlob(player.FullName)
		}
		if err != nil || got != player || key != want {
			t.Fatalf("profile mismatch: %v", err)
		}
		return version
	}
	assert := func(change bool, prior string) {
		t.Helper()
		saved := save(player)
		if saved.ID != id || saved.Game != competition.GameCS2 || (read() != prior) != change {
			t.Fatalf("unexpected identity or write, change=%v", change)
		}
	}
	assert(false, read())
	for _, update := range []func(){
		func() { player.Nickname = "Second" },
		func() { player.FullName = "Full Name" },
		func() { player.Nationality = "SE" },
		func() { player.ImageURL = "https://example.invalid/avatar" },
		func() { player.FullName = "" },
	} {
		before := read()
		update()
		assert(true, before)
		assert(false, read())
	}
	var stale string
	if err := pool.QueryRow(ctx, "UPDATE player SET search_key='stale' WHERE id=$1 RETURNING xmin::text", id.Value).Scan(&stale); err != nil {
		t.Fatal(err)
	}
	assert(true, stale)
}
