//go:build integration

package postgres_test

import (
	"encoding/json"
	"testing"
	"time"

	pg "cs2predictor/internal/adapter/postgres"
	"cs2predictor/internal/domain/aipredictor"
	"cs2predictor/internal/domain/chat"
	"cs2predictor/internal/domain/competition"
	"cs2predictor/internal/domain/prediction"
	"cs2predictor/internal/domain/scoring"
	"cs2predictor/internal/platform/common"
)

func TestVirtualParticipantCumulativeCommonMatches(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	ai := pg.NewAIPredictionRepository(pool)
	stats := pg.NewScoringRepository(pool)
	now := time.Now().UTC()
	start := now.Add(10 * time.Minute)
	chatID := common.ChatID{Value: -901}
	user := common.UserID{Value: 901}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "AI test", Locale: common.LocaleRU, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "AI event", ExternalID: "ai-event", Provider: "PANDASCORE", Status: competition.EventRunning}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	first := &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: "ai-a"}
	second := &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: "ai-b"}
	var matches []competition.Match
	var savedPolls []prediction.Poll
	for i := range 4 {
		m := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: common.NewMatchID().Value.String(), Format: format, Status: competition.MatchNotStarted, ScheduledAt: &start, FirstTeam: first, SecondTeam: second}
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
		message := int64(i + 1)
		p := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: m.ID, FirstTeamID: first.ID, SecondTeamID: second.ID, Status: prediction.PollOpen, ClosesAt: start, TelegramMessageID: &message}
		for j, score := range format.PossibleScores() {
			p.Options = append(p.Options, prediction.Option{Index: j, Score: score})
		}
		if _, err := polls.SavePoll(ctx, p); err != nil {
			t.Fatal(err)
		}
		matches = append(matches, m)
		savedPolls = append(savedPolls, p)
	}
	candidates, err := ai.Candidates(ctx, now)
	if err != nil || len(candidates) != 0 {
		t.Fatalf("default must be off: %v %v", candidates, err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatAIParticipant), true); err != nil {
		t.Fatal(err)
	}
	candidates, err = ai.Candidates(ctx, now)
	if err != nil || len(candidates) != 4 {
		t.Fatalf("candidates: %v %v", candidates, err)
	}
	for attempt := range 4 {
		ok, err := ai.BeginAttempt(ctx, matches[3].ID, now.Add(time.Duration(attempt)*3*time.Minute))
		if err != nil || ok != (attempt < 3) {
			t.Fatalf("bounded retry %d: %v %v", attempt, ok, err)
		}
	}
	late := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: now, Match: matches[2], Event: event, Allowed: format.PossibleScores(), Context: []byte(`{}`)}
	if err := ai.Save(ctx, late, aipredictor.Answer{First: 2, Reason: "late", Facts: []string{}, Missing: []string{}}, start.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	for i, m := range matches {
		if i == 2 {
			continue
		} // Human-only match must not contribute to ±AI.
		in := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: now, Match: m, Event: event, Allowed: format.PossibleScores(), Context: []byte(`{}`)}
		answer := aipredictor.Answer{First: 2, Second: 1, Reason: "ranking and form", Facts: []string{}, Missing: []string{}}
		if err := ai.Save(ctx, in, answer, now.Add(time.Second)); err != nil {
			t.Fatal(err)
		}
		answer.First = 0
		answer.Second = 2
		if err := ai.Save(ctx, in, answer, now.Add(2*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := ai.Context(ctx, matches[0], now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := ai.Enroll(ctx, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if f, err := stats.AIForecast(ctx, savedPolls[0].ID); err != nil || f != nil {
		t.Fatalf("open forecast leaked: %+v %v", f, err)
	}
	service := scoring.NewService(polls, stats, common.FixedClock(start.Add(time.Hour)))
	for i := range matches {
		p := savedPolls[i]
		if i < 3 {
			choice := 0
			if i == 1 {
				choice = 3
			} // Original team B wins 0:2.
			if err := polls.SaveVote(ctx, prediction.Vote{PollID: p.ID, UserID: user, DisplayName: "Human", OptionIndex: choice, VotedAt: now}); err != nil {
				t.Fatal(err)
			}
		}
		p.Status = prediction.PollClosed
		if _, err := polls.SavePoll(ctx, p); err != nil {
			t.Fatal(err)
		}
		m := matches[i]
		m.Status = competition.MatchFinished
		m.Score = &competition.MatchScore{First: 2, Second: 0}
		if i == 1 {
			m.FirstTeam, m.SecondTeam = m.SecondTeam, m.FirstTeam
		}
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
		if _, err := service.Settle(ctx, event, m, p); err != nil {
			t.Fatal(err)
		}
		matches[i] = m
	}
	if _, err := pool.Exec(ctx, `UPDATE esport_match SET finished_at=$1 WHERE event_id=$2`, start.Add(time.Hour), event.ID.Value); err != nil {
		t.Fatal(err)
	}
	contextJSON, err := ai.Context(ctx, matches[0], start.Add(2*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var contextData struct {
		History []json.RawMessage `json:"recent_matches"`
	}
	if err := json.Unmarshal(contextJSON, &contextData); err != nil || len(contextData.History) != 4 {
		t.Fatalf("historical context: %s %v", contextJSON, err)
	}
	c, err := stats.AIComparisons(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatal(err)
	}
	if c.Users[user] == nil || c.Users[user].Delta != 3 || c.Users[user].Common != 2 || c.Users[user].Predictions != 3 || c.Users[user].Points != 2 {
		t.Fatalf("cumulative common matches: %+v", c.Users[user])
	}
	f, err := stats.AIForecast(ctx, savedPolls[0].ID)
	if err != nil || f == nil || f.Score != "2:1" {
		t.Fatalf("immutable forecast: %+v %v", f, err)
	}
	swapped, err := stats.AIForecast(ctx, savedPolls[1].ID)
	if err != nil || swapped == nil || swapped.Score != "1:2" {
		t.Fatalf("swapped display: %+v %v", swapped, err)
	}
	standing, err := stats.UserStats(ctx, user, scoring.AllTime())
	if err != nil || standing.AI == nil || standing.AI.Delta != 3 {
		t.Fatalf("personal comparison %+v %v", standing, err)
	}
	if rows, err := stats.Leaderboard(ctx, chatID, scoring.AllTime()); err != nil || len(rows) != 1 || rows[0].AI == nil {
		t.Fatalf("human leaderboard: %+v %v", rows, err)
	}
	// Corrections reuse Calculate immediately for both participants.
	matches[0].Score = &competition.MatchScore{First: 2, Second: 1}
	if _, err := catalog.SaveMatch(ctx, matches[0]); err != nil {
		t.Fatal(err)
	}
	if _, err := service.Settle(ctx, event, matches[0], savedPolls[0]); err != nil {
		t.Fatal(err)
	}
	c, err = stats.AIComparisons(ctx, chatID, scoring.ForEvent(event.ID))
	if err != nil || c.Users[user].Delta != 1 {
		t.Fatalf("correction %+v %v", c.Users[user], err)
	}
	matches[1].Status = competition.MatchCancelled
	if _, err := catalog.SaveMatch(ctx, matches[1]); err != nil {
		t.Fatal(err)
	}
	c, err = stats.AIComparisons(ctx, chatID, scoring.AllTime())
	if err != nil || c.Users[user].Common != 1 || c.Users[user].Delta != -1 {
		t.Fatalf("cancelled match %+v %v", c.Users[user], err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatAIParticipant), false); err != nil {
		t.Fatal(err)
	}
	c, err = stats.AIComparisons(ctx, chatID, scoring.AllTime())
	if err != nil || c.Users[user] != nil {
		t.Fatalf("disabled comparison %+v %v", c, err)
	}
}
