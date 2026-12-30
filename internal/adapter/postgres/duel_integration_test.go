//go:build integration

package postgres_test

import (
	"context"
	"errors"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
	"github.com/jackc/pgx/v5/pgxpool"
)

type duelFixture struct {
	t                  *testing.T
	pool               *pgxpool.Pool
	ctx                context.Context
	repo               *pg.ScoringRepository
	poll               common.PollID
	chat               common.ChatID
	host, guest, other common.UserID
	now, deadline      time.Time
}

func (f duelFixture) run(q string, args ...any) {
	f.t.Helper()
	if _, err := f.pool.Exec(f.ctx, q, args...); err != nil {
		f.t.Fatal(err)
	}
}

func newDuelFixture(t *testing.T) duelFixture {
	t.Helper()
	pool, ctx, poll := pendingPollFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	f := duelFixture{t: t, pool: pool, ctx: ctx, poll: poll, repo: pg.NewScoringRepository(pool), now: now, deadline: now.Add(time.Hour), chat: common.ChatID{Value: -883}, host: common.UserID{Value: 101}, guest: common.UserID{Value: 102}, other: common.UserID{Value: 103}}
	chats := pg.NewChatRepository(pool)
	if err := chats.SetEnabledGames(ctx, f.chat, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	var event common.EventID
	if err := pool.QueryRow(ctx, "SELECT m.event_id FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.id=$1", poll.Value).Scan(&event.Value); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.NewSubscriptionRepository(pool).Subscribe(ctx, subscription.EventSubscription{ChatID: f.chat, EventID: event, Active: true, SubscribedAt: now}); err != nil {
		t.Fatal(err)
	}
	f.run("UPDATE match_poll SET closes_at=$1,telegram_message_id=42,topic_id=17 WHERE id=$2", f.deadline, poll.Value)
	f.run("UPDATE esport_match SET scheduled_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", f.deadline, poll.Value)
	return f
}

func (f duelFixture) invite(scope scoring.DuelScope) common.RequestID {
	f.t.Helper()
	options, err := f.repo.DuelOptions(f.ctx, f.chat, f.now)
	if err != nil || len(options) != 1 {
		f.t.Fatalf("options %d: %v", len(options), err)
	}
	c, err := pg.NewChatRepository(f.pool).Find(f.ctx, f.chat)
	if err != nil {
		f.t.Fatal(err)
	}
	selection := scoring.DuelSelection{Scope: scope, Mask: 1, Fingerprint: scoring.DuelFingerprint(options, chat.ZoneOrDefault(c.Timezone))}
	id, err := f.repo.CreateDuel(f.ctx, f.chat, f.host, selection, f.now)
	if err != nil {
		f.t.Fatal(err)
	}
	same, err := f.repo.CreateDuel(f.ctx, f.chat, f.host, selection, f.now)
	if err != nil || same != id {
		f.t.Fatalf("duplicate invitation: %v", err)
	}
	return id
}

func TestDuelPrivacyAndCorrections(t *testing.T) {
	f := newDuelFixture(t)
	ctx, r := f.ctx, f.repo
	id := f.invite(scoring.DuelPicks)
	read := func() scoring.Duel {
		t.Helper()
		d, err := r.Duel(ctx, id, f.guest, f.now)
		if err != nil || len(d.Matches) != 1 {
			t.Fatalf("duel matches %d, err %v", len(d.Matches), err)
		}
		return d
	}
	if read().Matches[0].Guest != nil {
		t.Fatal("preview exposed a vote")
	}
	if err := r.AcceptDuel(ctx, id, f.host, f.now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("accepted own invitation")
	}
	if err := r.AcceptDuel(ctx, id, f.guest, f.now); err != nil {
		t.Fatal(err)
	}
	if err := r.AcceptDuel(ctx, id, f.other, f.now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("third player accepted")
	}
	if err := r.RevokeDuel(ctx, id, f.host); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("revoked accepted duel")
	}
	if _, err := r.Duel(ctx, id, f.other, f.now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("third player read history")
	}
	if _, err := r.DuelSeat(ctx, id, f.other, f.now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("third player read seats")
	}
	for _, user := range []common.UserID{f.host, f.guest} {
		history, err := r.Duels(ctx, f.chat, user, f.now, 0)
		if err != nil || len(history) != 1 || history[0].ID != id {
			t.Fatalf("missing history: %v", err)
		}
	}
	f.run("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) VALUES($1,101,0,$2)", f.poll.Value, f.now)
	if m := read().Matches[0]; m.Host != nil || m.Guest != nil || m.Actual != nil {
		t.Fatal("open votes visible")
	}
	f.run("UPDATE match_poll SET status='CLOSED' WHERE id=$1", f.poll.Value)
	if m := read().Matches[0]; m.Host == nil || m.Guest == nil || m.Actual != nil {
		t.Fatal("closed vote missing")
	}
	f.run("UPDATE esport_match SET status='FINISHED',first_score=2,second_score=0,finished_at=$2 WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)", f.poll.Value, f.deadline.Add(time.Hour))
	f.run("INSERT INTO match_settlement(poll_id,result_hash,settled_at)VALUES($1,'result',$2)", f.poll.Value, f.deadline.Add(time.Hour))
	f.run("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) SELECT $1,u,3,'EXACT_SCORE',$2 FROM generate_series(101,102) u", f.poll.Value, f.deadline.Add(time.Hour))
	d := read()
	if !d.Finished || d.Score().Played != 1 || d.Score().GuestPoints != 3 || d.Score().HostPoints != 3 {
		t.Fatal("missing or duplicate awards")
	}
	f.run("UPDATE match_settlement SET revision=revision+1 WHERE poll_id=$1", f.poll.Value)
	f.run("DELETE FROM score_award WHERE poll_id=$1", f.poll.Value)
	f.run("UPDATE esport_match SET second_score=1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)", f.poll.Value)
	if d = read(); !d.Matches[0].Corrected || d.Score().HostPoints != 0 || d.Score().Played != 1 {
		t.Fatal("late correction missing")
	}
	f.run("UPDATE match_poll SET status='CANCELLED' WHERE id=$1", f.poll.Value)
	if d, err := r.Duel(ctx, id, f.guest, f.now); err != nil || len(d.Matches) > 0 || d.Score().Played > 0 {
		t.Fatal("cancelled match counted")
	}
}

func TestDuelOneSeatAndStaleScopes(t *testing.T) {
	f := newDuelFixture(t)
	ctx, r := f.ctx, f.repo
	day, event, picks := f.invite(scoring.DuelDay), f.invite(scoring.DuelEvent), f.invite(scoring.DuelPicks)
	if err := r.RevokeDuel(ctx, picks, f.guest); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("non-host revoked")
	}
	if err := r.RevokeDuel(ctx, picks, f.host); err != nil {
		t.Fatal(err)
	}
	if _, err := r.DuelSeat(ctx, picks, f.guest, f.now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("revoked link usable")
	}
	if _, err := r.DuelSeat(ctx, day, f.guest, f.deadline); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("expired link usable")
	}
	results := make(chan error, 2)
	for _, user := range []common.UserID{f.guest, f.other} {
		go func() { results <- r.AcceptDuel(ctx, event, user, f.now) }()
	}
	won := 0
	for range 2 {
		if err := <-results; err == nil {
			won++
		} else if !errors.Is(err, scoring.ErrDuelUnavailable) {
			t.Fatal(err)
		}
	}
	if won != 1 {
		t.Fatal("concurrent seat allocation")
	}
	f.run("UPDATE match_poll SET status='CLOSED' WHERE id=$1", f.poll.Value)
	if err := r.AcceptDuel(ctx, day, f.other, f.now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("accepted after early closure")
	}
	f.run("UPDATE match_poll SET status='OPEN',closes_at=$1,published_at=$2,telegram_message_id=43 WHERE id<>$3", f.deadline.Add(time.Hour), f.now.Add(time.Second), f.poll.Value)
	d, err := r.Duel(ctx, event, f.host, f.now.Add(time.Minute))
	if err != nil || len(d.Matches) != 2 || d.Matches[1].Host != nil {
		t.Fatalf("new tournament poll: %v", err)
	}
}

func TestDuelLinksTrackAvailabilityWithoutLosingTheMatch(t *testing.T) {
	f := newDuelFixture(t)
	id, preview := f.invite(scoring.DuelPicks), f.invite(scoring.DuelEvent)
	if err := f.repo.AcceptDuel(f.ctx, id, f.guest, f.now); err != nil {
		t.Fatal(err)
	}
	check := func(stage string, now time.Time, available bool) {
		t.Helper()
		d, err := f.repo.Duel(f.ctx, id, f.guest, now)
		if err != nil || len(d.Matches) != 1 || d.Finished {
			t.Fatalf("%s: lost accepted duel: %v", stage, err)
		}
		m := d.Matches[0]
		if m.Guest != nil || m.Host != nil || m.Actual != nil || m.Closed {
			t.Errorf("%s: revealed a pick before closure", stage)
		}
		if available {
			if m.MessageID == nil || *m.MessageID != 42 || m.TopicID == nil || *m.TopicID != 17 {
				t.Errorf("%s: missing original poll", stage)
			}
		} else if m.MessageID != nil || m.TopicID != nil {
			t.Errorf("%s: obsolete link", stage)
		}
		_, err = f.repo.Duel(f.ctx, preview, f.other, now)
		if (available && err != nil) || (!available && !errors.Is(err, scoring.ErrDuelUnavailable)) {
			t.Errorf("%s: unusable invitation or incorrect preview: %v", stage, err)
		}
	}
	now := f.now.Add(time.Minute)
	check("eligible", now, true)
	check("deadline", f.deadline, false)
	const current = " WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)"
	f.run("UPDATE esport_match SET scheduled_at=$2"+current, f.poll.Value, f.deadline.Add(time.Hour))
	check("postponed", now, false)
	f.run("UPDATE esport_match SET scheduled_at=$2,actual_started_at=$3"+current, f.poll.Value, f.deadline, now)
	check("early start", now, false)
	f.run("UPDATE esport_match SET actual_started_at=NULL"+current, f.poll.Value)
	check("restored", now, true)
	f.run("UPDATE event_subscription SET active=false WHERE chat_id=$1", f.chat.Value)
	check("subscription disabled", now, false)
	f.run("UPDATE event_subscription SET active=true WHERE chat_id=$1", f.chat.Value)
	check("resubscribed", now, true)
	f.run("UPDATE match_poll SET status='OPEN',closes_at=$1,published_at=$2,telegram_message_id=43 WHERE id<>$3", f.deadline.Add(time.Hour), now, f.poll.Value)
	f.run("UPDATE esport_match SET scheduled_at=$1 WHERE id IN (SELECT match_id FROM match_poll WHERE id<>$2)", f.deadline.Add(time.Hour), f.poll.Value)
	if d, err := f.repo.Duel(f.ctx, preview, f.other, now); err != nil || len(d.Matches) != 2 {
		t.Fatal("event preview missed new poll")
	}
	f.run("UPDATE match_poll SET status='CLOSED' WHERE id=$1", f.poll.Value)
	if _, err := f.repo.Duel(f.ctx, preview, f.other, now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Fatal("one new poll masked a closed invitation poll")
	}
	f.run("UPDATE event_subscription SET active=false WHERE chat_id=$1", f.chat.Value)
	d, err := f.repo.Duel(f.ctx, id, f.host, now)
	if err != nil || len(d.Matches) != 1 || !d.Matches[0].Closed || d.Matches[0].Guest == nil {
		t.Fatal("subscription change hid the closed comparison")
	}
}

func TestDuelPreviewRejectsPollMovedToDifferentDay(t *testing.T) {
	f := newDuelFixture(t)
	id := f.invite(scoring.DuelDay)
	f.run("UPDATE match_poll SET status='OPEN',closes_at=$1,published_at=$2,telegram_message_id=43 WHERE id<>$3", f.deadline, f.now, f.poll.Value)
	f.run("UPDATE match_poll SET closes_at=$1 WHERE id=$2", f.deadline.Add(48*time.Hour), f.poll.Value)
	f.run("UPDATE esport_match m SET scheduled_at=p.closes_at FROM match_poll p WHERE p.match_id=m.id AND p.chat_id=$1", f.chat.Value)
	if _, err := f.repo.Duel(f.ctx, id, f.guest, f.now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Error("new poll hid a change of day for the initial match")
	}
	if err := f.repo.AcceptDuel(f.ctx, id, f.guest, f.now); !errors.Is(err, scoring.ErrDuelUnavailable) {
		t.Error("accepted a different set of matches")
	}
}
