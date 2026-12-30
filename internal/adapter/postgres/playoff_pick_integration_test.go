//go:build integration

package postgres_test

import (
	"errors"
	"testing"
	"time"

	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestPlayoffPickRechecksEachWriteAndGradesTheActualFinal(t *testing.T) {
	f, event := playoffFixture(t)
	f.run("UPDATE esport_match SET scheduled_at=$1 WHERE playoff_round='semifinal'", f.deadline.Add(-time.Minute))
	scope := scoring.PlayoffScope{User: f.guest, Chat: &f.chat, Event: event, Now: f.now}
	read := func(s scoring.PlayoffScope) *scoring.FinalPrediction {
		t.Helper()
		board, err := f.repo.PlayoffBoard(f.ctx, s)
		if err != nil || board.Final == nil {
			t.Fatalf("missing final: %v", err)
		}
		return board.Final
	}
	reject := func(s scoring.PlayoffScope, c scoring.PlayoffChoice) {
		t.Helper()
		if err := f.repo.SavePlayoffPick(f.ctx, s, c); !errors.Is(err, scoring.ErrPlayoffChanged) {
			t.Fatalf("expected rejection: %v", err)
		}
	}
	form := read(scope)
	if len(form.Candidates) != 2 || form.Closed || form.Key == "" || form.Saved != nil {
		t.Fatal("missing initial candidates")
	}
	a, b := form.Candidates[0].ID, form.Candidates[1].ID
	pick := scoring.PlayoffChoice{Winner: a, Other: b, Key: form.Key}
	reject(scope, scoring.PlayoffChoice{Winner: a, Other: a, Key: form.Key})
	reject(scope, scoring.PlayoffChoice{Winner: a, Other: common.NewTeamID(), Key: form.Key})
	invalid := scope
	invalid.Event = common.NewEventID()
	reject(invalid, pick)
	invalid = scope
	invalid.Now = form.Deadline
	reject(invalid, pick)
	f.run("UPDATE event_subscription SET active=false WHERE chat_id=$1", f.chat.Value)
	reject(scope, pick)
	f.run("UPDATE event_subscription SET active=true WHERE chat_id=$1", f.chat.Value)
	f.run("UPDATE esport_match SET scheduled_at=$1 WHERE playoff_round='semifinal'", f.deadline.Add(-time.Minute*2))
	reject(scope, pick)
	form = read(scope)
	pick.Key = form.Key
	if err := f.repo.SavePlayoffPick(f.ctx, scope, pick); err != nil {
		t.Fatal(err)
	}
	reject(scope, pick)
	other := scope
	other.User = f.host
	if read(other).Saved != nil {
		t.Fatal("leaked another participant's pick")
	}
	aggregate := scope
	aggregate.Chat = nil
	second := read(aggregate)
	if second.Saved == nil || second.Saved.Revision != 1 || second.Saved.Winner.ID != a || second.Saved.Other.ID != b || second.Key == pick.Key {
		t.Fatal("did not preserve private prediction")
	}
	next := scoring.PlayoffChoice{Winner: b, Other: a, Key: second.Key}
	done := make(chan error, 2)
	for range 2 {
		go func() { done <- f.repo.SavePlayoffPick(f.ctx, aggregate, next) }()
	}
	firstErr, secondErr := <-done, <-done
	if firstErr == nil {
		firstErr, secondErr = secondErr, firstErr
	}
	if secondErr != nil || !errors.Is(firstErr, scoring.ErrPlayoffChanged) {
		t.Fatalf("concurrent update failed: %v %v", firstErr, secondErr)
	}
	updated := read(scope)
	if updated.Saved.Revision != 2 || updated.Saved.Winner.ID != b {
		t.Fatal("edit not visible")
	}
	pick.Key = updated.Key
	f.run("UPDATE esport_match SET scheduled_at=$1", f.deadline.Add(time.Hour))
	if !read(scope).Deadline.Equal(second.Deadline) {
		t.Fatal("later schedule extended a saved pick")
	}
	f.run("UPDATE esport_match SET status='RUNNING' WHERE playoff_round='semifinal'")
	reject(scope, pick)
	f.run("UPDATE esport_match SET status='FINISHED',first_score=0,second_score=2,finished_at=$1 WHERE playoff_round='grand_final'", f.deadline.Add(time.Hour))
	f.run("UPDATE tournament_event SET status='FINISHED'")
	if grade := read(scope).Result(); grade == nil || !grade.Champion || grade.Finalists != 2 {
		t.Fatal("wrong final grade")
	}
	f.run("UPDATE esport_match SET first_score=2,second_score=0 WHERE playoff_round='grand_final'")
	if grade := read(scope).Result(); grade == nil || grade.Champion || grade.Finalists != 2 {
		t.Fatal("ignored final correction")
	}
	f.run("UPDATE esport_match SET actual_started_at=$1 WHERE playoff_round='semifinal'", f.now.Add(-time.Hour))
	if result := read(scope); !result.Late || result.Result() != nil {
		t.Fatal("counted a pick after actual start")
	}
	f.run("DELETE FROM prediction_vote WHERE user_id=$1", scope.User.Value)
	if read(aggregate).Saved == nil {
		t.Fatal("personal archive was lost after event ended")
	}
}

func TestPlayoffPickCannotCrossRealDeadline(t *testing.T) {
	f, event := playoffFixture(t)
	f.run("UPDATE esport_match SET scheduled_at=clock_timestamp()-interval '1 minute'")
	scope := scoring.PlayoffScope{User: f.guest, Chat: &f.chat, Event: event, Now: f.now.Add(-time.Hour)}
	b, err := f.repo.PlayoffBoard(f.ctx, scope)
	if err != nil || b.Final == nil || len(b.Final.Candidates) != 2 {
		t.Fatalf("fixture: %v", err)
	}
	pick := scoring.PlayoffChoice{Winner: b.Final.Candidates[0].ID, Other: b.Final.Candidates[1].ID, Key: b.Final.Key}
	if err = f.repo.SavePlayoffPick(f.ctx, scope, pick); !errors.Is(err, scoring.ErrPlayoffChanged) {
		t.Fatalf("stale request reached database after deadline: %v", err)
	}
}
