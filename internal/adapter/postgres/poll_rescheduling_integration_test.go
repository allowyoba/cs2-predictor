//go:build integration

package postgres_test

import (
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5/pgxpool"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/platform/common"
)

func TestPandaScoreBudgetIsSharedAndRolling(t *testing.T) {
	pool, ctx := newTestPool(t)
	first := pg.NewPandaScoreBudget(pool)
	second := pg.NewPandaScoreBudget(pool)
	const token = "shared-token-hash"
	_, err := pool.Exec(ctx, `INSERT INTO pandascore_request
		SELECT $1, clock_timestamp(), false FROM generate_series(1,799)
		UNION ALL SELECT $1, clock_timestamp(), true FROM generate_series(1,99)
		UNION ALL SELECT $1, clock_timestamp()-interval '61 minutes', false`, token)
	if err != nil {
		t.Fatal(err)
	}
	var regular, deadline atomic.Int32
	var workers sync.WaitGroup
	for i := range 12 {
		workers.Go(func() {
			budget := first
			if i%4 >= 2 {
				budget = second
			}
			isDeadline := i%2 == 0
			ok, err := budget.Reserve(ctx, token, isDeadline)
			if err != nil {
				t.Error(err)
			}
			if !ok {
				return
			}
			if isDeadline {
				deadline.Add(1)
			} else {
				regular.Add(1)
			}
		})
	}
	workers.Wait()
	if regular.Load() != 1 || deadline.Load() != 1 {
		t.Fatalf("accepted regular=%d deadline=%d", regular.Load(), deadline.Load())
	}
	if err := first.Cooldown(ctx, "another-token", time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	ok, err := second.Reserve(ctx, "another-token", true)
	if err != nil || ok {
		t.Fatalf("ignored cooldown from another replica: %v %v", ok, err)
	}
	var standard, urgent int
	err = pool.QueryRow(ctx, `SELECT
 COALESCE(sum(attempts) FILTER(WHERE provider='PANDASCORE_REGULAR'),0),
 COALESCE(sum(attempts) FILTER(WHERE provider='PANDASCORE_DEADLINE'),0)
 FROM provider_request_budget`).Scan(&standard, &urgent)
	if err != nil || standard != 1 || urgent != 1 {
		t.Fatalf("daily counts include rejected or expired requests: regular=%d deadline=%d err=%v", standard, urgent, err)
	}
}

func TestPandaScoreReservationUsesUTCDay(t *testing.T) {
	pool, ctx := newTestPool(t)
	// At least one of these sessions has a different calendar date from UTC.
	for i, zone := range []string{"Pacific/Kiritimati", "Etc/GMT+12"} {
		cfg := pool.Config()
		cfg.ConnConfig.RuntimeParams["timezone"] = zone
		local, err := pgxpool.NewWithConfig(ctx, cfg)
		if err != nil {
			t.Fatal(err)
		}
		ok, err := pg.NewPandaScoreBudget(local).Reserve(ctx, "zone", i == 1)
		local.Close()
		if err != nil || !ok {
			t.Fatalf("reserve in %s: ok=%v err=%v", zone, ok, err)
		}
	}
	var matches int
	err := pool.QueryRow(ctx, `SELECT count(*) FROM pandascore_request r
 JOIN provider_request_budget b ON b.day=(r.requested_at AT TIME ZONE 'UTC')::date
 AND b.provider=CASE WHEN r.deadline_check THEN 'PANDASCORE_DEADLINE' ELSE 'PANDASCORE_REGULAR' END
 WHERE b.attempts=1`).Scan(&matches)
	if err != nil || matches != 2 {
		t.Fatalf("requests matched to UTC days=%d err=%v", matches, err)
	}
}

func TestPandaScoreReservationRollsBackOnAccountingFailure(t *testing.T) {
	pool, ctx := newTestPool(t)
	// Force overflow of the daily counter even if the test crosses midnight.
	if _, err := pool.Exec(ctx, `INSERT INTO provider_request_budget
 SELECT 'PANDASCORE_REGULAR',(now() AT TIME ZONE 'UTC')::date+i,2147483647 FROM generate_series(0,1) i`); err != nil {
		t.Fatal(err)
	}
	if ok, err := pg.NewPandaScoreBudget(pool).Reserve(ctx, "rollback", false); err == nil || ok {
		t.Fatalf("accepted failed accounting: ok=%v err=%v", ok, err)
	}
	var rows int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM pandascore_request").Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("rolling requests after failure=%d err=%v", rows, err)
	}
	if ok, err := pg.NewPandaScoreBudget(pool).Reserve(ctx, "rollback", true); err != nil || !ok {
		t.Fatalf("deadline reservation after rollback: ok=%v err=%v", ok, err)
	}
}

func TestPandaScoreReservationsSurviveWindowExpiry(t *testing.T) {
	pool, ctx := newTestPool(t)
	var workers sync.WaitGroup
	for i := range 24 {
		workers.Go(func() {
			budget := pg.NewPandaScoreBudget(pool)
			ok, err := budget.Reserve(ctx, fmt.Sprintf("quota-%d", i%4), i%3 == 0)
			if err != nil || !ok {
				t.Errorf("reserve: ok=%v err=%v", ok, err)
			}
		})
	}
	workers.Wait()
	if _, err := pool.Exec(ctx, "UPDATE pandascore_request SET requested_at=requested_at-interval '2 hours'"); err != nil {
		t.Fatal(err)
	}
	ok, err := pg.NewPandaScoreBudget(pool).Reserve(ctx, "quota-0", false)
	if err != nil || !ok {
		t.Fatalf("reserve after expiry: ok=%v err=%v", ok, err)
	}
	var regular, deadline, rows int
	err = pool.QueryRow(ctx, `SELECT
 sum(attempts) FILTER(WHERE provider='PANDASCORE_REGULAR'),
 sum(attempts) FILTER(WHERE provider='PANDASCORE_DEADLINE'),
 (SELECT count(*) FROM pandascore_request WHERE token_hash='quota-0')
 FROM provider_request_budget`).Scan(&regular, &deadline, &rows)
	if err != nil || regular != 17 || deadline != 8 || rows != 1 {
		t.Fatalf("rolling and daily counts: regular=%d deadline=%d window=%d err=%v", regular, deadline, rows, err)
	}
}

func TestPollDeadlineClaimsAndVoteRecovery(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	polls := pg.NewPredictionRepository(pool)
	chats := pg.NewChatRepository(pool)
	now := time.Now().UTC().Truncate(time.Microsecond)
	deadline := now.Add(15 * time.Second)
	event, err := catalog.SaveEvent(ctx, competition.Event{
		ID: common.NewEventID(), ExternalID: "deadline-event", Name: "Cup",
		Game: competition.GameCS2, Provider: "PANDASCORE", Status: competition.EventRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	match, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "74815",
		ScheduledAt: &deadline, Status: competition.MatchNotStarted, Format: format,
	})
	if err != nil {
		t.Fatal(err)
	}
	var poll prediction.Poll
	for i := range 2 {
		chatID := common.ChatID{Value: int64(-270 - i)}
		_, err = chats.Save(ctx, chat.Settings{ChatID: chatID, Locale: common.LocaleEN, Timezone: "UTC", Active: true})
		if err != nil {
			t.Fatal(err)
		}
		pollID := fmt.Sprintf("deadline-%d", i)
		messageID := int64(i + 1)
		poll, err = polls.SavePoll(ctx, prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, ClosesAt: deadline, Status: prediction.PollOpen,
			TelegramPollID: &pollID, TelegramMessageID: &messageID, BotManagedDeadline: true,
			Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2}}, {Index: 1, Score: competition.MatchScore{First: 2, Second: 1}}},
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if err := catalog.NotePollScheduleObserved(ctx, match.ID, now.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	observed, err := catalog.FindMatch(ctx, match.ID)
	if err != nil || observed == nil || observed.PollScheduleObservedAt == nil ||
		!observed.PollScheduleObservedAt.Equal(now.Add(-time.Second)) {
		t.Fatalf("schedule observation not loaded: %+v, %v", observed, err)
	}
	pending, err := catalog.PollDeadlineCheckPending(ctx, now, now.Add(20*time.Second))
	if err != nil || pending {
		t.Fatalf("fresh bulk snapshot should defer a point check: %v, %v", pending, err)
	}
	now = now.Add(5 * time.Second)
	checks, err := catalog.ClaimPollDeadlineChecks(ctx, now, now.Add(20*time.Second), 4)
	if err != nil || len(checks) != 1 || checks[0].MatchID != match.ID || !checks[0].Deadline.Equal(deadline) {
		t.Fatalf("deadline checks = %+v, %v", checks, err)
	}
	claim := checks[0]
	if near, err := catalog.PollDeadlineNear(ctx, now, now.Add(20*time.Second)); err != nil || !near {
		t.Fatal("in-flight deadline lost priority")
	}
	if current, err := catalog.PollDeadlineCurrent(ctx, claim, now); err != nil || !current {
		t.Fatal("fresh claim rejected")
	}
	stale := claim
	stale.Version--
	if current, err := catalog.PollDeadlineCurrent(ctx, stale, now); err != nil || current {
		t.Fatal("stale match claim accepted")
	}
	if current, err := catalog.PollDeadlineCurrent(ctx, claim, now.Add(-time.Minute)); err != nil || current {
		t.Fatal("provider result superseded by newer observation accepted")
	}
	checks, err = catalog.ClaimPollDeadlineChecks(ctx, now, now.Add(20*time.Second), 4)
	if err != nil || len(checks) != 0 {
		t.Fatalf("already claimed deadline: %+v, %v", checks, err)
	}

	retryAt := now.Add(5 * time.Second)
	response := competition.DeadlineResponse{Check: claim, ObservedAt: now, Payload: []byte("fixture")}
	if err := catalog.QueueDeadlineResponse(ctx, response); err != nil {
		t.Fatal(err)
	}
	if pending, err := catalog.PollDeadlineCheckPending(ctx, retryAt, deadline); err != nil || pending {
		t.Fatal("queued response triggered external retry", err)
	}
	firstBatch, err := catalog.ClaimDeadlineResponses(ctx, 4)
	if err != nil || len(firstBatch) != 1 || firstBatch[0].Check.Attempt != 1 || !firstBatch[0].ObservedAt.Equal(now) {
		t.Fatal("deadline claim", err)
	}
	restarted := pg.NewCompetitionRepository(pool)
	if got, err := restarted.ClaimDeadlineResponses(ctx, 4); err != nil || len(got) != 0 {
		t.Fatal("duplicated active response", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE deadline_response SET available_at=now()"); err != nil {
		t.Fatal(err)
	}
	if ok, err := catalog.PollDeadlineCurrent(ctx, firstBatch[0].Check, now); err != nil || ok {
		t.Fatal("expired owner accepted before reclaim", err)
	}
	if err := catalog.AckDeadlineResponse(ctx, firstBatch[0].Check); err == nil {
		t.Fatal("expired owner removed queued answer")
	}
	secondBatch, err := restarted.ClaimDeadlineResponses(ctx, 4)
	if err != nil || len(secondBatch) != 1 || secondBatch[0].Check.Attempt != 2 {
		t.Fatal("deadline recovery", err)
	}
	if err := catalog.AckDeadlineResponse(ctx, firstBatch[0].Check); err == nil {
		t.Fatal("previous attempt acknowledged replacement")
	}
	if ok, err := catalog.PollDeadlineCurrent(ctx, firstBatch[0].Check, now); err != nil || ok {
		t.Fatal("expired owner accepted", err)
	}
	if ok, err := restarted.PollDeadlineCurrent(ctx, secondBatch[0].Check, now); err != nil || !ok {
		t.Fatal("lost current owner", err)
	}
	if err := restarted.AckDeadlineResponse(ctx, secondBatch[0].Check); err != nil {
		t.Fatal(err)
	}
	checks, err = catalog.ClaimPollDeadlineChecks(ctx, retryAt, deadline, 4)
	if err != nil || len(checks) != 1 || checks[0].MatchID != match.ID {
		t.Fatalf("unfinished deadline check should get one retry: %+v, %v", checks, err)
	}
	if err := catalog.QueueDeadlineResponse(ctx, response); err != nil {
		t.Fatal(err)
	}
	if got, err := catalog.ClaimDeadlineResponses(ctx, 4); err != nil || len(got) != 0 {
		t.Fatal("late producer republished", err)
	}
	response.Check = checks[0]
	if err := catalog.QueueDeadlineResponse(ctx, response); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE deadline_response SET deadline=now()-interval '1 second'"); err != nil {
		t.Fatal(err)
	}
	if got, err := catalog.ClaimDeadlineResponses(ctx, 4); err != nil || len(got) != 0 {
		t.Fatal("consumed expired response", err)
	}
	var remaining int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM deadline_response").Scan(&remaining); err != nil || remaining != 0 {
		t.Fatal("retained expired response", err)
	}
	checks, err = catalog.ClaimPollDeadlineChecks(ctx, deadline.Add(-time.Second), deadline, 4)
	if err != nil || len(checks) != 0 {
		t.Fatalf("deadline retry budget was not exhausted: %+v, %v", checks, err)
	}

	voter := common.UserID{Value: 290}
	lateVoter := common.UserID{Value: 291}
	for _, vote := range []struct {
		user    common.UserID
		at      time.Time
		options []int
	}{
		{voter, now, []int{0}},
		{voter, now.Add(4 * time.Second), []int{1}},
		{voter, now.Add(5 * time.Second), nil},
		{lateVoter, now.Add(6 * time.Second), []int{1}},
	} {
		service := prediction.NewService(polls, nil, common.FixedClock(vote.at))
		if err := service.RecordVote(ctx, *poll.TelegramPollID, vote.user, vote.options, nil, "Voter"); err != nil {
			t.Fatal(err)
		}
	}
	if err := polls.RestoreVotesAtCutoff(ctx, poll.ID, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	votes, err := polls.Votes(ctx, poll.ID)
	if err != nil || len(votes) != 1 || votes[0].UserID != voter || votes[0].OptionIndex != 0 {
		t.Fatalf("votes at actual start: %+v, %v", votes, err)
	}

	semis, final := "Semifinal", "Grand-Final"
	match.Stage = &semis
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	published, err := polls.PublishedPollLinksForChat(ctx, []common.MatchID{match.ID, common.NewMatchID()}, poll.ChatID)
	if err != nil || len(published) != 1 || published[0].MatchID != match.ID || published[0].MessageID == nil {
		t.Fatalf("want published poll for requested match and chat, got %+v: %v", published, err)
	}
	stat := pg.NewScoringRepository(pool)
	cancelledRound := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "final-cancelled", Stage: &final,
		Status: competition.MatchCancelled, Format: format,
	}
	if _, err := catalog.SaveMatch(ctx, cancelledRound); err != nil {
		t.Fatal(err)
	}
	if got, err := stat.PersonalPlayoffs(ctx, voter, competition.GameCS2, &poll.ChatID); err != nil || len(got) != 0 {
		t.Fatalf("cancelled final must not count as a second round: %+v, %v", got, err)
	}

	finalAt := deadline.Add(time.Hour)
	if _, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "final-74815", Stage: &final,
		ScheduledAt: &finalAt, Status: competition.MatchNotStarted, Format: format,
	}); err != nil {
		t.Fatal(err)
	}
	if got, err := stat.PersonalPlayoffs(ctx, voter, competition.GameCS2, &poll.ChatID); err != nil ||
		len(got) != 2 || got[0].Stage != semis || got[0].Predicted == nil || got[1].Stage != final {
		t.Fatalf("playoff rounds: %+v, %v", got, err)
	}
	if streak, err := stat.PersonalBestStreak(ctx, voter, competition.GameCS2, &poll.ChatID); err != nil || streak != 0 {
		t.Fatalf("best streak with no settled votes = %d, %v", streak, err)
	}

	service := prediction.NewService(polls, nil, common.FixedClock(now))
	for _, update := range []struct {
		id      int64
		options []int
	}{
		{10, []int{0}}, {12, []int{1}}, {11, []int{0}}, {13, nil}, {12, []int{1}},
	} {
		if err := service.RecordTelegramVote(ctx, *poll.TelegramPollID, prediction.TelegramVote{UserID: voter, OptionIDs: update.options, DisplayName: "Voter", UpdateID: update.id, ReceivedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	votes, err = polls.Votes(ctx, poll.ID)
	if err != nil || len(votes) != 0 {
		t.Fatalf("out-of-order event restored a withdrawn vote: %+v, %v", votes, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE telegram_vote_watermark
		SET observed_at=now()-interval '8 days' WHERE poll_id=$1 AND user_id=$2`, poll.ID.Value, voter.Value); err != nil {
		t.Fatal(err)
	}
	if err := service.RecordTelegramVote(ctx, *poll.TelegramPollID, prediction.TelegramVote{UserID: voter, OptionIDs: []int{1}, DisplayName: "Voter", UpdateID: 1, ReceivedAt: now}); err != nil {
		t.Fatal(err)
	}
	votes, err = polls.Votes(ctx, poll.ID)
	if err != nil || len(votes) != 1 || votes[0].OptionIndex != 1 {
		t.Fatalf("new sequence vote = %+v, %v", votes, err)
	}
	afterCutoff := prediction.NewService(polls, nil, common.FixedClock(deadline.Add(time.Second)))
	arrival := deadline.Add(-time.Millisecond)
	dedup := pg.NewUpdateDeduplicator(pool)
	first, err := dedup.Begin(ctx, 2, &arrival)
	if err != nil || first.Token == uuid.Nil || first.FirstReceivedAt == nil || !first.FirstReceivedAt.Equal(arrival) {
		t.Fatalf("initial vote claim = %+v, %v", first, err)
	}
	if err := dedup.Finish(ctx, 2, first.Token, false); err != nil {
		t.Fatal(err)
	}
	if err := dedup.Finish(ctx, 2, first.Token, true); err == nil {
		t.Fatal("released vote owner completed the update")
	}
	retriedAt := deadline.Add(time.Second)
	retry, err := dedup.Begin(ctx, 2, &retriedAt)
	if err != nil || retry.Token == uuid.Nil || retry.Token == first.Token || retry.FirstReceivedAt == nil || !retry.FirstReceivedAt.Equal(arrival) {
		t.Fatalf("retried vote claim = %+v, %v", retry, err)
	}
	if err := afterCutoff.RecordTelegramVote(ctx, *poll.TelegramPollID, prediction.TelegramVote{UserID: voter, OptionIDs: []int{0}, DisplayName: "Voter", UpdateID: 2, ReceivedAt: *retry.FirstReceivedAt}); err != nil {
		t.Fatal(err)
	}
	if err := dedup.Finish(ctx, 2, retry.Token, true); err != nil {
		t.Fatal(err)
	}
	if err := afterCutoff.RecordTelegramVote(ctx, *poll.TelegramPollID, prediction.TelegramVote{UserID: voter, OptionIDs: []int{1}, DisplayName: "Voter", UpdateID: 3, ReceivedAt: deadline}); err != nil {
		t.Fatal(err)
	}
	votes, err = polls.Votes(ctx, poll.ID)
	if err != nil || len(votes) != 1 || votes[0].OptionIndex != 0 || !votes[0].VotedAt.Equal(arrival) {
		t.Fatalf("vote arrival did not govern the cutoff: %+v, %v", votes, err)
	}

	newDeadline := deadline.Add(time.Minute)
	nextCheckAt := newDeadline.Add(-15 * time.Second)
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET closes_at=$2 WHERE match_id=$1", match.ID.Value, newDeadline); err != nil {
		t.Fatal(err)
	}
	if current, err := catalog.PollDeadlineCurrent(ctx, claim, now); err != nil || current {
		t.Fatal("claim followed a rescheduled poll")
	}
	checks, err = catalog.ClaimPollDeadlineChecks(ctx, nextCheckAt, newDeadline, 4)
	if err != nil || len(checks) != 1 || !checks[0].Deadline.Equal(newDeadline) {
		t.Fatalf("new deadline should have its own check: %+v, %v", checks, err)
	}
	if err := catalog.CompletePollDeadlineCheck(ctx, match.ID, deadline); err != nil {
		t.Fatal(err)
	}
	pending, err = catalog.PollDeadlineCheckPending(ctx, nextCheckAt.Add(5*time.Second), newDeadline)
	if err != nil || !pending {
		t.Fatalf("old completion suppressed the new deadline retry: %v, %v", pending, err)
	}
	if err := catalog.CompletePollDeadlineCheck(ctx, match.ID, newDeadline); err != nil {
		t.Fatal(err)
	}
	pending, err = catalog.PollDeadlineCheckPending(ctx, nextCheckAt.Add(5*time.Second), newDeadline)
	if err != nil || pending {
		t.Fatalf("completed deadline can still be retried: %v, %v", pending, err)
	}

}

func TestPersonalScheduleFiltersSubscriptionOwner(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)
	user := common.UserID{Value: 478}
	other := common.UserID{Value: 479}
	for _, id := range []common.UserID{user, other} {
		if _, err := chats.Save(ctx, chat.Settings{
			ChatID: common.ChatID{Value: id.Value}, Locale: common.LocaleEN, Timezone: "UTC", Active: true,
		}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `INSERT INTO chat_enabled_game(chat_id,game_id)
			SELECT $1,id FROM game WHERE code='CS2' ON CONFLICT DO NOTHING`, id.Value); err != nil {
			t.Fatal(err)
		}
	}
	event, err := catalog.SaveEvent(ctx, competition.Event{
		ID: common.NewEventID(), ExternalID: "schedule-fixture", Name: "Cup",
		Game: competition.GameCS2, Provider: "PANDASCORE", Status: competition.EventRunning,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO event_subscription(chat_id,event_id,subscribed_at) VALUES ($1,$2,now())", user.Value, event.ID.Value); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	starts := now.Add(time.Hour)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	match, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "schedule-match",
		ScheduledAt: &starts, Status: competition.MatchNotStarted, Format: format,
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := common.ChatID{Value: user.Value}
	before, err := scoringRepo.SubscriptionSchedule(ctx, owner, competition.GameCS2, now, 100, true)
	if err != nil || len(before) != 1 || before[0].MatchID != match.ID {
		t.Fatalf("personal schedule = %+v, %v", before, err)
	}
	match.FirstTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "calendar-first-team", Name: "Team A"}
	match.SecondTeam = &competition.Team{ID: common.NewTeamID(), ExternalID: "calendar-second-team", Name: "Team B"}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	withTeams, err := scoringRepo.SubscriptionSchedule(ctx, owner, competition.GameCS2, now, 100, true)
	if err != nil || len(withTeams) != 1 || withTeams[0].Version != before[0].Version+1 ||
		withTeams[0].First != "Team A" || withTeams[0].Second != "Team B" {
		t.Fatalf("team confirmation did not update the calendar version: %+v, %v", withTeams, err)
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	unchanged, err := scoringRepo.SubscriptionSchedule(ctx, owner, competition.GameCS2, now, 100, true)
	if err != nil || len(unchanged) != 1 || unchanged[0].Version != withTeams[0].Version {
		t.Fatalf("unchanged participants advanced the calendar version: %+v, %v", unchanged, err)
	}
	postponed := starts.Add(time.Hour).Truncate(time.Microsecond)
	match.ScheduledAt = &postponed
	match.Status = competition.MatchPostponed
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	after, err := scoringRepo.SubscriptionSchedule(ctx, owner, competition.GameCS2, now, 100, true)
	if err != nil || len(after) != 1 || after[0].MatchID != before[0].MatchID ||
		after[0].Version <= withTeams[0].Version || after[0].Status != competition.MatchPostponed || !after[0].StartsAt.Equal(postponed) {
		t.Fatalf("rescheduled calendar event must keep identity and advance version: before=%+v after=%+v: %v", before, after, err)
	}
	if got, err := scoringRepo.SubscriptionSchedule(ctx, common.ChatID{Value: other.Value}, competition.GameCS2, now, 100, true); err != nil || len(got) != 0 {
		t.Fatalf("another user's schedule = %+v, %v", got, err)
	}
	match.ScheduledAt = nil
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	if got, err := scoringRepo.SubscriptionSchedule(ctx, owner, competition.GameCS2, now, 100, true); err != nil || len(got) != 0 {
		t.Fatalf("postponed match without a new date must stay out of the schedule: %+v, %v", got, err)
	}
}

func TestSubscriptionScheduleExportReadsBeyondPreviewWithinThirtyDays(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	owner := common.ChatID{Value: -883}
	if err := pg.NewChatRepository(pool).SetEnabledGames(ctx, owner, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, `
		INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) VALUES($1,$2,$3,true)
	`, owner.Value, match.EventID.Value, now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO esport_match(id,event_id,provider_id,external_id,status,series_kind,series_size,scheduled_at)
		SELECT gen_random_uuid(), event_id, provider_id, 'export-'||n, 'NOT_STARTED', series_kind, series_size,
		       $2::timestamptz + n * interval '1 minute'
		FROM esport_match CROSS JOIN generate_series(1,120) n WHERE id=$1
		UNION ALL
		SELECT gen_random_uuid(), event_id, provider_id, 'outside-export', 'NOT_STARTED', series_kind, series_size,
		       $2::timestamptz + interval '30 days'
		FROM esport_match WHERE id=$1
	`, match.ID.Value, now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET scheduled_at=NULL WHERE id=$1", match.ID.Value); err != nil {
		t.Fatal(err)
	}
	repo := pg.NewScoringRepository(pool)
	preview, err := repo.SubscriptionSchedule(ctx, owner, competition.GameCS2, now, 100, true)
	if err != nil || len(preview) != 100 || !preview[99].StartsAt.Equal(now.Add(100*time.Minute)) {
		t.Fatalf("preview entries=%d (error: %v)", len(preview), err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO match_poll(id,chat_id,match_id,status,closes_at,telegram_message_id)
		VALUES($1,$2,$3,'OPEN',$4,42)
	`, common.NewPollID().Value, owner.Value, preview[0].MatchID.Value, preview[0].StartsAt); err != nil {
		t.Fatal(err)
	}
	withLink, err := repo.SubscriptionSchedule(ctx, owner, competition.GameCS2, now, 1, true)
	if err != nil || len(withLink) != 1 || withLink[0].MessageID == nil || *withLink[0].MessageID != 42 {
		t.Fatalf("preview poll link = %+v (error: %v)", withLink, err)
	}

	export, err := repo.SubscriptionSchedule(ctx, owner, competition.GameCS2, now, 1001, false)
	if err != nil || len(export) != 120 {
		t.Fatalf("export entries=%d (error: %v)", len(export), err)
	}
	if export[0].MessageID != nil {
		t.Fatalf("calendar loaded an unused poll link: %v", *export[0].MessageID)
	}

	for i, entry := range export {
		if want := now.Add(time.Duration(i+1) * time.Minute); !entry.StartsAt.Equal(want) {
			t.Fatalf("entry %d starts at %v, want %v", i, entry.StartsAt, want)
		}
	}
}

func TestPandaScoreResourceCooldownKeepsIndependentDeadlinesAvailable(t *testing.T) {
	pool, ctx := newTestPool(t)
	a, b := pg.NewPandaScoreBudget(pool), pg.NewPandaScoreBudget(pool)
	const key = "resource:one"
	if err := a.Cooldown(ctx, key, time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	check := func(k string, want bool) {
		t.Helper()
		if ok, err := b.ReserveResource(ctx, "account", k, "", true); err != nil || ok != want {
			t.Fatalf("allowed=%v want=%v err=%v", ok, want, err)
		}
	}
	check(key, false)
	check("resource:two", true)
	if ok, err := b.ReserveResource(ctx, "account", "resource:two", key, false); err != nil || ok {
		t.Fatal("route cooldown missed", err)
	}
	var used int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM pandascore_request WHERE token_hash='account'").Scan(&used); err != nil || used != 1 {
		t.Fatal("blocked request consumed quota", used, err)
	}
	_, available, err := pg.NewCompetitionRepository(pool).LiveRefreshEvents(ctx, []common.EventID{common.NewEventID()}, time.Now())
	if err != nil || !available {
		t.Fatal("resource pause blocked live refresh", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE pandascore_cooldown SET until_at=now()-interval '1 second' WHERE token_hash=$1", key); err != nil {
		t.Fatal(err)
	}
	check(key, true)
	if err := a.Cooldown(ctx, "account", time.Now().Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	check(key, false)
	check("resource:two", false)
	var n int
	if err := pool.QueryRow(ctx, "SELECT count(*) FROM pandascore_request WHERE token_hash='account'").Scan(&n); err != nil || n != 2 {
		t.Fatalf("charged %d requests: %v", n, err)
	}
}

func TestPandaScoreObservedBalanceAcrossReplicas(t *testing.T) {
	pool, ctx := newTestPool(t)
	a, b := pg.NewPandaScoreBudget(pool), pg.NewPandaScoreBudget(pool)
	reserve := func(key string) int64 {
		t.Helper()
		n, err := a.ReserveRequest(ctx, key, "", "", false)
		if err != nil || n == 0 {
			t.Fatal("missing reservation", err)
		}
		return n
	}
	first, second := reserve("a"), reserve("b")
	if err := b.ObserveRemaining(ctx, second, 700); err != nil {
		t.Fatal(err)
	}
	if err := a.ObserveRemaining(ctx, first, 103); err != nil {
		t.Fatal(err)
	}
	if err := a.ObserveRemaining(ctx, first, 800); err != nil {
		t.Fatal(err)
	}
	var group sync.WaitGroup
	var regular atomic.Int32
	for i := range 16 {
		group.Go(func() {
			ok, err := pg.NewPandaScoreBudget(pool).Reserve(ctx, fmt.Sprint(i), false)
			if err != nil {
				t.Error(err)
			}
			if ok {
				regular.Add(1)
			}
		})
	}
	group.Wait()
	if regular.Load() != 2 {
		t.Fatalf("regular reservations %d", regular.Load())
	}
	if ok, err := b.Reserve(ctx, "new-key", true); err != nil || !ok {
		t.Fatal("deadline reserve lost", err)
	}
	if _, err := pool.Exec(ctx, "UPDATE pandascore_request SET requested_at=now()-interval '61 minutes'"); err != nil {
		t.Fatal(err)
	}
	fresh := reserve("new-key")
	if err := a.ObserveRemaining(ctx, fresh, 1); err != nil {
		t.Fatal(err)
	}
	for i := range 2 {
		if ok, err := b.Reserve(ctx, "other", true); err != nil || ok != (i == 0) {
			t.Fatal("last unit", i, err)
		}
	}
}

func TestPandaScoreOverlappingResponsesProtectLastUnit(t *testing.T) {
	pool, ctx := newTestPool(t)
	b := pg.NewPandaScoreBudget(pool)
	first, err := b.ReserveRequest(ctx, "old", "", "", true)
	if err != nil || first == 0 {
		t.Fatal(err)
	}
	second, err := b.ReserveRequest(ctx, "new", "", "", true)
	if err != nil || second == 0 {
		t.Fatal(err)
	}
	if err := b.ObserveRemaining(ctx, second, 1); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.Reserve(ctx, "third", true); ok || err != nil {
		t.Fatal("overspent while earlier request was outstanding", err)
	}
	if err := b.ObserveRemaining(ctx, first, 30); err != nil {
		t.Fatal(err)
	}
	if ok, err := b.Reserve(ctx, "third", true); ok || err != nil {
		t.Fatal("late response reopened allowance", err)
	}
}
