//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func TestFavoritesScopeReminderAndSchedule(t *testing.T) {
	f := newDuelFixture(t)
	ctx, repo := f.ctx, pg.NewChatRepository(f.pool)
	predictions := pg.NewPredictionRepository(f.pool)
	f.run("UPDATE match_poll SET reminded_at=$1 WHERE id=$2", f.now, f.poll.Value)
	list, more, err := repo.TeamList(ctx, f.host, f.chat, 0)
	if err != nil || len(list) != 2 || more || list[0].Saved || list[0].Subscribed {
		t.Fatalf("suggestions: %v", err)
	}
	team := list[0].Team
	for range 2 {
		if err := repo.SaveFavorite(ctx, f.host, team, true); err != nil {
			t.Fatal(err)
		}
	}
	other, _, err := repo.TeamList(ctx, f.guest, common.ChatID{}, 0)
	if err != nil || len(other) > 0 {
		t.Fatal("other user")
	}
	detail, err := repo.TeamChoice(ctx, f.host, f.chat, team)
	if err != nil || !detail.Saved || detail.Subscribed {
		t.Fatal("group subscription changed")
	}
	mode, err := repo.ReminderMode(ctx, f.host)
	if err != nil || mode != subscription.RemindersOff {
		t.Fatal("implicit opt in")
	}
	f.run("UPDATE esport_match SET scheduled_at=NULL WHERE external_id='prior-reminder-match'")
	schedule := func(id common.ChatID) int {
		t.Helper()
		items, err := f.repo.SubscriptionSchedule(ctx, id, competition.GameCS2, f.now, 10, true)
		if err != nil {
			t.Fatal(err)
		}
		if id.Value > 0 && len(items) > 0 && items[0].MessageID != nil {
			t.Fatal("personal schedule exposed group link")
		}
		return len(items)
	}
	if schedule(common.ChatID(f.host)) != 1 || schedule(common.ChatID(f.guest)) != 0 {
		t.Fatal("private feed")
	}
	if err := repo.SaveFavorite(ctx, f.host, list[1].Team, true); err != nil || schedule(common.ChatID(f.host)) != 1 {
		t.Fatal("double favorite")
	}
	set := func(m subscription.ReminderMode) {
		t.Helper()
		if err := repo.SetReminderMode(ctx, f.host, m); err != nil {
			t.Fatal(err)
		}
		actual, err := repo.ReminderMode(ctx, f.host)
		if err != nil || actual != m {
			t.Fatalf("mode: %v", err)
		}
	}
	check := func(eligible, deliver bool) {
		t.Helper()
		users, err := predictions.PendingReminderParticipants(ctx, f.chat, f.poll, f.now.Add(-time.Hour))
		if err != nil || (len(users) == 1) != eligible || len(users) > 1 {
			t.Fatalf("queue filter: %v", err)
		}
		target, err := predictions.PollReminderTarget(ctx, f.poll, f.host, f.now, f.now.Add(2*time.Hour), f.now)
		if err != nil || (!target.ClosesAt.IsZero()) != deliver {
			t.Fatalf("delivery check: %v", err)
		}
	}
	check(true, false)
	set(subscription.RemindersFavorites)
	check(true, true)
	for _, choice := range list {
		if err := repo.SaveFavorite(ctx, f.host, choice.Team, false); err != nil {
			t.Fatal(err)
		}
	}
	check(false, false)
	if schedule(common.ChatID(f.host)) != 0 || schedule(f.chat) != 1 {
		t.Fatal("personal removal changed group")
	}
	set(subscription.RemindersAll)
	check(true, true)
	set(subscription.RemindersOff)
	check(true, false)
	if repo.SetReminderMode(ctx, f.host, "bad") == nil {
		t.Fatal("invalid mode")
	}
}

func TestTeamFormClosedResultsOnly(t *testing.T) {
	f := newDuelFixture(t)
	choices, _, err := pg.NewChatRepository(f.pool).TeamList(f.ctx, f.host, f.chat, 0)
	if err != nil || len(choices) != 2 {
		t.Fatal(err)
	}
	f.run("UPDATE esport_match SET status='FINISHED',first_score=2,second_score=0,finished_at=$1 WHERE external_id='prior-reminder-match'", f.now.Add(-time.Minute))
	f.run("UPDATE match_poll SET closes_at=$1 WHERE id<>$2", f.now.Add(-time.Hour), f.poll.Value)
	team := choices[0].Team
	form, err := f.repo.TeamForm(f.ctx, f.chat, f.host, team, f.now)
	if err != nil || len(form.Leaders) != 0 {
		t.Fatalf("unsettled: %v", err)
	}
	f.run("INSERT INTO match_settlement(poll_id,result_hash,settled_at) SELECT id,'done',$1 FROM match_poll WHERE id<>$2", f.now, f.poll.Value)
	f.run("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) SELECT id,102,3,'EXACT_SCORE',$1 FROM match_poll WHERE id<>$2", f.now, f.poll.Value)
	form, err = f.repo.TeamForm(f.ctx, f.chat, f.host, team, f.now)
	if err != nil || len(form.Leaders) != 3 || form.Mine.Rank != 2 || form.Mine.CorrectPredictions != 1 || form.Mine.Predictions != 1 {
		t.Fatalf("team rank: %v", err)
	}
	f.run("UPDATE esport_match SET first_score=1,second_score=1 WHERE external_id='prior-reminder-match'")
	form, err = f.repo.TeamForm(f.ctx, f.chat, f.host, team, f.now)
	if err != nil || form.Mine.CorrectPredictions != 0 {
		t.Fatal("corrected outcome")
	}
}
