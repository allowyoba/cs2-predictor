//go:build integration

package postgres_test

import (
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

func playoffFixture(t *testing.T) (duelFixture, common.EventID) {
	t.Helper()
	f := newDuelFixture(t)
	cat := pg.NewCompetitionRepository(f.pool)
	var event common.EventID
	for _, current := range []bool{false, true} {
		var id common.MatchID
		if err := f.pool.QueryRow(f.ctx, "SELECT match_id FROM match_poll WHERE (id=$1)=$2", f.poll.Value, current).Scan(&id.Value); err != nil {
			t.Fatal(err)
		}
		m, err := cat.FindMatch(f.ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		stage := "Playoffs"
		name := "Semifinal 1: A vs B"
		if current {
			name = "Grand final: A vs B"
		}
		m.Stage = &stage
		m.Round = competition.ParsePlayoffRound(stage, name)
		if _, err = cat.SaveMatch(f.ctx, *m); err != nil {
			t.Fatal(err)
		}
		reloaded, err := cat.FindMatch(f.ctx, id)
		if err != nil || reloaded.Round != m.Round {
			t.Fatalf("round lost: %v", err)
		}
		event = m.EventID
	}
	f.chat = common.ChatID{Value: -1000000000883}
	chats := pg.NewChatRepository(f.pool)
	if _, err := chats.Save(f.ctx, chat.Settings{ChatID: f.chat, Locale: common.LocaleRU, Timezone: "UTC", Title: "Test", Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(f.ctx, f.chat, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.NewSubscriptionRepository(f.pool).Subscribe(f.ctx, subscription.EventSubscription{ChatID: f.chat, EventID: event, Active: true, SubscribedAt: f.now}); err != nil {
		t.Fatal(err)
	}
	f.run("UPDATE match_poll SET chat_id=$1", f.chat.Value)
	return f, event
}

func TestPlayoffBoardMatchesUserEventAndOpenPoll(t *testing.T) {
	f, event := playoffFixture(t)
	scope := scoring.PlayoffScope{User: f.guest, Game: competition.GameCS2, Chat: &f.chat, Now: f.now}
	read := func(s scoring.PlayoffScope) scoring.PlayoffBoard {
		t.Helper()
		b, err := f.repo.PlayoffBoard(f.ctx, s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	final := func(s scoring.PlayoffScope) scoring.PlayoffMatch {
		t.Helper()
		b := read(s)
		if b.Selected != event || len(b.Matches) != 2 || b.Matches[0].Round.Code != "semifinal" || b.Matches[0].Round.Slot != 1 || b.Matches[1].Round.Code != "grand_final" {
			t.Fatal("missing or misplaced rounds")
		}
		return b.Matches[1]
	}
	m := final(scope)
	if m.Predicted == nil || m.Predicted.String() != "2:0" || m.Points != nil || m.Actual != nil || m.PollURL != "https://t.me/c/883/17/42" || m.ClosesAt == nil || !m.ClosesAt.Equal(f.deadline) {
		t.Fatal("vote or link missing")
	}
	f.run(`UPDATE match_poll p SET first_team_id=b.team_id,second_team_id=a.team_id
 FROM match_team a JOIN match_team b ON b.match_id=a.match_id AND b.position=2
 WHERE p.id=$1 AND p.match_id=a.match_id AND a.position=1`, f.poll.Value)
	if m = final(scope); m.First != "B" || m.Second != "A" || m.Predicted == nil || m.Predicted.String() != "2:0" || m.PollURL == "" {
		t.Error("linked round changed the team or pick order of the poll")
	}
	aggregate := scope
	aggregate.Chat = nil
	if m = final(aggregate); m.First != "A" || m.Second != "B" || m.Predicted == nil || m.Predicted.String() != "0:2" || m.PollURL != "" {
		t.Error("unlinked round lost the match order")
	}
	f.run("UPDATE match_poll SET first_team_id=NULL,second_team_id=NULL WHERE id=$1", f.poll.Value)
	s := scope
	s.User = common.UserID{Value: 104}
	if m = final(s); m.Predicted != nil || m.PollURL == "" {
		t.Fatal("first-time participant saw another pick or lost link")
	}
	s.Chat = nil
	if len(read(s).Events) > 0 {
		t.Fatal("other users' history visible")
	}
	s = scope
	s.Chat = nil
	if m = final(s); m.PollURL != "" || m.Predicted == nil {
		t.Fatal("aggregate scope exposed group link or lost pick")
	}
	s = scope
	s.Event = common.NewEventID()
	if b := read(s); b.Selected != (common.EventID{}) || len(b.Matches) > 0 {
		t.Fatal("unknown tournament silently substituted")
	}
	s = scope
	s.Now = f.deadline
	if final(s).PollURL != "" {
		t.Fatal("link at deadline")
	}
	f.run("UPDATE esport_match SET scheduled_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", f.deadline.Add(time.Minute), f.poll.Value)
	if final(scope).PollURL != "" {
		t.Fatal("stale schedule link")
	}
	f.run("UPDATE esport_match SET scheduled_at=$1 WHERE id=(SELECT match_id FROM match_poll WHERE id=$2)", f.deadline, f.poll.Value)
	f.run("UPDATE event_subscription SET active=false WHERE chat_id=$1", f.chat.Value)
	if final(scope).PollURL != "" {
		t.Fatal("stale subscription link")
	}
	f.run("UPDATE match_poll SET status='CLOSED' WHERE id=$1", f.poll.Value)
	f.run("UPDATE esport_match SET status='FINISHED',first_score=2,second_score=0,finished_at=$2 WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)", f.poll.Value, f.deadline.Add(time.Hour))
	f.run("INSERT INTO match_settlement(poll_id,result_hash,settled_at)VALUES($1,'result',$2)", f.poll.Value, f.deadline.Add(time.Hour))
	f.run("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES($1,102,3,'EXACT_SCORE',$2)", f.poll.Value, f.deadline.Add(time.Hour))
	if m = final(scope); m.Points == nil || *m.Points != 3 || m.Actual == nil || m.Actual.String() != "2:0" {
		t.Fatal("settlement missing")
	}
	f.run("DELETE FROM score_award WHERE poll_id=$1", f.poll.Value)
	f.run("UPDATE match_settlement SET revision=revision+1 WHERE poll_id=$1", f.poll.Value)
	if m = final(scope); !m.Corrected || m.Points == nil || *m.Points != 0 {
		t.Fatal("correction missing")
	}
	f.run("UPDATE match_poll SET status='CANCELLED' WHERE id=$1", f.poll.Value)
	if m = final(scope); m.Predicted != nil || m.Points != nil {
		t.Fatal("cancelled pick included")
	}
	f.run("UPDATE esport_match SET status='CANCELLED' WHERE id=(SELECT match_id FROM match_poll WHERE id=$1)", f.poll.Value)
	if len(read(scope).Events) > 0 {
		t.Fatal("cancelled match counted towards rounds")
	}
}
