//go:build integration

package postgres_test

import (
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/platform/common"
	"testing"
)

func TestGroupConsensusOnlyAfterClosureAndInDisplayOrder(t *testing.T) {
	pool, ctx, poll := pendingPollFixture(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	var m common.MatchID
	var event common.EventID
	if err := pool.QueryRow(ctx, `SELECT p.match_id,m.event_id FROM match_poll p JOIN esport_match m ON m.id=p.match_id WHERE p.id=$1`, poll.Value).Scan(&m.Value, &event.Value); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE match_poll SET first_team_id=(SELECT team_id FROM match_team WHERE match_id=$2 AND position=2),
 second_team_id=(SELECT team_id FROM match_team WHERE match_id=$2 AND position=1) WHERE id=$1`, poll.Value, m.Value)
	exec("INSERT INTO poll_option(poll_id,option_index,first_score,second_score) VALUES($1,1,1,1),($1,2,0,2)", poll.Value)
	exec("INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at)VALUES($1,101,1,now()),($1,103,0,now())", poll.Value)
	repo := pg.NewScoringRepository(pool)
	id := common.ChatID{Value: -883}
	read := func(user int64, chat common.ChatID) (competition.Outcome, int, bool) {
		t.Helper()
		result, err := repo.ClosedConsensus(ctx, common.UserID{Value: user}, chat, []common.MatchID{m})
		if err != nil {
			t.Fatal(err)
		}
		if result[m] == nil {
			return "", 0, false
		}
		c := result[m]
		return c.Majority, c.SameScore, c.Agreed
	}
	if _, n, _ := read(101, id); n != 0 {
		t.Fatal("open poll exposed")
	}
	exec("UPDATE match_poll SET status='CLOSED' WHERE id=$1", poll.Value)
	if side, n, agree := read(101, id); side != competition.OutcomeSecond || n != 1 || agree {
		t.Fatal("wrong majority after swap")
	}
	if _, n, _ := read(105, id); n != 0 {
		t.Fatal("nonparticipant")
	}
	if _, n, _ := read(101, common.ChatID{Value: -990}); n != 0 {
		t.Fatal("wrong group")
	}
	exec("UPDATE prediction_vote SET option_index=1 WHERE poll_id=$1 AND user_id=103", poll.Value)
	if side, n, agree := read(101, id); side != competition.OutcomeDraw || n != 2 || !agree {
		t.Fatal("draw treated as second team")
	}
	exec("UPDATE esport_match SET status='FINISHED',series_kind='FIXED_MAPS',series_size=2,first_score=0,second_score=2 WHERE id=$1", m.Value)
	exec("INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES($1,102,2,'EXACT_SCORE',now())", poll.Value)
	specials, err := repo.EventSpecials(ctx, id, event)
	if err != nil {
		t.Fatal(err)
	}
	for _, u := range specials.Users {
		if u.UserID.Value == 102 && u.ContrarianWins == 1 {
			return
		}
	}
	t.Fatal("upset against a draw majority was missed")
}
