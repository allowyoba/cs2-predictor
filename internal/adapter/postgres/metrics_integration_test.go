//go:build integration

package postgres_test

import (
	"context"
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	"testing"
	"time"
)

func TestDatabaseStateMetrics(t *testing.T) {
	pool, ctx := newTestPool(t)
	reg := prometheus.NewRegistry()
	app.RegisterRuntimeMetrics(reg, pool)
	sampler := pg.NewStateSampler(reg, pool)
	sampler.Sample(ctx)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	stats := pool.Stat()
	want := map[string]float64{
		"database_pool_acquires_total":                   float64(stats.AcquireCount()),
		"database_pool_empty_acquires_total":             float64(stats.EmptyAcquireCount()),
		"database_pool_empty_acquire_wait_seconds_total": stats.EmptyAcquireWaitTime().Seconds(),
	}
	for _, f := range families {
		if val, ok := want[f.GetName()]; ok {
			if got := f.Metric[0].GetCounter().GetValue(); got != val {
				t.Errorf("%s = %v, want %v", f.GetName(), got, val)
			}
			delete(want, f.GetName())
		}
		if f.GetName() == "bot_database_sampler_up" {
			found = true
			if f.Metric[0].GetGauge().GetValue() != 1 {
				t.Fatal("snapshot query failed")
			}
		}
	}
	if len(want) != 0 {
		t.Errorf("missing pool counters: %v", want)
	}
	if !found {
		t.Fatal("missing sampler health")
	}
}

func TestDatabaseTracerAndSamplerFailure(t *testing.T) {
	pool, ctx := newTestPool(t)
	reg := prometheus.NewRegistry()
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = app.NewDatabaseTracer(reg)
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer traced.Close()
	if _, err = traced.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	if _, err = traced.Exec(ctx, "SELECT deliberately_missing_column"); err == nil {
		t.Fatal("expected SQL error")
	}
	sampler := pg.NewStateSampler(reg, traced)
	sampler.Sample(ctx)
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	sampler.Sample(canceled)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	success, failed, stale := false, false, false
	for _, f := range families {
		if f.GetName() == "database_queries_total" {
			for _, m := range f.Metric {
				for _, l := range m.Label {
					if l.GetName() == "result" && l.GetValue() == "success" {
						success = true
					}
					if l.GetName() == "result" && l.GetValue() == "error" {
						failed = true
					}
				}
			}
		}
		if f.GetName() == "bot_database_sampler_up" {
			stale = f.Metric[0].GetGauge().GetValue() == 0
		}
	}
	if !success || !failed || !stale {
		t.Fatalf("success=%v failure=%v sampler_failure=%v", success, failed, stale)
	}
}

func TestDatabaseBacklogAgeExcludesDeferredAndHeldMessages(t *testing.T) {
	pool, ctx := newTestPool(t)
	if _, err := pool.Exec(ctx, `INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,next_attempt_at)
 VALUES(gen_random_uuid(),'TEST','1','telegram.test','{"chatId":-42}',now()-interval '1 minute',now()+interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	sampler := pg.NewStateSampler(reg, pool)
	age := func() float64 {
		sampler.Sample(ctx)
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		for _, family := range families {
			if family.GetName() == "bot_database_state" {
				for _, metric := range family.Metric {
					for _, label := range metric.Label {
						if label.GetName() == "state" && label.GetValue() == "outbox_oldest_due_age_seconds" {
							return metric.GetGauge().GetValue()
						}
					}
				}
			}
		}
		t.Fatal("missing due age")
		return -1
	}
	if got := age(); got != 0 {
		t.Fatalf("deferred delivery triggered backlog age: %v", got)
	}
	if _, err := pool.Exec(ctx, `UPDATE outbox_event SET next_attempt_at=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if got := age(); got < 60 {
		t.Fatalf("due backlog disappeared: %v", got)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO outbox_recipient_hold(destination,until_at) VALUES ('-42',now()+interval '1 hour')`); err != nil {
		t.Fatal(err)
	}
	if got := age(); got != 0 {
		t.Fatalf("held delivery triggered backlog age: %v", got)
	}
}

func TestDatabaseMenuBacklogReportsOldestPrivateMenu(t *testing.T) {
	pool, ctx := newTestPool(t)
	if _, err := pool.Exec(ctx, `INSERT INTO private_menu_message(chat_id,message_id,locale,created_at,last_activity)
		VALUES(81237,1,'EN',now()-interval '47 hours 40 minutes',now())`); err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	pg.NewStateSampler(reg, pool).Sample(ctx)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "bot_database_state" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetName() == "state" && label.GetValue() == "menu_oldest_age_seconds" {
					if age := metric.GetGauge().GetValue(); age < (47*60+40)*60 || age > 48*60*60 {
						t.Fatalf("unexpected oldest menu age: %v", age)
					}
					return
				}
			}
		}
	}
	t.Fatal("missing menu age metric")
}

func TestDatabaseBacklogExcludesUnavailableChatBeforeCleanup(t *testing.T) {
	pool, ctx := newTestPool(t)
	settings := chat.Settings{ChatID: common.ChatID{Value: -42}, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone}
	if _, err := pg.NewChatRepository(pool).Save(ctx, settings); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,attempts)
 VALUES (gen_random_uuid(),'TEST','1','telegram.match-result','{"chatId":-42}',now()-interval '1 hour',0),
        (gen_random_uuid(),'TEST','2','telegram.match-result','{"chatId":-42}',now()-interval '1 hour',$1),
        (gen_random_uuid(),'TEST','3','telegram.admin-alert','{"chatId":-42}',now(),0)`, common.OutboxMaxAttempts); err != nil {
		t.Fatal(err)
	}

	reg := prometheus.NewRegistry()
	pg.NewStateSampler(reg, pool).Sample(ctx)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]float64{"outbox_due": 1, "outbox_deferred": 0, "outbox_exhausted": 0}
	for _, family := range families {
		if family.GetName() != "bot_database_state" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				state := label.GetValue()
				if expected, ok := want[state]; ok && label.GetName() == "state" {
					if got := metric.GetGauge().GetValue(); got != expected {
						t.Errorf("%s = %v, want %v", state, got, expected)
					}
					delete(want, state)
				}
			}
		}
	}
	if len(want) != 0 {
		t.Fatalf("missing metrics: %v", want)
	}
}

func TestDatabaseSettlementBacklogIncludesRetryDelay(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	event, err := catalog.SaveEvent(ctx, competition.Event{
		ID: common.NewEventID(), ExternalID: "settlement-metrics", Provider: "PANDASCORE", Game: competition.GameCS2,
		Name: "Settlement metrics", Status: competition.EventUpcoming,
	})
	if err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	match, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "settlement-metrics-match",
		Format: format, Status: competition.MatchNotStarted,
		FirstTeam:  &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "settlement-a"},
		SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "settlement-b"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO pending_match_settlement(match_id, retry_at, enqueued_at)
		VALUES ($1, now() + interval '1 minute', now() - interval '20 minutes')`, match.ID.Value); err != nil {
		t.Fatal(err)
	}

	reg := prometheus.NewRegistry()
	pg.NewStateSampler(reg, pool).Sample(ctx)
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	values := map[string]float64{}
	for _, family := range families {
		if family.GetName() != "bot_database_state" {
			continue
		}
		for _, metric := range family.Metric {
			for _, label := range metric.Label {
				if label.GetName() == "state" {
					values[label.GetValue()] = metric.GetGauge().GetValue()
				}
			}
		}
	}
	count, age := values["settlement_pending"], values["settlement_oldest_age_seconds"]
	if count != 1 || age < 1200 || age > 1260 {
		t.Fatalf("settlement backlog count = %v, age = %v seconds, want 1 waiting for about 20 minutes", count, age)
	}
}

func assertPollDeliveryState(t *testing.T, ctx context.Context, pool *pgxpool.Pool, state string, want float64) {
	t.Helper()
	reg := prometheus.NewRegistry()
	sampler := pg.NewStateSampler(reg, pool)
	sampler.Sample(ctx)
	if _, ok := sampler.DeliveryHealth(); !ok {
		t.Fatal("failed to sample delivery state")
	}
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != "bot_database_state" {
			continue
		}
		for _, metric := range family.Metric {
			if len(metric.Label) == 1 && metric.Label[0].GetValue() == state {
				if metric.GetGauge().GetValue() != want {
					t.Fatalf("%s expected %v", state, want)
				}
				return
			}
		}
	}
	t.Fatalf("missing %s", state)
}

func TestUnlinkedVotePolls(t *testing.T) {
	pool, ctx := newTestPool(t)
	_, err := pool.Exec(ctx, `INSERT INTO early_telegram_vote(telegram_poll_id,update_id,user_id,option_index,display_name,received_at) VALUES
 ('unknown',1,1,1,'',now()-interval '6 minutes'),
 ('unknown',2,1,2,'',now()-interval '6 minutes'),
 ('recent',3,2,1,'',now()),
 ('survey',4,3,1,'',now()-interval '10 minutes');
 INSERT INTO telegram_chat(id,title) VALUES(-1,'Fixture');
 INSERT INTO settings_survey_poll(poll_id,chat_id,payload) VALUES('survey',-1,'{}')`)
	if err != nil {
		t.Fatal(err)
	}
	assertPollDeliveryState(t, ctx, pool, "unlinked_vote_polls", 1)
	if _, err := pool.Exec(ctx, "DELETE FROM early_telegram_vote WHERE telegram_poll_id='unknown'"); err != nil {
		t.Fatal(err)
	}
	assertPollDeliveryState(t, ctx, pool, "unlinked_vote_polls", 0)
}

func TestStatePlanReuse(t *testing.T) {
	pool, ctx := newTestPool(t)
	if _, err := pool.Exec(ctx, `INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,next_attempt_at,attempts)
 SELECT gen_random_uuid(),'TEST',i::text,'telegram.test','{}',now(),now(),$1 FROM generate_series(1,500) i`, common.OutboxMaxAttempts-1); err != nil {
		t.Fatal(err)
	}
	reg := prometheus.NewRegistry()
	sampler := pg.NewStateSampler(reg, pool)
	for i := range 7 {
		if i == 3 {
			if _, err := pool.Exec(ctx, `UPDATE outbox_event SET attempts=attempts+1`); err != nil {
				t.Fatal(err)
			}
		}
		start := time.Now()
		sampler.Sample(ctx)
		elapsed := time.Since(start)
		families, err := reg.Gather()
		if err != nil {
			t.Fatal(err)
		}
		want := map[string]float64{"outbox_exhausted": 0, "outbox_due": 500}
		if i >= 3 {
			want["outbox_exhausted"], want["outbox_due"] = 500, 0
		}
		for _, f := range families {
			if f.GetName() != "bot_database_state" {
				continue
			}
			for _, m := range f.Metric {
				name := m.Label[0].GetValue()
				if v, ok := want[name]; ok && m.GetGauge().GetValue() == v {
					delete(want, name)
				}
			}
		}
		if len(want) != 0 {
			t.Fatalf("sample %d missing expected values %v", i, want)
		}
		var generic, custom int
		err = pool.QueryRow(ctx, `SELECT generic_plans,custom_plans FROM pg_prepared_statements WHERE statement LIKE 'WITH unavailable AS (%' AND statement LIKE '%settlement_backlog%'`).Scan(&generic, &custom)
		if err != nil {
			t.Fatal(err)
		}
		t.Logf("plans=%d/%d elapsed=%v", generic, custom, elapsed)
		if generic != i+1 || custom != 0 {
			t.Errorf("unexpected plans=%d/%d", generic, custom)
		}
	}
}
