//go:build integration

package postgres_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func BenchmarkTournamentSettlement(b *testing.B) {
	for _, s := range []struct{ polls, players int }{{14, 3}, {107, 14}, {1, 1000}} {
		b.Run(fmt.Sprintf("%dx%d", s.polls, s.players), func(b *testing.B) {
			benchmarkTournament(b, s.polls, s.players)
		})
	}
}

func benchmarkTournament(b *testing.B, polls, players int) {
	pool, ctx, m := normalizationFixture(b)
	catalog := pg.NewCompetitionRepository(pool)
	period := scoring.ForEvent(m.EventID)
	group := common.ChatID{Value: -883}
	m.Status = competition.MatchFinished
	m.Score = &competition.MatchScore{First: 2}
	exec := func(sql string, args ...any) {
		b.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			b.Fatal(err)
		}
	}
	exec("INSERT INTO telegram_user(id,display_name) SELECT n,'Player' FROM generate_series(1,$1::integer) n", players)
	awards := make([][]scoring.Award, polls)
	for i := range polls {
		if i > 0 {
			m.ID = common.NewMatchID()
			m.ExternalID = fmt.Sprintf("match-%d", i)
		}
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			b.Fatal(err)
		}
		id := common.NewPollID()
		exec(`INSERT INTO match_poll(id,chat_id,match_id,status,closes_at)
		      VALUES($1,$2,$3,'CLOSED',now())`, id.Value, group.Value, m.ID.Value)
		for user := 1; user <= players; user++ {
			awards[i] = append(awards[i], scoring.Award{PollID: id, UserID: common.UserID{Value: int64(user)}, Kind: scoring.AwardExactScore, Points: 2})
		}
	}
	exec("INSERT INTO poll_option(poll_id,option_index,first_score,second_score) SELECT id,0,2,0 FROM match_poll")
	exec(`INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at)
		SELECT p.id, u.id,0,now()-interval '1 hour' FROM match_poll p CROSS JOIN telegram_user u`)
	reg := prometheus.NewRegistry()
	cfg := pool.Config()
	cfg.ConnConfig.Tracer = app.NewDatabaseTracer(reg)
	traced, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		b.Fatal(err)
	}
	defer traced.Close()
	if err := traced.Ping(ctx); err != nil {
		b.Fatal(err)
	}
	repo := pg.NewScoringRepository(traced)
	for b.Loop() {
		for _, batch := range awards {
			now := time.Now().UTC()
			for j := range batch {
				batch[j].AwardedAt = now
			}
			err := pg.RunInTx(ctx, traced, func(tx context.Context) error {
				if err := repo.ReplaceAwards(tx, batch[0].PollID, batch); err != nil {
					return err
				}
				rows, err := repo.SettlementRanks(tx, group, period)
				if err == nil && len(rows) != players {
					return fmt.Errorf("expected %d players, got %d", players, len(rows))
				}
				return err
			})
			if err != nil {
				b.Fatal(err)
			}
		}
	}
	families, err := reg.Gather()
	if err != nil {
		b.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() != "database_queries_total" {
			continue
		}
		var count float64
		for _, metric := range f.Metric {
			count += metric.GetCounter().GetValue()
		}
		b.ReportMetric(count/float64(b.N*polls), "SQL/poll")
	}
}
