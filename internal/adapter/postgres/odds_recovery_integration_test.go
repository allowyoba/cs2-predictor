//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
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
	if err := workers[0].RecoverGameOddsVotes(ctx); err != nil {
		t.Fatal(err)
	}
	check(0, 65)
	for _, worker := range workers[:2] {
		go func() { done <- worker.BindGameBot(ctx, 1) }()
	}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	for _, invalid := range []int64{0, -1, 2} {
		if err := workers[2].BindGameBot(ctx, invalid); err == nil {
			t.Fatal("accepted invalid or conflicting gateway")
		}
	}
	// Mixed versions can briefly overlap when ownership moves to Game.
	go func() { done <- workers[0].RecoverOddsVotes(ctx, 1) }()
	for _, worker := range workers[1:] {
		go func() { done <- worker.RecoverGameOddsVotes(ctx) }()
	}
	for range workers {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	check(65, 0)
	recoverOnce := func() {
		t.Helper()
		if err := workers[0].RecoverGameOddsVotes(ctx); err != nil {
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

func TestOddsReceiptDuringVote(t *testing.T) {
	pool, ctx, p, start := closedOddsFixture(t)
	repo := pg.NewOddsRepository(pool)
	receive := func(id int64) error {
		at := start.Add(-time.Second)
		lease, err := pg.NewUpdateDeduplicator(pool).Begin(ctx, id, &at)
		if err != nil {
			return err
		}
		incoming, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		v := prediction.Vote{PollID: p.ID, UserID: common.UserID{Value: id}, DisplayName: "Player", OptionIndex: 0, VotedAt: at}
		return repo.EnqueueOddsVote(incoming, 1, id, lease.Token, p.ChatID, v)
	}
	if err := receive(1001); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if err := repo.ApplyOddsVote(pg.WithTx(ctx, tx), 1, 1001); err != nil {
		t.Fatal(err)
	}
	if err := receive(1002); err != nil {
		t.Fatal("second receipt blocked by first vote", err)
	}
	for _, lock := range []string{"FOR NO KEY UPDATE", "FOR UPDATE"} {
		_, err := pool.Exec(ctx, "SELECT id FROM match_poll WHERE id=$1 "+lock+" NOWAIT", p.ID.Value)
		var busy *pgconn.PgError
		if !errors.As(err, &busy) || busy.Code != "55P03" {
			t.Fatalf("expected conflicting %s lock", lock)
		}
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	const key = "mixed-receipts"
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET telegram_poll_id=$2 WHERE id=$1", p.ID.Value, key); err != nil {
		t.Fatal(err)
	}
	polls := pg.NewPredictionRepository(pool)
	accepted, err := polls.EnqueueTelegramVote(ctx, 1, key, prediction.TelegramVote{UserID: common.UserID{Value: 1004}, UpdateID: 1004, ReceivedAt: start.Add(-time.Second), OptionIDs: []int{1}, DisplayName: "Player"})
	if !accepted || err != nil {
		t.Fatal("native vote missing", err)
	}
	entered := false
	err = polls.WithTelegramPoll(ctx, key, func(context.Context, prediction.Poll) error {
		entered = true
		return receive(1003)
	})
	if !entered || err != nil {
		t.Fatal("receipt blocked by native vote", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE telegram_odds_vote_inbox SET retry_at=now()"); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecoverOddsVotes(ctx, 1); err != nil {
		t.Fatal(err)
	}
	var votes, left int
	err = pool.QueryRow(ctx, `SELECT count(*),(SELECT count(*) FROM telegram_odds_vote_inbox)
 FROM odds_prediction_vote WHERE poll_id=$1 AND voted_at=$2`, p.ID.Value, start.Add(-time.Second)).Scan(&votes, &left)
	if err != nil || votes != 3 || left != 0 {
		t.Fatal("lost receipts after rollback", votes, left, err)
	}
}

func TestOddsRecoveryFairness(t *testing.T) {
	pool, ctx, busy, start := closedOddsFixture(t)
	other := busy
	other.ID = common.NewPollID()
	other.ChatID = common.ChatID{Value: -884}
	if _, err := pool.Exec(ctx, "INSERT INTO telegram_chat(id,title) VALUES(-884,'Independent')"); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.NewPredictionRepository(pool).SavePoll(ctx, other); err != nil {
		t.Fatal(err)
	}
	repo := pg.NewOddsRepository(pool)
	if err := repo.BindGameBot(ctx, 1); err != nil {
		t.Fatal(err)
	}
	for i, p := range []prediction.Poll{busy, other} {
		n := 32
		if i == 1 {
			n = 1
		}
		_, err := pool.Exec(ctx, `INSERT INTO telegram_odds_vote_inbox(bot_id,update_id,poll_id,chat_id,user_id,option_index,display_name,received_at,retry_at)
 SELECT 1,i+$4::int,$1,$2,i+$4::int,0,'Fixture',$3,now() FROM generate_series(1,$5::int) i`, p.ID.Value, p.ChatID.Value, start.Add(-time.Second), i*32, n)
		if err != nil {
			t.Fatal(err)
		}
	}
	assertVotes := func(want int) {
		t.Helper()
		var votes, independent, pending int
		err := pool.QueryRow(ctx, `SELECT count(*),count(*) FILTER(WHERE poll_id=$1 AND voted_at=$2),
    (SELECT count(*) FROM telegram_odds_vote_inbox) FROM odds_prediction_vote`, other.ID.Value, start.Add(-time.Second)).Scan(&votes, &independent, &pending)
		if err != nil || votes != want || independent != 1 || pending != 33-want {
			t.Fatalf("votes=%d independent=%d pending=%d err=%v", votes, independent, pending, err)
		}
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err = tx.Exec(ctx, "SELECT id FROM match_poll WHERE id=$1 FOR UPDATE", busy.ID.Value); err != nil {
		t.Fatal(err)
	}
	limit, cancel := context.WithTimeout(ctx, 4*time.Second)
	defer cancel()
	err = repo.RecoverGameOddsVotes(limit)
	if limit.Err() != nil {
		t.Error("one busy poll exhausted the recovery window")
	}
	if err == nil {
		t.Error("poll lock timeout was not reported")
	}
	assertVotes(1)
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE telegram_odds_vote_inbox SET retry_at=now()"); err != nil {
		t.Fatal(err)
	}
	if err := repo.RecoverGameOddsVotes(ctx); err != nil {
		t.Fatal(err)
	}
	assertVotes(33)
}
