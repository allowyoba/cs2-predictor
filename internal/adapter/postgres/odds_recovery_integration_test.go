//go:build integration

package postgres_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	pg "cybersport-predictor/internal/adapter/postgres"
)

type oddsRecoveryTrace struct {
	voteTrace
	beforeApply func()
}

func (tr *oddsRecoveryTrace) TraceQueryStart(ctx context.Context, c *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if tr.beforeApply != nil && strings.HasPrefix(q.SQL, "DELETE FROM telegram_odds_vote_inbox") {
		fn := tr.beforeApply
		tr.beforeApply = nil
		fn()
	}
	return tr.voteTrace.TraceQueryStart(ctx, c, q)
}

func TestParallelOddsRecovery(t *testing.T) {
	pool, ctx, p, start := closedOddsFixture(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(first, last int) {
		t.Helper()
		exec(`INSERT INTO telegram_odds_vote_inbox(bot_id,update_id,poll_id,chat_id,user_id,option_index,display_name,received_at,retry_at)
 SELECT 1,i,$1,$2,i,0,'Fixture',$3,now() FROM generate_series($4::int,$5::int) i`, p.ID.Value, p.ChatID.Value, start.Add(-time.Second), first, last)
	}
	check := func(votes, pending int) {
		t.Helper()
		var n, left, other int
		err := pool.QueryRow(ctx, `SELECT (SELECT count(*) FROM odds_prediction_vote WHERE poll_id=$1 AND voted_at=$2 AND option_index=0),
 count(*) FILTER(WHERE bot_id=1), count(*) FILTER(WHERE bot_id=2) FROM telegram_odds_vote_inbox`, p.ID.Value, start.Add(-time.Second)).Scan(&n, &left, &other)
		if err != nil || n != votes || left != pending || other != 1 {
			t.Fatal("incorrect recovery counts", n, left, other, err)
		}
	}
	var workers []*pg.OddsRepository
	var traces []*oddsRecoveryTrace
	for range 3 {
		cfg, err := pgxpool.ParseConfig(sharedDSN)
		if err != nil {
			t.Fatal(err)
		}
		cfg.MaxConns = 1
		trace := new(oddsRecoveryTrace)
		cfg.ConnConfig.Tracer = trace
		conn, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		workers = append(workers, pg.NewOddsRepository(conn))
		traces = append(traces, trace)
	}
	seed(1, 65)
	exec(`INSERT INTO telegram_odds_vote_inbox(bot_id,update_id,poll_id,chat_id,user_id,option_index,display_name,received_at,retry_at)
 SELECT 2,update_id,poll_id,chat_id,user_id,1,display_name,received_at,retry_at FROM telegram_odds_vote_inbox WHERE update_id=1`)
	done := make(chan error, len(workers))
	for _, worker := range workers {
		go func() { done <- worker.RecoverOddsVotes(ctx, 1) }()
	}
	for range workers {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	check(65, 0)
	recoverOnce := func() {
		t.Helper()
		if err := workers[0].RecoverOddsVotes(ctx, 1); err != nil {
			t.Fatal(err)
		}
	}
	traces[0].queries.Store(0)
	recoverOnce()
	if traces[0].queries.Load() != 1 {
		t.Fatal("extra idle queries")
	}
	seed(66, 66)
	traces[0].beforeApply = func() {
		exec("UPDATE telegram_odds_vote_inbox SET retry_at=retry_at+interval '1 minute' WHERE bot_id=1")
	}
	recoverOnce()
	check(65, 1)
	exec("UPDATE telegram_odds_vote_inbox SET retry_at=now() WHERE bot_id=1")
	recoverOnce()
	check(66, 0)
	seed(67, 67)
	traces[0].beforeApply = func() {
		if err := workers[1].ApplyOddsVote(ctx, 1, 67); err != nil {
			t.Fatal(err)
		}
	}
	recoverOnce()
	check(67, 0)
	var revisions int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM odds_vote_revision WHERE poll_id=$1", p.ID.Value).Scan(&revisions); err != nil || revisions != 0 {
		t.Fatal("unexpected duplicate revision", err)
	}
}
