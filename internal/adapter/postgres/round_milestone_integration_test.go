//go:build integration

package postgres_test

import (
	"context"
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"errors"
	"testing"
	"time"
)

func TestRoundMilestonePreservesHighWaterAndRollsBack(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewMilestoneRepository(pool)
	chatID, userID := common.ChatID{Value: -73}, common.UserID{Value: 73}
	now := time.Now().UTC()
	// Counts need no foreign keys in the progress table. A high-water mark must never fall.
	if _, err := pool.Exec(ctx, `INSERT INTO achievement_progress VALUES ($1,$2,'correct',1000,$3)`, chatID.Value, userID.Value, now); err != nil {
		t.Fatal(err)
	}
	if err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
		got, err := repo.AdvanceMilestone(ctx, chatID, userID, scoring.MilestoneCorrect, now)
		if err != nil || got != 0 {
			t.Fatalf("decreased total: %d %v", got, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var high int
	if err := pool.QueryRow(ctx, `SELECT high_water FROM achievement_progress WHERE chat_id=$1`, chatID.Value).Scan(&high); err != nil || high != 1000 {
		t.Fatalf("high water %d %v", high, err)
	}
	rollback := errors.New("rollback")
	err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
		if _, err := repo.AdvanceMilestone(ctx, chatID, userID, scoring.MilestoneGold, now); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	var count int
	if err := pool.QueryRow(ctx, `SELECT COUNT(*) FROM achievement_progress WHERE kind='gold'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("rollback count %d %v", count, err)
	}
}

func TestCorrectMilestoneCountsOutcomesAndExactScoresOnce(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewMilestoneRepository(pool)
	now := time.Now().UTC()
	chatID, userID := common.ChatID{Value: -74}, common.UserID{Value: 74}
	_, err := pool.Exec(ctx, `INSERT INTO telegram_chat(id,title) VALUES ($1,'Round test');`, chatID.Value)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO telegram_user(id,display_name) VALUES ($1,'Test')`, userID.Value); err != nil {
		t.Fatal(err)
	}
	var eventID string
	if err := pool.QueryRow(ctx, `INSERT INTO tournament_event(id,game_id,provider_id,external_id,name,status)
 SELECT gen_random_uuid(),g.id,p.id,'round-test','Round test','RUNNING' FROM game g,data_provider p WHERE g.code='CS2' AND p.code='PANDASCORE' RETURNING id::text`).Scan(&eventID); err != nil {
		t.Fatal(err)
	}
	seed := func(ctx context.Context, n int, prefix string) error {
		_, err := pool.Exec(ctx, `WITH matches AS (
 INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size)
 SELECT gen_random_uuid(),e.id,e.provider_id,$5||i,'FINISHED','BEST_OF',3 FROM tournament_event e,generate_series(1,$4::int) i WHERE e.id=$1::uuid RETURNING id
 ), polls AS (
 INSERT INTO match_poll(id,chat_id,match_id,status,closes_at)
 SELECT gen_random_uuid(),$2,id,'CLOSED',now() FROM matches RETURNING id
 ) , options AS (
 INSERT INTO poll_option(poll_id,option_index,first_score,second_score) SELECT id,0,2,0 FROM polls RETURNING poll_id
 ), votes AS (
 INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) SELECT poll_id,$3,0,now() FROM options RETURNING poll_id
 ) INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at)
 SELECT poll_id,$3,1,CASE WHEN row_number() OVER ()%2=0 THEN 'OUTCOME' ELSE 'EXACT_SCORE' END,now() FROM votes`, eventID, chatID.Value, userID.Value, n, prefix)
		return err
	}
	if err := seed(ctx, 999, "initial-"); err != nil {
		t.Fatal(err)
	}
	advance := func(want int) {
		t.Helper()
		if err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
			got, err := repo.AdvanceMilestone(ctx, chatID, userID, scoring.MilestoneCorrect, now)
			if err != nil {
				return err
			}
			if got != want {
				t.Fatalf("milestone %d want %d", got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	advance(0)
	if err := seed(ctx, 1, "crossing-"); err != nil {
		t.Fatal(err)
	}
	rollback := errors.New("rollback claim")
	if err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
		got, err := repo.AdvanceMilestone(ctx, chatID, userID, scoring.MilestoneCorrect, now)
		if err != nil {
			return err
		}
		if got != 1000 {
			t.Fatalf("rolled back claim %d", got)
		}
		return rollback
	}); !errors.Is(err, rollback) {
		t.Fatal(err)
	}
	results := make(chan int, 2)
	errs := make(chan error, 2)
	for range 2 {
		go func() {
			var got int
			err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
				var err error
				got, err = repo.AdvanceMilestone(ctx, chatID, userID, scoring.MilestoneCorrect, now)
				return err
			})
			results <- got
			errs <- err
		}()
	}
	sum := 0
	for range 2 {
		sum += <-results
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if sum != 1000 {
		t.Fatalf("concurrent claims sum %d", sum)
	}
	advance(0)
	if _, err := pool.Exec(ctx, `WITH events AS (
 INSERT INTO tournament_event(id,game_id,provider_id,external_id,name,status)
 SELECT gen_random_uuid(),e.game_id,e.provider_id,'gold-'||i,'Gold test','FINISHED'
 FROM tournament_event e,generate_series(1,10) i WHERE e.id=$1::uuid RETURNING id
 ) INSERT INTO event_medal(chat_id,event_id,user_id,place,awarded_at)
 SELECT $2,id,$3,1,now() FROM events`, eventID, chatID.Value, userID.Value); err != nil {
		t.Fatal(err)
	}
	for _, want := range []int{10, 0} {
		if err := pg.RunInTx(ctx, pool, func(ctx context.Context) error {
			got, err := repo.AdvanceMilestone(ctx, chatID, userID, scoring.MilestoneGold, now)
			if err != nil {
				return err
			}
			if got != want {
				t.Fatalf("gold %d want %d", got, want)
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
}
