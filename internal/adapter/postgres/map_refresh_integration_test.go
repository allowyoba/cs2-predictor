//go:build integration

package postgres_test

import (
	"log/slog"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"

	"cybersport-predictor/internal/adapter/pandascore"
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
)

func TestAsyncMapRefresh(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewCompetitionRepository(pool)
	m.ID = common.NewMatchID()
	m.FirstTeam = &competition.Team{ID: common.NewTeamID(), Name: "First", ExternalID: "1"}
	m.SecondTeam = &competition.Team{ID: common.NewTeamID(), Name: "Second", ExternalID: "2"}
	m.ExternalID = "123"
	m.Maps = nil
	m.Status = competition.MatchFinished
	m.Score = &competition.MatchScore{First: 2}
	save := func() {
		t.Helper()
		var err error
		m, err = repo.SaveMatch(ctx, m)
		if err != nil {
			t.Fatal(err)
		}
	}
	save()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	budget := pg.NewPandaScoreBudget(pool)
	ticket, err := budget.ReserveRequest(ctx, "fixture", "", "", false)
	if err != nil || ticket == 0 {
		t.Fatal("no balance ticket", err)
	}
	if err = budget.ObserveRemaining(ctx, ticket, 650); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/csgo/matches/123/games" {
			t.Error("wrong route")
		}
		n := calls.Add(1)
		w.Header().Set("X-Rate-Limit-Remaining", "640")
		if n == 2 {
			_, _ = w.Write([]byte("[]"))
			return
		}
		_, _ = w.Write([]byte(`[{"position":1,"status":"finished","complete":true,"rounds_score":[{"team_id":1,"score":13},{"team_id":2,"score":7}]},{"position":2,"status":"finished","complete":true,"rounds_score":[{"team_id":1,"score":13},{"team_id":2,"score":9}]}]`))
	}))
	defer server.Close()
	run := func() {
		provider := pandascore.NewProvider(pandascore.Config{Token: "fixture", BaseURL: server.URL, PageSize: 50, MapScoresEnabled: true}, server.Client())
		provider.Budget = budget
		job := app.MapRefresh{Store: repo, Provider: provider, Lock: pg.NewClusterLock(pool), Log: slog.Default()}
		job.Dispatch(ctx)
	}
	run()
	if calls.Load() != 0 {
		t.Fatal("fetched without a subscription")
	}
	if err := pg.NewChatRepository(pool).SetEnabledGames(ctx, common.ChatID{Value: -883}, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	exec("INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) VALUES(-883,$1,now(),true)", m.EventID.Value)
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(run)
	}
	wg.Wait()
	run()
	check := func(want int32) {
		t.Helper()
		got, err := repo.FindMatch(ctx, m.ID)
		if err != nil || got == nil || len(got.Maps) != 2 || len(got.Streams) != 1 || got.Maps[1].Second != 9 || calls.Load() != want {
			t.Fatal("unexpected persisted details or request count", calls.Load(), err)
		}
	}
	check(1)
	expire := func() {
		exec("UPDATE cs2_map_refresh SET claimed_at=now()-interval '2 hours',next_at=now()-interval '1 minute'")
	}
	expire()
	run()
	run()
	check(2)
	expire()
	claimed, token, err := repo.ClaimMapRefresh(ctx, time.Hour)
	if err != nil || claimed == nil {
		t.Fatal("claim", err)
	}
	corrected := append([]competition.MapScore(nil), claimed.Maps...)
	corrected[1].Second = 11
	expire()
	if err := repo.FinishMapRefresh(ctx, m.ID, token, corrected); err == nil {
		t.Fatal("expired correction accepted")
	}
	check(2)
	claim := func() uuid.UUID {
		t.Helper()
		expire()
		match, id, err := repo.ClaimMapRefresh(ctx, time.Hour)
		if err != nil || match == nil {
			t.Fatal("reclaim", err)
		}
		return id
	}
	token = claim()
	if err := repo.FinishMapRefresh(ctx, m.ID, token, corrected); err != nil {
		t.Fatal(err)
	}
	if err := repo.FinishMapRefresh(ctx, m.ID, token, claimed.Maps); err == nil {
		t.Fatal("replayed correction accepted")
	}
	updated, err := repo.FindMatch(ctx, m.ID)
	if err != nil || updated == nil || len(updated.Maps) != 2 || updated.Maps[1].Second != 11 || len(updated.Streams) != 1 {
		t.Fatal("correction lost", err)
	}
	token = claim()
	m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
	save()
	if err := repo.FinishMapRefresh(ctx, m.ID, token, claimed.Maps); err == nil {
		t.Fatal("stale claim accepted")
	}
	got, err := repo.FindMatch(ctx, m.ID)
	if err != nil || len(got.Maps) != 0 {
		t.Fatal("withdrawn maps restored", err)
	}
}

func TestOptionalMapsProtectResultBudget(t *testing.T) {
	pool, ctx := newTestPool(t)
	budget := pg.NewPandaScoreBudget(pool)
	check := func(want bool) {
		t.Helper()
		got, err := budget.ReserveResource(ctx, "key", "map", "resource:cs2-games:key", false)
		if err != nil || got != want {
			t.Fatal("map allowance", got, err)
		}
	}
	check(false)
	ticket, err := budget.ReserveRequest(ctx, "key", "", "", false)
	if err != nil || ticket == 0 {
		t.Fatal(err)
	}
	if err = budget.ObserveRemaining(ctx, ticket, 301); err != nil {
		t.Fatal(err)
	}
	check(true)
	check(false)
	for _, deadline := range []bool{false, true} {
		if ok, err := budget.Reserve(ctx, "key", deadline); err != nil || !ok {
			t.Fatal("result or deadline blocked", err)
		}
	}
}
