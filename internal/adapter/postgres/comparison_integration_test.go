//go:build integration

package postgres_test

import (
	"math"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
)

func TestCompareForecastsFrozenSourcesAndCutoffs(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	polls := pg.NewPredictionRepository(pool)
	chats := pg.NewChatRepository(pool)
	ai := pg.NewAIPredictionRepository(pool)
	stats := pg.NewScoringRepository(pool)
	chatID := common.ChatID{Value: -883}
	viewer := common.UserID{Value: 70}
	start := m.ScheduledAt.Truncate(time.Second).Add(-time.Hour)
	trained := start.Add(-time.Hour)
	observed := start.Add(-10 * time.Minute)
	msg, tg := int64(10), "fixture"
	// The poll is in reverse team order. The provider reports a 2:1 home win.
	p := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: m.ID,
		FirstTeamID: m.SecondTeam.ID, SecondTeamID: m.FirstTeam.ID,
		ClosesAt: start.Add(15 * time.Minute), Status: prediction.PollOpen, TelegramMessageID: &msg, TelegramPollID: &tg,
		Odds: &prediction.OddsSnapshot{Bookmaker: "internal:test", FixtureID: m.ID.Value.String(), FormatKind: m.Format.Kind, FormatSize: m.Format.Size,
			TrainedBefore: &trained, ObservedAt: observed,
			Prices:        map[string]int{"2:0": 600, "2:1": 500, "0:2": 350, "1:2": 200},
			Probabilities: map[string]float64{"2:0": 0.1, "2:1": 0.15, "0:2": 0.25, "1:2": 0.5}}}
	choices := map[string]int{}
	for i, s := range m.Format.PossibleScores() {
		choices[s.String()] = i
		p.Options = append(p.Options, prediction.Option{Index: i, Score: s})
	}
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatAIParticipant), true); err != nil {
		t.Fatal(err)
	}
	in := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: trained, Match: m, Allowed: m.Format.PossibleScores(), Context: []byte(`{}`)}
	answer := aipredictor.Answer{First: 2, Second: 1, Reason: "fixture", Facts: []string{}, Missing: []string{}}
	if err := ai.Save(ctx, in, answer, observed); err != nil {
		t.Fatal(err)
	}
	if err := ai.Enroll(ctx, observed); err != nil {
		t.Fatal(err)
	}
	for i, score := range []string{"0:2", "1:2", "2:1", "2:0"} {
		at := observed
		if i == 3 {
			at = start
		}
		if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: common.UserID{Value: viewer.Value + int64(i)}, DisplayName: "player", OptionIndex: choices[score], VotedAt: at}); err != nil {
			t.Fatal(err)
		}
	}
	p.Status = prediction.PollClosed
	p.Odds.Probabilities["1:2"] = 0.01
	if _, err := polls.SavePoll(ctx, p); err != nil {
		t.Fatal(err)
	}
	exec(`UPDATE esport_match SET status='FINISHED',first_score=2,second_score=1,actual_started_at=$1 WHERE id=$2`, start, m.ID.Value)
	exec(`INSERT INTO match_settlement(poll_id,result_hash,settled_at) VALUES($1,'test',now())`, p.ID.Value)
	scope := scoring.StatsPeriod{ChatID: &chatID, Game: competition.GameCS2, Kind: scoring.PeriodMonth, Month: start.Month(), Year: start.Year()}
	read := func(period scoring.StatsPeriod) scoring.ComparisonReport {
		t.Helper()
		r, err := stats.CompareForecasts(ctx, viewer, period)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	// No probability metrics from a distribution written after kickoff.
	r := read(scope)
	if r.Total.Quality != nil || r.Total.Model.Other.Exact != 1 || r.Total.Shared.Count != 1 {
		t.Fatal("late distribution or missing historical favourite")
	}
	exec(`UPDATE poll_internal_odds_snapshot SET recorded_at=$1 WHERE poll_id=$2`, observed, p.ID.Value)
	r = read(scope)
	if len(r.Groups) != 1 || r.Groups[0].Game != "CS2" || r.Groups[0].Format != "BO3" || r.Total.Eligible != 1 || len(r.Total.Peers) != 2 || len(r.Groups[0].Peers) != 2 || r.Groups[0].FormatKind != competition.BestOf ||
		r.Total.Peers[0].Other.Exact != 1 || r.Total.Peers[1].Other.Correct != 0 || r.Total.Peers[0].Mine.Exact != 0 || r.Total.Peers[0].Mine.Correct != 1 {
		t.Fatal("scope, outcome or ordering")
	}
	s := r.Total.Shared
	if s.Count != 1 || s.AI.Exact != 1 || s.Model.Exact != 1 || s.Mine.Correct != 1 || s.Mine.Exact != 0 || s.MajorityCorrect != 1 {
		t.Fatal("wrong common match")
	}
	// A corrected schedule is the AI cutoff until actual kickoff is known.
	exec(`UPDATE prediction_vote SET voted_at=$1 WHERE poll_id=$2 AND user_id=$3`, p.ClosesAt, p.ID.Value, viewer.Value+3)
	checkAI := func(want int) {
		t.Helper()
		total := read(scoring.StatsPeriod{ChatID: &chatID, Game: competition.GameCS2}).Total
		states, err := stats.AIStates(ctx, viewer, []common.PollID{p.ID})
		status := "STALE"
		if want == 1 {
			status = "SAVED"
		}
		if err != nil || states[p.ID].Status != status {
			t.Fatalf("state=%s want=%s err=%v", states[p.ID].Status, status, err)
		}
		forecast, err := stats.AIForecast(ctx, p.ID)
		if err != nil || (forecast != nil) != (want == 1) || total.AI.Count != want || total.Shared.Count != want || total.Model.Count != 1 || total.Eligible != 1 {
			t.Fatalf("forecast=%t AI=%d shared=%d eligible=%d want AI=%d err=%v", forecast != nil, total.AI.Count, total.Shared.Count, total.Eligible, want, err)
		}
	}
	exec(`UPDATE esport_match SET scheduled_at=$1,actual_started_at=NULL WHERE id=$2`, start, m.ID.Value)
	checkAI(1)
	exec(`UPDATE esport_match SET scheduled_at=NULL WHERE id=$1`, m.ID.Value)
	checkAI(0)
	exec(`UPDATE esport_match SET scheduled_at=$1 WHERE id=$2`, start, m.ID.Value)
	exec(`UPDATE ai_poll_entry SET enrolled_at=$1 WHERE poll_id=$2`, start, p.ID.Value)
	checkAI(0)
	exec(`UPDATE ai_poll_entry SET enrolled_at=$1 WHERE poll_id=$2`, observed, p.ID.Value)
	exec(`UPDATE ai_prediction SET predicted_at=$1 WHERE match_id=$2`, start, m.ID.Value)
	checkAI(0)
	exec(`UPDATE esport_match SET actual_started_at=$1 WHERE id=$2`, start.Add(time.Minute), m.ID.Value)
	checkAI(1)
	exec(`UPDATE ai_prediction SET predicted_at=$1 WHERE match_id=$2`, observed, m.ID.Value)
	exec(`UPDATE esport_match SET scheduled_at=$1,actual_started_at=$2 WHERE id=$3`, m.ScheduledAt, start, m.ID.Value)
	exec(`UPDATE prediction_vote SET voted_at=$1 WHERE poll_id=$2 AND user_id=$3`, start, p.ID.Value, viewer.Value+3)
	exec(`INSERT INTO team(id,game_id,provider_id,external_id,name)
		SELECT gen_random_uuid(),game_id,provider_id,'comparison-alias','Alias' FROM team WHERE id=$1`, m.SecondTeam.ID.Value)
	exec(`UPDATE match_poll SET first_team_id=(SELECT id FROM team WHERE external_id='comparison-alias') WHERE id=$1`, p.ID.Value)
	if read(scope).Total.Eligible != 0 {
		t.Fatal("unverified replacement included")
	}
	exec(`INSERT INTO verified_provider_team_alias(provider_id,game_id,external_id,canonical_external_id)
		SELECT provider_id,game_id,'comparison-alias',external_id FROM team WHERE id=$1`, m.SecondTeam.ID.Value)
	if got := read(scope).Total.Shared; got.Count != 1 || got.AI.Exact != 1 || got.Model.Exact != 1 {
		t.Fatal("verified alias lost poll order")
	}
	exec(`UPDATE match_poll SET first_team_id=$1 WHERE id=$2`, m.SecondTeam.ID.Value, p.ID.Value)
	q := r.Total.Quality
	if q == nil || q.Count != 1 || math.Abs(q.LogLoss-math.Log(2)) > 1e-8 || math.Abs(q.Brier-0.125) > 1e-8 || len(q.Bins) != 1 || q.Bins[0].Hits != 1 {
		t.Fatal("snapshot changed, or invalid quality")
	}
	for _, other := range []scoring.StatsPeriod{{}, {ChatID: &common.ChatID{Value: -884}}, {ChatID: &chatID, Game: competition.GameDota2}, {ChatID: &chatID, Kind: scoring.PeriodYear, Year: start.Year() - 1}} {
		if rr := read(other); rr.Total.Eligible != 0 || len(rr.Groups)+len(rr.Total.Peers) > 0 {
			t.Fatal("crossed scope")
		}
	}
	exec(`UPDATE poll_internal_odds_snapshot SET recorded_at=NULL`)
	exec(`UPDATE poll_option_odds SET price_cents=200 WHERE option_index=$1`, choices["0:2"])
	if g := read(scope).Total; g.Model.Count != 0 || g.Quality != nil || g.Shared.Count != 0 || g.AI.Count != 1 {
		t.Fatal("tied prices supplied a prediction")
	}
	exec(`UPDATE poll_option_odds SET price_cents=350 WHERE option_index=$1`, choices["0:2"])
	exec(`UPDATE poll_odds_snapshot SET bookmaker='external'`)
	exec(`UPDATE ai_poll_entry SET enrolled_at=$1`, start)
	if g := read(scope).Total; g.Model.Count+g.AI.Count != 0 || g.Majority.Count != 1 {
		t.Fatal("market or late enrolment counted")
	}
	exec(`UPDATE ai_poll_entry SET enrolled_at=$1`, observed)
	exec(`UPDATE ai_prediction SET predicted_at=$1`, start)
	if read(scope).Total.AI.Count != 0 {
		t.Fatal("late AI counted")
	}
	exec(`UPDATE esport_match SET first_score=1,second_score=2`)
	if g := read(scope).Total; g.Majority.MajorityCorrect != 0 || g.Majority.MineCorrect != 0 || g.Eligible != 1 {
		t.Fatal("stale result")
	}
	exec(`UPDATE match_settlement SET needs_vote_recount=true`)
	if read(scope).Total.Eligible != 0 {
		t.Fatal("recount pending")
	}
	exec(`UPDATE match_settlement SET needs_vote_recount=false`)
	exec(`UPDATE match_poll SET status='CANCELLED'`)
	if read(scope).Total.Eligible != 0 {
		t.Fatal("cancelled poll")
	}
}
