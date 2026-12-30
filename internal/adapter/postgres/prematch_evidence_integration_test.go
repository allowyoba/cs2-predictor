//go:build integration

package postgres_test

import (
	"encoding/json"
	"testing"
	"time"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/aipredictor"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/platform/common"
)

func TestPrematchObservationArchiveIsDatedAndScoped(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	ratings := pg.NewEnrichmentRepository(pool)
	odds := pg.NewOddsRepository(pool)
	ai := pg.NewAIPredictionRepository(pool)
	now := time.Now().UTC().Truncate(time.Second)
	start := now.Add(4 * time.Hour)
	stage := "Playoffs"
	m.Stage = &stage
	m.ScheduledAt = &start
	for _, venue := range []string{"online", "online", "offline", "not a venue"} {
		m.TournamentVenue = venue
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	prior := now.Add(-time.Hour)
	rank := 2
	v := enrichment.TeamRanking{TeamID: m.FirstTeam.ID, GlobalRank: &rank, PublishedAt: prior, Source: enrichment.SourceValveVRS}
	for _, r := range []int{2, 2, 6} {
		rank = r
		if err := ratings.SaveRanking(ctx, v); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `DELETE FROM team_ranking WHERE team_id=$1`, m.FirstTeam.ID.Value); err != nil {
		t.Fatal(err)
	}
	v.TeamID = m.SecondTeam.ID
	v.Source = enrichment.SourceHLTV
	unrelated := v
	unrelated.TeamID = common.NewTeamID()
	undated := v
	undated.PublishedAt = time.Time{}
	facts, err := json.Marshal(map[string]any{"rankings": []enrichment.TeamRanking{v, undated, unrelated}})
	if err != nil {
		t.Fatal(err)
	}
	input := aipredictor.Input{Profile: aipredictor.Profile, ObservedAt: prior, Match: m, Allowed: m.Format.PossibleScores(), Context: facts}
	if err := ai.Save(ctx, input, aipredictor.Answer{First: 2, Reason: "fixture", Facts: []string{}, Missing: []string{}}, now); err != nil {
		t.Fatal(err)
	}
	ev, err := odds.PrematchEvidence(ctx, competition.GameCS2, prior, start)
	if err != nil {
		t.Fatal(err)
	}
	if len(ev.Venues[m.ID]) != 2 || len(ev.Ranks) != 2 || len(ev.Ranks[m.FirstTeam.ID]) != 3 || len(ev.Ranks[m.SecondTeam.ID]) != 1 {
		t.Fatal("missing or duplicate evidence")
	}
	observed := map[int]bool{}
	for _, o := range ev.Ranks[m.FirstTeam.ID] {
		if o.Observed.Before(now) {
			t.Fatal("backdated board")
		}
		observed[o.Rank] = true
	}
	if !observed[2] || !observed[6] || !observed[0] {
		t.Fatal("ranking revision or withdrawal lost")
	}
	a := ev.Ranks[m.SecondTeam.ID][0]
	if !a.Observed.Equal(now) || !a.Published.Equal(prior) || a.Rank != 6 || a.Source != enrichment.SourceHLTV {
		t.Fatal("archived rank attached to the wrong time or source")
	}
	for _, g := range []competition.GameCode{competition.GameCS2, competition.GameDota2} {
		until := start
		if g == competition.GameCS2 {
			until = now
		}
		other, err := odds.PrematchEvidence(ctx, g, prior, until)
		if err != nil || len(other.Ranks)+len(other.Venues) > 0 {
			t.Fatal("observation crossed game or date")
		}
	}
	// A different stage must not inherit the earlier stage's venue.
	later := "Grand Final"
	m.Stage = &later
	m.Status = competition.MatchRunning
	m.ActualStartedAt = &now
	m.TournamentVenue = "offline"
	if _, err := catalog.SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	ev, err = odds.PrematchEvidence(ctx, competition.GameCS2, prior, start)
	if err != nil || len(ev.Venues) != 0 || len(ev.Ranks[m.SecondTeam.ID]) != 0 {
		t.Fatal("late forecast or stale stage")
	}
}

func TestFeaturePollTimesUseFirstPublishedMatchBeforeTheDeadline(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewOddsRepository(pool)
	start := time.Now().UTC().Truncate(time.Second).Add(-4 * time.Hour)
	actual := start.Add(-time.Hour)
	finish := start.Add(2 * time.Hour)
	m.ScheduledAt, m.ActualStartedAt, m.FinishedAt = &start, &actual, &finish
	m.Status = competition.MatchFinished
	m.Score = &competition.MatchScore{First: 2, Second: 1}
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, m); err != nil {
		t.Fatal(err)
	}
	if _, err := pg.NewChatRepository(pool).Save(ctx, chat.Settings{ChatID: common.ChatID{Value: -884}, Title: "Later",
		Locale: common.LocaleRU, Timezone: "UTC", Active: true}); err != nil {
		t.Fatal(err)
	}
	first := actual.Add(-24 * time.Hour)
	later := first.Add(time.Hour)
	_, err := pool.Exec(ctx, `
      INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,telegram_message_id,status,closes_at,created_at,published_at,first_team_id,second_team_id)
      VALUES (gen_random_uuid(),-883,$1,'prior',1,'CLOSED',$2,$3,NULL,$5,$6),
             (gen_random_uuid(),-884,$1,'later',2,'CLOSED',$2,$4,$4,$6,$5)`, m.ID.Value, start, first, later, m.SecondTeam.ID.Value, m.FirstTeam.ID.Value)
	if err != nil {
		t.Fatal(err)
	}
	check := func(want time.Time, known bool) {
		t.Helper()
		rows, err := repo.PollTimes(ctx, competition.GameCS2, actual, finish)
		if err != nil {
			t.Fatal(err)
		}
		if want.IsZero() {
			if len(rows) != 0 {
				t.Fatal("unexpected poll time")
			}
			return
		}
		got, ok := rows[m.ID]
		if !ok || len(rows) != 1 || !got.CreatedAt.Equal(want) || got.EventID != m.EventID || got.PublicationTimeKnown != known {
			t.Fatal("wrong poll evidence")
		}
	}
	change := func(q string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	check(first, false)
	for _, tc := range []struct {
		game        competition.GameCode
		from, until time.Time
	}{
		{competition.GameDota2, actual, finish},
		{competition.GameCS2, first, actual},
		{competition.GameCS2, start, finish},
	} {
		rows, err := repo.PollTimes(ctx, tc.game, tc.from, tc.until)
		if err != nil || len(rows) != 0 {
			t.Fatal("evidence crossed game or date")
		}
	}
	change("UPDATE match_poll SET first_team_id=NULL WHERE chat_id=-883")
	check(later, true)
	change("UPDATE match_poll SET first_team_id=second_team_id WHERE chat_id=-883")
	check(later, true)
	change("UPDATE match_poll SET first_team_id=$1,status='CANCELLED' WHERE chat_id=-883", m.SecondTeam.ID.Value)
	check(later, true)
	change("UPDATE match_poll SET published_at=$1 WHERE chat_id=-884", actual)
	check(time.Time{}, false)
	change("UPDATE match_poll SET published_at=created_at-interval '1 second' WHERE chat_id=-884")
	check(time.Time{}, false)
	change("UPDATE match_poll SET published_at=created_at,closes_at=created_at WHERE chat_id=-884")
	check(time.Time{}, false)
	change("UPDATE match_poll SET closes_at=$1,telegram_message_id=NULL WHERE chat_id=-884", start)
	check(time.Time{}, false)
	change("UPDATE match_poll SET telegram_message_id=2,telegram_poll_id='' WHERE chat_id=-884")
	check(time.Time{}, false)
}
