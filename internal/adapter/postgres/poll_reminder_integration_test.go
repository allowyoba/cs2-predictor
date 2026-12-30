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

func TestManagedReminderTracksCurrentPollContext(t *testing.T) {
	f := newDuelFixture(t)
	repo := pg.NewPredictionRepository(f.pool)
	catalog := pg.NewCompetitionRepository(f.pool)
	chats := pg.NewChatRepository(f.pool)
	if err := chats.SetReminderMode(f.ctx, f.host, subscription.RemindersAll); err != nil {
		t.Fatal(err)
	}
	f.run("UPDATE telegram_user SET dm_reachable=true WHERE id=$1", f.host.Value)
	source, err := repo.FindPoll(f.ctx, f.poll)
	if err != nil || source == nil {
		t.Fatal("missing fixture poll")
	}
	m, err := catalog.FindMatch(f.ctx, source.MatchID)
	if err != nil || m == nil || !m.ParticipantsKnown() {
		t.Fatal("missing fixture teams")
	}
	f.run("UPDATE match_poll SET first_team_id=$2,second_team_id=$3,bot_managed_deadline=true WHERE id=$1", f.poll.Value, m.FirstTeam.ID.Value, m.SecondTeam.ID.Value)
	save := func(m competition.Match) {
		t.Helper()
		if _, err := catalog.SaveMatch(f.ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	check := func(step string, want bool) {
		t.Helper()
		f.run("UPDATE match_poll SET reminded_at=NULL WHERE id=$1", f.poll.Value)
		due, err := repo.PollsAwaitingReminder(f.ctx, f.now, f.now.Add(2*time.Hour), 10)
		if err != nil {
			t.Fatal(err)
		}
		if (len(due) == 1) != want || len(due) > 1 {
			t.Errorf("%s: wrong candidate selection", step)
		}
		claimed, err := repo.ClaimReminder(f.ctx, f.poll, f.deadline, f.now)
		if err != nil {
			t.Fatal(err)
		}
		if claimed != want {
			t.Errorf("%s: wrong reminder claim", step)
		}
		// A correction can arrive after this message entered the outbox.
		f.run("UPDATE match_poll SET reminded_at=$2 WHERE id=$1", f.poll.Value, f.now)
		target, err := repo.PollReminderTarget(f.ctx, f.poll, f.host, f.now, f.now.Add(2*time.Hour), f.now)
		if err != nil {
			t.Fatal(err)
		}
		if target.ClosesAt.IsZero() == want {
			t.Errorf("%s: stale delivery target", step)
		}
		if want && (target.FirstTeam != m.FirstTeam.Name || target.SecondTeam != m.SecondTeam.Name || target.ChatTitle != "Updated") {
			t.Errorf("%s: lost poll order or group name", step)
		}
	}
	f.run("UPDATE telegram_chat SET title='Updated' WHERE id=$1", f.chat.Value)
	check("open", true)
	s := *m
	s.Status = competition.MatchPostponed
	s.ScheduledAt = nil
	save(s)
	check("undated", false)
	s.ScheduledAt = &f.deadline
	save(s)
	check("restored", true)
	early := f.now.Add(-time.Minute)
	s.ActualStartedAt = &early
	save(s)
	check("started", false)
	s = *m
	s.FirstTeam, s.SecondTeam = m.SecondTeam, m.FirstTeam
	save(s)
	check("reversed", true)
	s.SecondTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "replacement", Name: "Replacement"}
	save(s)
	check("changed", false)
	save(*m)
	f.run("UPDATE event_subscription SET active=false WHERE chat_id=$1", f.chat.Value)
	check("unsubscribed", false)
	follows := pg.NewTargetSubscriptionRepository(f.pool)
	sub, err := follows.SubscribeTarget(f.ctx, subscription.TargetSubscription{ChatID: f.chat, Kind: subscription.TargetTeam, TargetID: m.FirstTeam.ID.Value.String(), SubscribedAt: f.now})
	if err != nil {
		t.Fatal(err)
	}
	if err := follows.RecordFollowMatch(f.ctx, sub, m.ID); err != nil {
		t.Fatal(err)
	}
	check("following participant", true)
	if err := follows.UnsubscribeTarget(f.ctx, f.chat, sub.Kind, sub.TargetID); err != nil {
		t.Fatal(err)
	}
	check("target removed", false)
	f.run("UPDATE event_subscription SET active=true WHERE chat_id=$1", f.chat.Value)
	check("subscribed", true)
	f.run("UPDATE match_poll SET telegram_message_id=NULL WHERE id=$1", f.poll.Value)
	check("missing managed message", false)
	f.run("UPDATE match_poll SET bot_managed_deadline=false WHERE id=$1", f.poll.Value)
	check("legacy text reminder", true)
}

func TestReminderAudienceUsesCurrentChatAndRecentPlayers(t *testing.T) {
	f := newDuelFixture(t)
	repo := pg.NewPredictionRepository(f.pool)
	cutoff := f.now.Add(-time.Hour)
	other := common.ChatID{Value: -884}
	foreign := common.NewPollID()
	f.run("INSERT INTO telegram_chat(id,title) VALUES($1,'Other')", other.Value)
	f.run(`INSERT INTO match_poll(id,chat_id,match_id,status,closes_at,telegram_poll_id)
		SELECT $1,$2,match_id,'OPEN',closes_at,'foreign-reminder' FROM match_poll WHERE id=$3`,
		foreign.Value, other.Value, f.poll.Value)
	f.run("INSERT INTO telegram_user(id,display_name) VALUES(104,'Other'),(105,'Expired')")
	f.run("INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES($1,0,2,0)", foreign.Value)
	f.run("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at) VALUES($1,104,0,$2)", foreign.Value, f.now)
	f.run(`INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at)
		SELECT id,105,0,$1 FROM match_poll WHERE telegram_poll_id='prior-reminder'`, cutoff.Add(-time.Second))
	f.run("UPDATE prediction_vote SET voted_at=$1 WHERE user_id=$2", cutoff, f.host.Value)
	players, err := repo.ChatParticipants(f.ctx, f.chat, cutoff)
	if err != nil || len(players) != 3 {
		t.Fatalf("recent players %d, error %v", len(players), err)
	}
	for _, player := range players {
		if player != f.host && player != f.guest && player != f.other {
			t.Fatal("foreign or expired player included")
		}
	}
	check := func(label string, group common.ChatID, id common.PollID, want int) {
		t.Helper()
		got, err := repo.PendingReminderParticipants(f.ctx, group, id, cutoff)
		if err != nil || len(got) != want || (want == 1 && got[0] != f.host) {
			t.Errorf("%s: got %d recipients, want %d, error %v", label, len(got), want, err)
		}
	}
	check("pending without recorded or buffered votes", f.chat, f.poll, 1)
	check("foreign poll", f.chat, foreign, 0)
	check("foreign history", other, f.poll, 0)
	check("missing poll", f.chat, common.NewPollID(), 0)
	f.run("UPDATE match_poll SET status='CLOSED' WHERE id=$1", f.poll.Value)
	check("already closed", f.chat, f.poll, 0)
}
