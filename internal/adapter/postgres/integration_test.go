//go:build integration

package postgres_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"
	tcpostgres "github.com/testcontainers/testcontainers-go/modules/postgres"

	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/domain/feedback"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/domain/subscription"
	"cybersport-predictor/internal/platform/common"
)

// sharedDSN points at the one postgres:17-alpine container this whole
// package's tests run against — started once by TestMain instead of once
// per test. None of these tests call t.Parallel(), so running them one
// after another against a single shared, migrated schema is safe as long
// as each test leaves it empty for the next one (see newTestPool).
var sharedDSN string

// TestMain starts that one container, migrates it, runs every test in the
// package, and tears the container down afterward. A container boot is the
// expensive part of each of these tests (not the SQL itself), so paying for
// it once instead of ~60 times is most of the win.
func TestMain(m *testing.M) {
	ctx := context.Background()
	container, err := tcpostgres.Run(ctx, "postgres:17-alpine",
		tcpostgres.WithDatabase("cs2predictor"),
		tcpostgres.WithUsername("cs2predictor"),
		tcpostgres.WithPassword("cs2predictor"),
		tcpostgres.BasicWaitStrategies(),
	)
	if err != nil {
		fmt.Fprintln(os.Stderr, "start shared postgres container:", err)
		os.Exit(1)
	}
	defer func() { _ = container.Terminate(ctx) }()

	dsn, err := container.ConnectionString(ctx, "sslmode=disable")
	if err != nil {
		fmt.Fprintln(os.Stderr, "connection string:", err)
		os.Exit(1)
	}
	if err := pg.Migrate(ctx, dsn); err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
	sharedDSN = dsn

	os.Exit(m.Run())
}

// newTestPool connects to the package's shared container and hands back a
// pool already sitting on a freshly migrated, empty schema. The emptying
// happens in t.Cleanup rather than up front, so a test that fails mid-run
// still leaves the database clean for whatever runs after it, and a panic
// inside the test still gets a chance to clean up before the pool closes.
func newTestPool(t testing.TB) (*pgxpool.Pool, context.Context) {
	t.Helper()
	ctx := context.Background()

	pool, err := pgxpool.New(ctx, sharedDSN)
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(func() {
		if err := truncateAllTables(ctx, pool); err != nil {
			t.Errorf("cleaning up the shared database after the test: %v", err)
		}
		pool.Close()
	})
	return pool, ctx
}

// seedTables holds the static reference data a couple of migrations insert
// once rather than data any test ever creates. Games, providers and verified
// aliases are read by code but never written by
// it. A fresh `go run` migration also only inserts these once; truncating
// them between tests would just be data no later migration re-seeds,
// exactly the gap that produced "game code CS2 is not seeded" here.
var seedTables = map[string]bool{
	"game":                         true,
	"data_provider":                true,
	"verified_provider_team_alias": true,
}

// truncateAllTables empties every ordinary table in the public schema —
// everything but goose's own migration-tracking table and the static
// reference tables above — in one dynamic TRUNCATE ... CASCADE.
// Discovering the table list from pg_tables rather than hardcoding it means
// a newly added table is covered automatically, with nothing here to
// forget to update. TRUNCATE on a partitioned table (outbox_event) cascades
// to its partitions on its own, so those need no special handling either.
func truncateAllTables(ctx context.Context, pool *pgxpool.Pool) error {
	rows, err := pool.Query(ctx,
		`SELECT tablename FROM pg_tables WHERE schemaname = 'public' AND tablename <> 'goose_db_version'`)
	if err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			rows.Close()
			return fmt.Errorf("scan table name: %w", err)
		}
		if seedTables[name] {
			continue
		}
		names = append(names, pgx.Identifier{name}.Sanitize())
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list tables: %w", err)
	}
	if len(names) == 0 {
		return nil
	}
	if _, err := pool.Exec(ctx, "TRUNCATE TABLE "+strings.Join(names, ", ")+" RESTART IDENTITY CASCADE"); err != nil {
		return fmt.Errorf("truncate: %w", err)
	}
	return nil
}

// TestPredictionIsPersistedScoredAndRankedWithinItsChat exercises the full
// path against a real Postgres via testcontainers-go: chat ->
// event/team/match -> poll+options (write-once) -> vote (auto-creates
// user) -> award replace -> leaderboard SQL join -> medal upsert-by-rank.
func TestPredictionIsPersistedScoredAndRankedWithinItsChat(t *testing.T) {
	pool, ctx := newTestPool(t)

	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	chatID := common.ChatID{Value: -100123}

	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Test chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatalf("save chat: %v", err)
	}

	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	event := competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "IEM Test", ExternalID: "event-1",
		Status: competition.EventRunning, StartsAt: &now, Provider: "PANDASCORE",
	}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatalf("save event: %v", err)
	}

	firstTeam := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "team-1"}
	secondTeam := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "team-2"}
	stage := "Final"
	score := competition.MatchScore{First: 2, Second: 1}
	match := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "match-1",
		FirstTeam: &firstTeam, SecondTeam: &secondTeam, Stage: &stage,
		ScheduledAt: &now, ActualStartedAt: &now, Status: competition.MatchFinished,
		Format: format, Score: &score,
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatalf("save match: %v", err)
	}

	closesAt := now
	telegramPollID := "tg-poll"
	telegramMessageID := int64(10)
	options := make([]prediction.Option, 0)
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}
	poll := prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
		TelegramPollID: &telegramPollID, TelegramMessageID: &telegramMessageID,
		Options: options, Status: prediction.PollClosed, ClosesAt: closesAt,
	}
	if _, err := predictions.SavePoll(ctx, poll); err != nil {
		t.Fatalf("save poll: %v", err)
	}

	voter := common.UserID{Value: 7}
	username := "alex"
	if err := predictions.SaveVote(ctx, prediction.Vote{
		PollID: poll.ID, UserID: voter, OptionIndex: 1, Username: &username, DisplayName: "Alex", VotedAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("save vote: %v", err)
	}

	if err := scoringRepo.ReplaceAwards(ctx, poll.ID, []scoring.Award{{
		PollID: poll.ID, UserID: voter,
		Points: 2, Kind: scoring.AwardExactScore, AwardedAt: now.Add(time.Minute),
	}}); err != nil {
		t.Fatalf("replace awards: %v", err)
	}

	standings, err := scoringRepo.Leaderboard(ctx, chatID, scoring.ForEvent(event.ID))
	if err != nil {
		t.Fatalf("leaderboard: %v", err)
	}
	ranks, err := scoringRepo.SettlementRanks(ctx, chatID, scoring.ForEvent(event.ID))
	if err != nil || len(ranks) != len(standings) {
		t.Fatalf("settlement ranks = %+v, %v; want %+v", ranks, err, standings)
	}
	for i, rank := range ranks {
		if want := standings[i]; rank.UserID != want.UserID || rank.Rank != want.Rank || rank.Points != want.Points {
			t.Fatalf("settlement rank %d = %+v; want %+v", i, rank, want)
		}
	}

	if len(standings) != 1 {
		t.Fatalf("expected 1 standing, got %d: %+v", len(standings), standings)
	}
	s := standings[0]
	if s.Rank != 1 || s.Points != 2 || s.ExactPredictions != 1 || s.CorrectPredictions != 1 || s.Predictions != 1 || s.Tournaments != 1 || s.AccuracyPercent() != 100 {
		t.Fatalf("unexpected standing: %+v", s)
	}

	// The same Telegram user may vote in many chats. Leaderboards and every
	// derived metric must stay scoped to the requested chat rather than merge
	// votes globally by telegram_user.id.
	otherChatID := common.ChatID{Value: -100456}
	otherSettings := chat.Settings{ChatID: otherChatID, Title: "Other chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true, PointsMode: competition.PointsExact}
	if _, err := chats.Save(ctx, otherSettings); err != nil {
		t.Fatalf("save other chat: %v", err)
	}
	otherTelegramPollID := "tg-poll-other"
	otherTelegramMessageID := int64(11)
	otherPoll := prediction.Poll{
		ID: common.NewPollID(), ChatID: otherChatID, MatchID: match.ID,
		TelegramPollID: &otherTelegramPollID, TelegramMessageID: &otherTelegramMessageID,
		Options: options, Status: prediction.PollClosed, ClosesAt: closesAt,
	}
	if _, err := predictions.SavePoll(ctx, otherPoll); err != nil {
		t.Fatalf("save other poll: %v", err)
	}
	if err := predictions.SaveVote(ctx, prediction.Vote{
		PollID: otherPoll.ID, UserID: voter, OptionIndex: 1, Username: &username, DisplayName: "Alex", VotedAt: now.Add(-time.Minute),
	}); err != nil {
		t.Fatalf("save other-chat vote: %v", err)
	}
	if err := scoringRepo.ReplaceAwards(ctx, otherPoll.ID, []scoring.Award{{
		PollID: otherPoll.ID, UserID: voter,
		Points: 2, Kind: scoring.AwardExactScore, AwardedAt: now.Add(time.Minute),
	}}); err != nil {
		t.Fatalf("replace other-chat awards: %v", err)
	}

	standings, err = scoringRepo.Leaderboard(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatalf("chat-scoped leaderboard: %v", err)
	}
	if len(standings) != 1 || standings[0].Points != 2 || standings[0].Predictions != 1 || standings[0].Tournaments != 1 {
		t.Fatalf("other chat leaked into leaderboard: %+v", standings)
	}

	// Personal statistics intentionally do the opposite: they aggregate the
	// same Telegram user across every chat. Poll participations are distinct
	// (two votes), while the same tournament is counted once globally.
	personal, err := scoringRepo.UserStats(ctx, voter, scoring.AllTime())
	if err != nil {
		t.Fatalf("personal all-time stats: %v", err)
	}
	if personal == nil || personal.Points != 4 || personal.Predictions != 2 || personal.CorrectPredictions != 2 || personal.Tournaments != 1 || personal.AccuracyPercent() != 100 {
		t.Fatalf("unexpected cross-chat personal stats: %+v", personal)
	}
	personalYear, err := scoringRepo.UserStats(ctx, voter, scoring.ForYear(2026))
	if err != nil {
		t.Fatalf("personal yearly stats: %v", err)
	}
	if personalYear == nil || personalYear.Predictions != 2 || personalYear.Points != 4 {
		t.Fatalf("unexpected cross-chat yearly stats: %+v", personalYear)
	}
	months, err := scoringRepo.AvailableUserMonths(ctx, voter)
	if err != nil {
		t.Fatalf("personal available months: %v", err)
	}
	if len(months) != 1 || months[0].Year != 2026 || months[0].Month != time.September {
		t.Fatalf("unexpected personal months: %+v", months)
	}
	scopedMonths, err := scoringRepo.AvailableUserMonthsForPeriod(ctx, voter, scoring.AllTime().ForGame(competition.GameCS2).ForChat(&chatID))
	if err != nil || len(scopedMonths) != 1 || scopedMonths[0] != months[0] {
		t.Fatalf("unexpected months in the selected CS2 chat: %+v: %v", scopedMonths, err)
	}
	dotaMonths, err := scoringRepo.AvailableUserMonthsForPeriod(ctx, voter, scoring.AllTime().ForGame(competition.GameDota2))
	if err != nil || len(dotaMonths) != 0 {
		t.Fatalf("want no months for a game without settled votes, got %+v: %v", dotaMonths, err)
	}

	chatStats, err := scoringRepo.UserChatStats(ctx, voter)
	if err != nil {
		t.Fatalf("personal per-chat stats: %v", err)
	}
	if len(chatStats) != 2 {
		t.Fatalf("expected stats for 2 chats, got %d: %+v", len(chatStats), chatStats)
	}
	for _, row := range chatStats {
		if row.Points != 2 || row.Predictions != 1 || row.Tournaments != 1 || row.AccuracyPercent() != 100 {
			t.Fatalf("unexpected per-chat personal stats row: %+v", row)
		}
	}

	scoped, err := scoringRepo.UserChatStatsForPeriod(ctx, voter, scoring.ForMonth(2026, time.September).ForChat(&chatID))
	if err != nil || len(scoped) != 1 || scoped[0].ChatID != chatID || scoped[0].Points != 2 || scoped[0].AccuracyPercent() != 100 {
		t.Fatalf("unexpected scoped chat results: %+v: %v", scoped, err)
	}
	outside, err := scoringRepo.UserChatStatsForPeriod(ctx, voter, scoring.ForMonth(2026, time.August))
	if err != nil || len(outside) != 0 {
		t.Fatalf("want no chat results outside the match month, got %+v: %v", outside, err)
	}

	if err := scoringRepo.AwardMedals(ctx, chatID, event.ID, standings, now); err != nil {
		t.Fatalf("award medals: %v", err)
	}
	medals, err := scoringRepo.MedalCounts(ctx, chatID)
	if err != nil {
		t.Fatalf("medal counts: %v", err)
	}
	if medals[voter].Gold != 1 {
		t.Fatalf("expected gold=1 for voter, got %+v", medals[voter])
	}
	otherSettings.PointsMode = competition.PointsCurrent
	if _, err := chats.Save(ctx, otherSettings); err != nil {
		t.Fatal(err)
	}
	stored, err := predictions.SavePoll(ctx, otherPoll)
	if err != nil || stored.PointsMode != competition.PointsExact {
		t.Fatalf("poll scoring after chat changed: %+v %v", stored, err)
	}
	if err := predictions.SaveVote(ctx, prediction.Vote{
		PollID: otherPoll.ID, UserID: voter, OptionIndex: 0, DisplayName: "Alex", VotedAt: now.Add(-time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := scoring.NewService(predictions, scoringRepo, common.SystemUTCClock()).Settle(ctx, event, match, stored); err != nil {
		t.Fatalf("settle zero-point win prediction: %v", err)
	}
	standings, err = scoringRepo.Leaderboard(ctx, otherChatID, scoring.ForEvent(event.ID))
	if err != nil || len(standings) != 1 || standings[0].Points != 0 || standings[0].CorrectPredictions != 1 || standings[0].ExactPredictions != 0 {
		t.Fatalf("unexpected exact-only standings: %+v %v", standings, err)
	}
}

// TestClusterLock_MutualExclusion verifies pg_try_advisory_lock actually
// excludes a concurrent holder of the same lock name, and that the lock is
// released (available again) once the first Execute call returns.
func TestClusterLock_MutualExclusion(t *testing.T) {
	pool, ctx := newTestPool(t)
	lock := pg.NewClusterLock(pool)

	holding := make(chan struct{})
	release := make(chan struct{})
	firstAcquired := make(chan bool, 1)

	go func() {
		acquired, err := lock.Execute(ctx, "test-lock", func(ctx context.Context) error {
			close(holding)
			<-release
			return nil
		})
		if err != nil {
			t.Errorf("first Execute: %v", err)
		}
		firstAcquired <- acquired
	}()

	<-holding // wait until the first goroutine actually holds the lock

	acquired, err := lock.Execute(ctx, "test-lock", func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if acquired {
		t.Fatal("expected the second Execute to find the lock already held")
	}

	close(release)
	if !<-firstAcquired {
		t.Fatal("expected the first Execute to have acquired the lock")
	}

	acquired, err = lock.Execute(ctx, "test-lock", func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !acquired {
		t.Fatal("expected the lock to be available again after the first holder released it")
	}
}

// TestClusterLock_DifferentNamesDoNotContend verifies two different lock
// names don't block each other.
func TestClusterLock_DifferentNamesDoNotContend(t *testing.T) {
	pool, ctx := newTestPool(t)
	lock := pg.NewClusterLock(pool)

	holding := make(chan struct{})
	release := make(chan struct{})
	go func() {
		_, _ = lock.Execute(ctx, "lock-a", func(context.Context) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	defer close(release)

	acquired, err := lock.Execute(ctx, "lock-b", func(context.Context) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	if !acquired {
		t.Fatal("expected a differently-named lock to be independently acquirable")
	}
}

// TestUpdateDeduplicator_ClaimIsExclusiveThenReleasable verifies claim
// returns true only for the first caller, and that release lets a later
// claim of the same update id succeed again (used to un-claim after a
// failed webhook handler, so Telegram's retry can reprocess it).
func TestUpdateDeduplicator_ClaimIsExclusiveThenReleasable(t *testing.T) {
	pool, ctx := newTestPool(t)
	dedup := pg.NewUpdateDeduplicator(pool)

	first, err := dedup.Claim(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if !first {
		t.Fatal("expected the first claim to succeed")
	}

	second, err := dedup.Claim(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if second {
		t.Fatal("expected a duplicate claim to fail")
	}

	if err := dedup.Release(ctx, 42); err != nil {
		t.Fatal(err)
	}

	third, err := dedup.Claim(ctx, 42)
	if err != nil {
		t.Fatal(err)
	}
	if !third {
		t.Fatal("expected a claim after release to succeed again")
	}
}

func TestTelegramUpdateLeaseRecoversAndFencesOldWorkers(t *testing.T) {
	pool, ctx := newTestPool(t)
	dedup := pg.NewUpdateDeduplicator(pool)
	first, err := dedup.Begin(ctx, 43, nil)
	if err != nil || first.Completed || first.Token == uuid.Nil {
		t.Fatalf("initial lease = %+v, %v", first, err)
	}
	if lease, err := dedup.Begin(ctx, 43, nil); err != nil || lease.Completed || lease.Token != uuid.Nil {
		t.Fatalf("active duplicate = %+v, %v", lease, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE processed_telegram_update SET lease_until=now() WHERE update_id=43"); err != nil {
		t.Fatal(err)
	}
	second, err := dedup.Begin(ctx, 43, nil)
	if err != nil || second.Completed || second.Token == uuid.Nil || second.Token == first.Token {
		t.Fatalf("recovered lease = %+v, %v", second, err)
	}
	if err := dedup.Finish(ctx, 43, first.Token, false); err == nil {
		t.Fatal("expired owner released the replacement lease")
	}
	if err := dedup.Finish(ctx, 43, second.Token, true); err != nil {
		t.Fatal(err)
	}
	if lease, err := dedup.Begin(ctx, 43, nil); err != nil || !lease.Completed || lease.Token != uuid.Nil {
		t.Fatalf("completed duplicate = %+v, %v", lease, err)
	}
	command, err := dedup.Begin(ctx, 44, nil)
	if err != nil || command.Token == uuid.Nil || command.FirstReceivedAt != nil {
		t.Fatalf("initial command lease = %+v, %v", command, err)
	}
	if err := dedup.Finish(ctx, 44, command.Token, false); err != nil {
		t.Fatal(err)
	}
	var saved bool
	if err := pool.QueryRow(ctx, "SELECT EXISTS(SELECT 1 FROM processed_telegram_update WHERE update_id=44)").Scan(&saved); err != nil || saved {
		t.Fatalf("failed command claim was retained: %v, %v", saved, err)
	}
}

// TestSubscriptionRepository_UnsubscribeSoftDeletes verifies Unsubscribe
// sets active=false rather than deleting the row — SubscribedChats and
// Subscriptions must both stop returning it, but the subscription history
// itself is preserved.
func TestSubscriptionRepository_UnsubscribeSoftDeletes(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	subs := pg.NewSubscriptionRepository(pool)

	chatID := common.ChatID{Value: -555}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "E", ExternalID: "e1", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: chatID, EventID: event.ID, SubscribedAt: now, Active: true}); err != nil {
		t.Fatal(err)
	}

	active, err := subs.Subscriptions(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if len(active) != 1 {
		t.Fatalf("expected 1 active subscription before unsubscribe, got %d", len(active))
	}

	if err := subs.Unsubscribe(ctx, chatID, event.ID); err != nil {
		t.Fatal(err)
	}

	activeAfter, err := subs.Subscriptions(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if len(activeAfter) != 0 {
		t.Fatalf("expected 0 active subscriptions after unsubscribe, got %d", len(activeAfter))
	}
	chatsSubscribed, err := subs.SubscribedChats(ctx, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(chatsSubscribed) != 0 {
		t.Fatalf("expected SubscribedChats to exclude the unsubscribed chat, got %v", chatsSubscribed)
	}
}

// TestChatRepository_ModeratorLifecycle verifies AddModerator auto-creates
// the referenced telegram_user rows (needed to satisfy the FK), and that
// RemoveModerator reverses IsModerator.
func TestChatRepository_ModeratorLifecycle(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)

	chatID := common.ChatID{Value: -777}
	actor, target := common.UserID{Value: 1}, common.UserID{Value: 2}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	if isMod, err := chats.IsModerator(ctx, chatID, target); err != nil || isMod {
		t.Fatalf("expected target not to be a moderator yet, isMod=%v err=%v", isMod, err)
	}

	if err := chats.AddModerator(ctx, chat.Moderator{ChatID: chatID, UserID: target, AppointedBy: actor}); err != nil {
		t.Fatal(err)
	}
	if isMod, err := chats.IsModerator(ctx, chatID, target); err != nil || !isMod {
		t.Fatalf("expected target to be a moderator, isMod=%v err=%v", isMod, err)
	}

	if err := chats.RemoveModerator(ctx, chatID, target); err != nil {
		t.Fatal(err)
	}
	if isMod, err := chats.IsModerator(ctx, chatID, target); err != nil || isMod {
		t.Fatalf("expected target to no longer be a moderator, isMod=%v err=%v", isMod, err)
	}
}

// TestChatRepository_ModeratorPermissionsRoundTrip exercises the
// chat_moderator_permission table against a real Postgres: AddModerator's
// initial grant, ListModerators/ModeratorPermissions reading it back,
// SetModeratorPermissions replacing (not merging) the set, and — the one
// behavior no fake-backed unit test can verify — RemoveModerator's
// ON DELETE CASCADE actually clearing the permission rows with it rather
// than leaving them orphaned.
func TestChatRepository_ModeratorPermissionsRoundTrip(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)

	chatID := common.ChatID{Value: -778}
	actor, target := common.UserID{Value: 1}, common.UserID{Value: 2}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	if err := chats.AddModerator(ctx, chat.Moderator{
		ChatID: chatID, UserID: target, AppointedBy: actor,
		Username: "mod", DisplayName: "Mod", Permissions: chat.PresetStatsOnly(),
	}); err != nil {
		t.Fatal(err)
	}

	perms, err := chats.ModeratorPermissions(ctx, chatID, target)
	if err != nil {
		t.Fatal(err)
	}
	if len(perms) != 1 || perms[0] != chat.PermissionViewStats {
		t.Fatalf("ModeratorPermissions = %v, want exactly [view_stats]", perms)
	}

	mods, err := chats.ListModerators(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if len(mods) != 1 || len(mods[0].Permissions) != 1 || mods[0].Permissions[0] != chat.PermissionViewStats {
		t.Fatalf("ListModerators = %+v, want exactly one moderator with [view_stats]", mods)
	}

	// SetModeratorPermissions replaces the set — content preset has no
	// overlap with the stats-only preset it started from, so a merge bug
	// (INSERT without clearing first) would leave view_stats behind too.
	if err := chats.SetModeratorPermissions(ctx, chatID, target, chat.PresetContent()); err != nil {
		t.Fatal(err)
	}
	perms, err = chats.ModeratorPermissions(ctx, chatID, target)
	if err != nil {
		t.Fatal(err)
	}
	if !chat.HasPermission(perms, chat.PermissionManageEvents) || !chat.HasPermission(perms, chat.PermissionManageMatches) || chat.HasPermission(perms, chat.PermissionViewStats) {
		t.Fatalf("ModeratorPermissions after replace = %v, want exactly the content preset", perms)
	}

	// Clearing the set entirely (the "0 permissions" state a fresh
	// appointment can transiently be in) must round-trip to empty, not nil
	// vs. empty ambiguity or a leftover row.
	if err := chats.SetModeratorPermissions(ctx, chatID, target, nil); err != nil {
		t.Fatal(err)
	}
	if perms, err := chats.ModeratorPermissions(ctx, chatID, target); err != nil || len(perms) != 0 {
		t.Fatalf("ModeratorPermissions after clearing = %v, err=%v, want empty", perms, err)
	}

	if err := chats.SetModeratorPermissions(ctx, chatID, target, chat.PresetFullAccess()); err != nil {
		t.Fatal(err)
	}
	if err := chats.RemoveModerator(ctx, chatID, target); err != nil {
		t.Fatal(err)
	}
	if perms, err := chats.ModeratorPermissions(ctx, chatID, target); err != nil || len(perms) != 0 {
		t.Fatalf("expected ON DELETE CASCADE to clear permission rows with the moderator, got %v, err=%v", perms, err)
	}
}

// TestChatRepository_UserProfile checks the one read UserProfile has —
// nothing known yet returns nil, and AddModerator's telegram_user upsert
// (via ensureUser) makes the profile resolvable afterward.
func TestChatRepository_UserProfile(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)

	unknown := common.UserID{Value: 999999}
	if profile, err := chats.UserProfile(ctx, unknown); err != nil || profile != nil {
		t.Fatalf("expected nil profile for an unknown user, got %+v, err=%v", profile, err)
	}

	chatID := common.ChatID{Value: -779}
	actor, target := common.UserID{Value: 1}, common.UserID{Value: 2}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.AddModerator(ctx, chat.Moderator{ChatID: chatID, UserID: target, AppointedBy: actor, Username: "newmod", DisplayName: "New Mod"}); err != nil {
		t.Fatal(err)
	}

	profile, err := chats.UserProfile(ctx, target)
	if err != nil {
		t.Fatal(err)
	}
	if profile == nil || profile.Username != "newmod" || profile.DisplayName != "New Mod" {
		t.Fatalf("UserProfile = %+v, want username=newmod displayName=\"New Mod\"", profile)
	}
}

// TestInvitationRepository_CreateAcceptAndRevokeLifecycle exercises
// moderator_invitation against a real Postgres, including the one property
// a fake can only simulate rather than prove: UseInvitation's
// compare-and-swap WHERE clause enforces one-time use under the
// database's own concurrency guarantees, not just in application code.
func TestInvitationRepository_CreateAcceptAndRevokeLifecycle(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	invitations := pg.NewInvitationRepository(pool)

	chatID := common.ChatID{Value: -780}
	creator := common.UserID{Value: 1}
	acceptor := common.UserID{Value: 2}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	if inv, err := invitations.Invitation(ctx, "does-not-exist"); err != nil || inv != nil {
		t.Fatalf("expected nil for an unknown token, got %+v, err=%v", inv, err)
	}

	now := time.Now().UTC().Truncate(time.Second)
	inv := chat.ModeratorInvitation{
		Token: "test-token-1", ChatID: chatID, Permissions: chat.PresetContent(),
		CreatedBy: creator, CreatedAt: now, ExpiresAt: now.Add(72 * time.Hour),
	}
	if _, _, err := invitations.CreateInvitation(ctx, common.NewRequestID(), inv); err != nil {
		t.Fatal(err)
	}

	got, err := invitations.Invitation(ctx, inv.Token)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ChatID != chatID || got.CreatedBy != creator || got.UsedAt != nil || got.RevokedAt != nil {
		t.Fatalf("Invitation() = %+v, want a fresh, unused, unrevoked invitation", got)
	}
	if !chat.HasPermission(got.Permissions, chat.PermissionManageEvents) || !chat.HasPermission(got.Permissions, chat.PermissionManageMatches) {
		t.Fatalf("Invitation().Permissions = %v, want the content preset", got.Permissions)
	}
	if got.Status(now) != chat.InvitationPending {
		t.Fatalf("Status() = %v, want pending", got.Status(now))
	}

	if changed, err := invitations.UseInvitation(ctx, inv.Token, acceptor, inv.ExpiresAt); err != nil || changed {
		t.Fatal("expired invitation consumed")
	}
	ok, err := invitations.UseInvitation(ctx, inv.Token, acceptor, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("expected the first UseInvitation to succeed")
	}
	used, err := invitations.Invitation(ctx, inv.Token)
	if err != nil {
		t.Fatal(err)
	}
	if used.UsedAt == nil || used.UsedBy == nil || *used.UsedBy != acceptor {
		t.Fatalf("expected the invitation to record its acceptor, got %+v", used)
	}

	// The one-time-use guarantee: a second accept must not succeed, and
	// must not overwrite who claimed it.
	ok, err = invitations.UseInvitation(ctx, inv.Token, common.UserID{Value: 3}, now.Add(2*time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected a second UseInvitation on an already-used token to fail")
	}
	stillUsedByFirst, err := invitations.Invitation(ctx, inv.Token)
	if err != nil {
		t.Fatal(err)
	}
	if stillUsedByFirst.UsedBy == nil || *stillUsedByFirst.UsedBy != acceptor {
		t.Fatalf("expected UsedBy to remain the first acceptor, got %+v", stillUsedByFirst.UsedBy)
	}

	// A separate, never-used invitation: revoke makes it permanently
	// unusable, and revoking it twice is a harmless no-op.
	inv2 := chat.ModeratorInvitation{
		Token: "test-token-2", ChatID: chatID, Permissions: chat.PresetStatsOnly(),
		CreatedBy: creator, CreatedAt: now, ExpiresAt: now.Add(72 * time.Hour),
	}
	if _, _, err := invitations.CreateInvitation(ctx, common.NewRequestID(), inv2); err != nil {
		t.Fatal(err)
	}
	if changed, err := invitations.RevokeInvitation(ctx, common.ChatID{Value: -781}, inv2.Token); err != nil || changed {
		t.Fatal("invitation revoked by a different group")
	}
	if changed, err := invitations.RevokeInvitation(ctx, chatID, inv2.Token); err != nil || !changed {
		t.Fatal("invitation was not revoked")
	}
	if changed, err := invitations.RevokeInvitation(ctx, chatID, inv2.Token); err != nil || changed {
		t.Fatal("second revocation must be a no-op")
	}
	revoked, err := invitations.Invitation(ctx, inv2.Token)
	if err != nil {
		t.Fatal(err)
	}
	if revoked.RevokedAt == nil {
		t.Fatal("expected RevokedAt to be set")
	}
	if revoked.Status(now) != chat.InvitationRevoked {
		t.Fatalf("Status() = %v, want revoked", revoked.Status(now))
	}
	ok, err = invitations.UseInvitation(ctx, inv2.Token, acceptor, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if ok {
		t.Fatal("expected UseInvitation on a revoked invitation to fail")
	}
}

func TestChatRepository_ManagedChatsIndexRoundTrips(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)

	chatA := common.ChatID{Value: -901}
	chatB := common.ChatID{Value: -902}
	userID := common.UserID{Value: 501}
	otherUser := common.UserID{Value: 502}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatA, Title: "Chat A", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatB, Title: "Chat B", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	if err := chats.SetEnabledGames(ctx, chatA, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, chatB, []competition.GameCode{competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetAutoSubscribeGame(ctx, chatB, competition.GameDota2, true); err != nil {
		t.Fatal(err)
	}

	empty, err := chats.ManagedChats(ctx, userID)
	if err != nil || len(empty) != 0 {
		t.Fatalf("ManagedChats before any RecordManaged = %v, %v, want empty", empty, err)
	}

	if err := chats.RecordManaged(ctx, chatA, userID); err != nil {
		t.Fatal(err)
	}
	if err := chats.RecordManaged(ctx, chatB, userID); err != nil {
		t.Fatal(err)
	}

	got, err := chats.ManagedChats(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("ManagedChats = %+v, want 2 entries", got)
	}

	for _, settings := range got {
		dota := settings.ChatID == chatB
		if settings.GameEnabled(competition.GameDota2) != dota ||
			settings.AutoSubscribesTo(competition.GameDota2) != dota ||
			settings.GameEnabled(competition.GameCS2) == dota {
			t.Fatalf("managed chat game settings = %+v", settings)
		}
	}

	// Recording again (e.g. a second admin action) must upsert, not
	// duplicate — still exactly 2 rows for this user.
	if err := chats.RecordManaged(ctx, chatA, userID); err != nil {
		t.Fatal(err)
	}
	got2, err := chats.ManagedChats(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got2) != 2 {
		t.Fatalf("ManagedChats after re-recording chatA = %+v, want still 2 entries", got2)
	}

	summaries, err := chats.ManagedChatSummaries(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(summaries) != len(got2) {
		t.Fatalf("managed chat summaries = %+v, want %d entries", summaries, len(got2))
	}
	for i, group := range got2 {
		want := chat.ManagedChatSummary{ChatID: group.ChatID, Title: group.Title}
		if summaries[i] != want {
			t.Fatalf("managed chat summary %d = %+v, want %+v", i, summaries[i], want)
		}
	}

	if err := chats.RecordManaged(ctx, chatA, otherUser); err != nil {
		t.Fatal(err)
	}
	if exists, err := chats.HasManagedChat(ctx, otherUser); err != nil || !exists {
		t.Fatalf("HasManagedChat for an active group = %v, %v", exists, err)
	}

	// A deactivated chat must not appear in the picker.
	settingsA, err := chats.Find(ctx, chatA)
	if err != nil {
		t.Fatal(err)
	}
	settingsA.Active = false
	if _, err := chats.Save(ctx, *settingsA); err != nil {
		t.Fatal(err)
	}
	if exists, err := chats.HasManagedChat(ctx, otherUser); err != nil || exists {
		t.Fatalf("HasManagedChat with only an inactive group = %v, %v", exists, err)
	}
	got3, err := chats.ManagedChats(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got3) != 1 || got3[0].ChatID != chatB {
		t.Fatalf("ManagedChats after deactivating chatA = %+v, want only chatB", got3)
	}
	summaries, err = chats.ManagedChatSummaries(ctx, userID)
	if err != nil || len(summaries) != 1 || summaries[0].ChatID != chatB {
		t.Fatalf("managed chat summaries after deactivating chatA = %+v, %v, want only chatB", summaries, err)
	}
}

func TestChatRepository_DMSessionLifecycle(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)

	chatA := common.ChatID{Value: -903}
	chatB := common.ChatID{Value: -904}
	userID := common.UserID{Value: 502}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatA, Title: "Chat A", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatB, Title: "Chat B", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	none, err := chats.DMSession(ctx, userID)
	if err != nil || none != nil {
		t.Fatalf("DMSession before any SetDMSession = %v, %v, want nil, nil", none, err)
	}

	if err := chats.SetDMSession(ctx, userID, chatA); err != nil {
		t.Fatal(err)
	}
	got, err := chats.DMSession(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != chatA {
		t.Fatalf("DMSession = %v, want %v", got, chatA)
	}

	// Opening a second chat must overwrite, not add a second session — one
	// row per user by design.
	if err := chats.SetDMSession(ctx, userID, chatB); err != nil {
		t.Fatal(err)
	}
	got2, err := chats.DMSession(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if got2 == nil || *got2 != chatB {
		t.Fatalf("DMSession after switching = %v, want %v", got2, chatB)
	}

	if err := chats.ClearDMSession(ctx, userID); err != nil {
		t.Fatal(err)
	}
	cleared, err := chats.DMSession(ctx, userID)
	if err != nil || cleared != nil {
		t.Fatalf("DMSession after ClearDMSession = %v, %v, want nil, nil", cleared, err)
	}
}

func TestPendingApprovalRepository_CreateFindResolveRoundTrips(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	pending := pg.NewPendingApprovalRepository(pool)

	chatID := common.ChatID{Value: -905}
	userID := common.UserID{Value: 503}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "E", ExternalID: "e-pending", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	// RecordManaged (like requireManager's wrapper does in production, before
	// a pending-unsubscribe row referencing this user is ever created) is
	// what ensures the telegram_user row pending_unsubscribe.requested_by FKs
	// against exists.
	if err := chats.RecordManaged(ctx, chatID, userID); err != nil {
		t.Fatal(err)
	}

	missing, err := pending.Find(ctx, common.NewRequestID())
	if err != nil || missing != nil {
		t.Fatalf("Find of an unknown id = %v, %v, want nil, nil", missing, err)
	}

	requestID := common.NewRequestID()
	now := timeMustParse(t, "2026-08-03")
	p := chat.PendingApproval{
		ID: requestID, ChatID: chatID, Kind: chat.ApprovalUnsubscribe, EventID: &event.ID, RequestedBy: userID,
		CreatedAt: now, ExpiresAt: now.Add(24 * time.Hour), SelfConfirmable: true,
	}
	if err := pending.Create(ctx, p); err != nil {
		t.Fatal(err)
	}

	got, err := pending.Find(ctx, requestID)
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || got.ChatID != chatID || got.RequestedBy != userID || !got.SelfConfirmable {
		t.Fatalf("Find = %+v, want a round trip of %+v", got, p)
	}
	if got.Kind != chat.ApprovalUnsubscribe || got.EventID == nil || *got.EventID != event.ID {
		t.Fatalf("Find = %+v, want the unsubscribe's own event back", got)
	}
	if !got.CreatedAt.Equal(now) {
		t.Fatalf("CreatedAt = %v, want %v", got.CreatedAt, now)
	}

	if won, err := pending.Resolve(ctx, requestID, p.ExpiresAt); err != nil || won {
		t.Fatal("request accepted at its expiry")
	}
	if won, err := pending.Resolve(ctx, requestID, now); err != nil || !won {
		t.Fatalf("first decision: %t, %v", won, err)
	}
	resolved, err := pending.Find(ctx, requestID)
	if err != nil || resolved != nil {
		t.Fatalf("Find after Resolve = %v, %v, want nil, nil (resolved rows are excluded)", resolved, err)
	}

	// Resolving an already-resolved (or unknown) id must be a no-op, not an
	// error — a second tap on the same button must not fail loudly.
	if won, err := pending.Resolve(ctx, requestID, now); err != nil || won {
		t.Fatalf("duplicate decision: %t, %v", won, err)
	}
}

// TestChatRepository_DefaultTopTierOnlyRoundTrips covers the new
// default_top_tier_only column (migration 0007): it must persist true
// across a save/find round trip, default to false for a chat that never
// set it, and toggle back to false correctly (not just "truthy").
func TestChatRepository_DefaultTopTierOnlyRoundTrips(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	chatID := common.ChatID{Value: -888}

	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	got, err := chats.Find(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultTopTierOnly {
		t.Fatal("expected DefaultTopTierOnly to default to false")
	}

	got.DefaultTopTierOnly = true
	if _, err := chats.Save(ctx, *got); err != nil {
		t.Fatal(err)
	}
	got, err = chats.Find(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if !got.DefaultTopTierOnly {
		t.Fatal("expected DefaultTopTierOnly = true after saving it as true")
	}

	got.DefaultTopTierOnly = false
	if _, err := chats.Save(ctx, *got); err != nil {
		t.Fatal(err)
	}
	got, err = chats.Find(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultTopTierOnly {
		t.Fatal("expected DefaultTopTierOnly = false after toggling it back off")
	}
}

func TestChatRepository_DefaultSwitchesAndRoundTrip(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	chatID := common.ChatID{Value: -995}

	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	for _, kind := range common.ChatNotificationKinds {
		on, err := chats.NotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(kind))
		if err != nil {
			t.Fatal(err)
		}
		want := kind == common.ChatPlayerYear || kind == common.ChatVisualCards || kind == common.ChatPollMedia
		if on != want {
			t.Fatalf("%s default is %t, want %t", kind, on, want)
		}
	}

	if err := chats.SetNotifyEnabled(ctx, common.ScopeChat, chatID.Value, string(common.ChatNotifyStreams), true); err != nil {
		t.Fatal(err)
	}
	prefs, err := chats.NotifySettings(ctx, common.ScopeChat, chatID.Value)
	if err != nil {
		t.Fatal(err)
	}
	if !prefs[string(common.ChatNotifyStreams)] {
		t.Fatal("expected the chat's choice to survive the round trip")
	}
	if prefs[string(common.ChatNotifyDigests)] {
		t.Fatal("turning one switch on turned another on as well")
	}

	// An operator chat id never has to exist anywhere else: the alert
	// contacts come from configuration, not from a row the bot wrote.
	if err := chats.SetNotifyEnabled(ctx, common.ScopeOperator, 424242, string(common.AdminAlertHostPressure), true); err != nil {
		t.Fatal(err)
	}
	on, err := chats.NotifyEnabled(ctx, common.ScopeOperator, 424242, string(common.AdminAlertHostPressure))
	if err != nil || !on {
		t.Fatalf("operator switch = %v, %v; want it stored", on, err)
	}
	// Scopes don't leak into one another.
	if on, _ := chats.NotifyEnabled(ctx, common.ScopeChat, 424242, string(common.AdminAlertHostPressure)); on {
		t.Fatal("an operator switch answered for a chat with the same id")
	}
}

// A chat with no explicit broadcast language follows its UI language; an
// explicit one survives the round trip and overrides it.
func TestChatRepository_StreamLanguageRoundTrips(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	chatID := common.ChatID{Value: -890}

	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	got, err := chats.Find(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if got.StreamLanguage != "" || got.StreamLocale() != common.LocaleRU {
		t.Fatalf("expected an unset StreamLanguage following the chat's RU locale, got %q", got.StreamLanguage)
	}

	got.StreamLanguage = common.LocaleEN
	if _, err := chats.Save(ctx, *got); err != nil {
		t.Fatal(err)
	}
	got, err = chats.Find(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if got.StreamLocale() != common.LocaleEN {
		t.Fatalf("StreamLocale() = %q, want EN after saving it", got.StreamLocale())
	}
}

// The retention sweep deletes from the approvals table by name, so a
// rename that misses this query leaves the sweep failing on every run —
// with nothing but a log line to say so. This exercises the real delete
// against the real schema.
func TestRetentionRepository_SweepsResolvedApprovals(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	approvals := pg.NewPendingApprovalRepository(pool)
	retention := pg.NewRetentionRepository(pool)

	chatID := common.ChatID{Value: -7171}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	userID := common.UserID{Value: 7171}
	if err := chats.RecordManaged(ctx, chatID, userID); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "E", ExternalID: "ev-retention", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	requestID := common.NewRequestID()
	if err := approvals.Create(ctx, chat.PendingApproval{
		ID: requestID, Kind: chat.ApprovalUnsubscribe, ChatID: chatID, EventID: &event.ID,
		RequestedBy: userID, CreatedAt: now.Add(-48 * time.Hour), ExpiresAt: now.Add(-24 * time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	// Unresolved requests are never swept, however old.
	if deleted, err := retention.DeleteResolvedUnsubscribesBefore(ctx, now); err != nil || deleted != 0 {
		t.Fatalf("DeleteResolvedUnsubscribesBefore = %d, %v; want nothing deleted while unresolved", deleted, err)
	}
	if _, err := approvals.Resolve(ctx, requestID, now.Add(-30*time.Hour)); err != nil {
		t.Fatal(err)
	}
	deleted, err := retention.DeleteResolvedUnsubscribesBefore(ctx, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("DeleteResolvedUnsubscribesBefore = %d, want the resolved request gone", deleted)
	}
}

// Partition maintenance must never queue for a lock. In PostgreSQL a
// pending ACCESS EXCLUSIVE request blocks every reader that arrives after
// it, so a sweep that waits (behind a backup's pg_dump, say) takes the
// whole application down with it — which is exactly what happened in
// production before this bound existed.
func TestRetentionRepository_PartitionDropGivesUpRatherThanQueueingForALock(t *testing.T) {
	pool, ctx := newTestPool(t)
	retention := pg.NewRetentionRepository(pool)
	day := time.Now().UTC().AddDate(0, 0, -30)

	if err := retention.EnsureOutboxPartition(ctx, day); err != nil {
		t.Fatal(err)
	}

	// Hold a reader's lock on the partition, the way a dump would.
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, "SELECT count(*) FROM outbox_event_"+day.Format("20060102")); err != nil {
		t.Fatal(err)
	}
	if _, err := holder.Exec(ctx, "LOCK TABLE outbox_event_"+day.Format("20060102")+" IN ACCESS SHARE MODE"); err != nil {
		t.Fatal(err)
	}

	started := time.Now()
	dropped, err := retention.DropOutboxPartitionIfEmpty(ctx, day)
	elapsed := time.Since(started)

	if err != nil {
		t.Fatalf("a contended drop must be a quiet no-op, got %v", err)
	}
	if dropped {
		t.Fatal("expected the drop to be skipped while the table is locked")
	}
	if elapsed > 10*time.Second {
		t.Fatalf("the drop waited %s; it must give up after about %s", elapsed, "2s")
	}

	// Once the reader is gone, the same call succeeds.
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	dropped, err = retention.DropOutboxPartitionIfEmpty(ctx, day)
	if err != nil || !dropped {
		t.Fatalf("expected the drop to succeed once uncontended, got %v, %v", dropped, err)
	}
}

func TestOutboxPartitionDropPreservesConcurrentInsert(t *testing.T) {
	pool, ctx := newTestPool(t)
	retention := pg.NewRetentionRepository(pool)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, -31)
	if err := retention.EnsureOutboxPartition(ctx, day); err != nil {
		t.Fatal(err)
	}
	writer, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = writer.Rollback(ctx) }()
	id := uuid.New()
	if _, err := writer.Exec(ctx, `INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at)
		VALUES ($1,'TEST','1','test','{}',$2)`, id, day); err != nil {
		t.Fatal(err)
	}

	dropCtx, cancel := context.WithTimeout(ctx, time.Second)
	defer cancel()
	dropped, err := retention.DropOutboxPartitionIfEmpty(dropCtx, day)
	if err != nil || dropped {
		t.Fatalf("drop during concurrent insert: dropped=%v, error=%v", dropped, err)
	}
	if err := writer.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	dropped, err = retention.DropOutboxPartitionIfEmpty(ctx, day)
	if err != nil || dropped {
		t.Fatalf("drop after concurrent insert: dropped=%v, error=%v", dropped, err)
	}
	var exists bool
	if err := pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM outbox_event WHERE id=$1 AND occurred_at=$2)`, id, day).Scan(&exists); err != nil || !exists {
		t.Fatalf("concurrent event exists=%v, error=%v", exists, err)
	}
}

// The tournament nominations depend on numbers no aggregate can produce:
// who went against the chat's majority, who was the only one right, how
// long a correct run lasted, and who voted in every match. All four
// come out of one query, so all four are checked against one real dataset.
func TestScoringRepository_EventSpecialsCountsCrowdRelativeAchievements(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	chatID := common.ChatID{Value: -4242}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Major", ExternalID: "ev-specials", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	options := make([]prediction.Option, 0)
	for i, sc := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: sc})
	}
	// Index 0 is 2:0 (first team wins), the last option is 0:2 (second
	// team wins) — the two sides of the poll.
	firstWins, secondWins := 0, len(options)-1

	crowd := common.UserID{Value: 501}
	rebel := common.UserID{Value: 502}
	quiet := common.UserID{Value: 503}

	started := time.Now().UTC().Add(-72 * time.Hour)
	// Three matches: the crowd is right on the first, the rebel alone on
	// the second and third, having gone against the majority both times.
	type plan struct {
		crowdPick, rebelPick, quietPick int
		correct                         []common.UserID
	}
	plans := []plan{
		{crowdPick: firstWins, rebelPick: secondWins, quietPick: firstWins, correct: []common.UserID{crowd, quiet}},
		{crowdPick: firstWins, rebelPick: secondWins, quietPick: firstWins, correct: []common.UserID{rebel}},
		{crowdPick: firstWins, rebelPick: secondWins, quietPick: firstWins, correct: []common.UserID{rebel}},
	}
	for i, p := range plans {
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: fmt.Sprintf("m-spec-%d", i),
			Status: competition.MatchFinished, Format: format,
		}
		playedAt := started.Add(time.Duration(i) * time.Hour)
		match.ActualStartedAt = &playedAt
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		poll := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, Options: options, Status: prediction.PollClosed, ClosesAt: started}
		saved, err := predictions.SavePoll(ctx, poll)
		if err != nil {
			t.Fatal(err)
		}
		for user, pick := range map[common.UserID]int{crowd: p.crowdPick, rebel: p.rebelPick, quiet: p.quietPick} {
			name := fmt.Sprintf("user-%d", user.Value)
			if err := predictions.SaveVote(ctx, prediction.Vote{
				PollID: saved.ID, UserID: user, OptionIndex: pick, DisplayName: name, VotedAt: started,
			}); err != nil {
				t.Fatal(err)
			}
		}
		var awards []scoring.Award
		for _, user := range p.correct {
			awards = append(awards, scoring.Award{
				PollID: saved.ID, UserID: user,
				Points: 1, Kind: scoring.AwardOutcome, AwardedAt: started,
			})
		}
		if err := scoringRepo.ReplaceAwards(ctx, saved.ID, awards); err != nil {
			t.Fatal(err)
		}
	}

	// A fourth match nobody but one person voted on: being "the only one
	// right" there means being the only one there, which isn't a
	// nomination.
	soloMatch := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "m-spec-solo",
		Status: competition.MatchFinished, Format: format,
	}
	soloPlayedAt := started.Add(4 * time.Hour)
	soloMatch.ActualStartedAt = &soloPlayedAt
	if _, err := catalog.SaveMatch(ctx, soloMatch); err != nil {
		t.Fatal(err)
	}
	soloPoll, err := predictions.SavePoll(ctx, prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, MatchID: soloMatch.ID, Options: options,
		Status: prediction.PollClosed, ClosesAt: started,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := predictions.SaveVote(ctx, prediction.Vote{
		PollID: soloPoll.ID, UserID: quiet, OptionIndex: firstWins, DisplayName: "user-503", VotedAt: started,
	}); err != nil {
		t.Fatal(err)
	}
	if err := scoringRepo.ReplaceAwards(ctx, soloPoll.ID, []scoring.Award{{
		PollID: soloPoll.ID, UserID: quiet,
		Points: 1, Kind: scoring.AwardOutcome, AwardedAt: started,
	}}); err != nil {
		t.Fatal(err)
	}

	specials, err := scoringRepo.EventSpecials(ctx, chatID, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	byUserOf := func(s scoring.EventSpecials, id int64) scoring.EventUserSpecials {
		for _, u := range s.Users {
			if u.UserID.Value == id {
				return u
			}
		}
		return scoring.EventUserSpecials{}
	}
	if specials.TotalPolls != 4 {
		t.Fatalf("TotalPolls = %d, want 4", specials.TotalPolls)
	}
	if solo := byUserOf(specials, quiet.Value); solo.LoneCorrect != 0 {
		t.Fatalf("a poll with a single voter must not produce a lone-correct award, got %+v", solo)
	}
	byUser := map[int64]scoring.EventUserSpecials{}
	for _, u := range specials.Users {
		byUser[u.UserID.Value] = u
	}
	got := byUser[rebel.Value]
	if got.ContrarianWins != 2 {
		t.Fatalf("rebel ContrarianWins = %d, want 2 (right twice against the majority)", got.ContrarianWins)
	}
	if got.LoneCorrect != 2 {
		t.Fatalf("rebel LoneCorrect = %d, want 2 (the only one right both times)", got.LoneCorrect)
	}
	if got.LongestStreak != 2 {
		t.Fatalf("rebel LongestStreak = %d, want 2 (matches two and three)", got.LongestStreak)
	}
	if got.VotedPolls != 3 {
		t.Fatalf("rebel VotedPolls = %d, want 3", got.VotedPolls)
	}
	// The crowd was right only when it was the majority, which earns
	// nothing crowd-relative.
	if c := byUser[crowd.Value]; c.ContrarianWins != 0 || c.LoneCorrect != 0 || c.LongestStreak != 1 {
		t.Fatalf("crowd specials = %+v, want no contrarian credit and a streak of one", c)
	}
}

// The in-flight Apify run has to survive a restart — that persistence is
// the whole reason a timed-out fetch no longer pays for a second run.
func TestEnrichmentRepository_ProviderRunRoundTripsAndClears(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewEnrichmentRepository(pool)

	if got, err := repo.Run(ctx, enrichment.SourceHLTV, "hltv"); err != nil || got != nil {
		t.Fatalf("expected no run before one is saved, got %+v, err %v", got, err)
	}

	period := time.Date(2026, 9, 14, 0, 0, 0, 0, time.UTC)
	started := period.Add(23 * time.Hour)
	run := enrichment.ProviderRun{
		Provider: enrichment.SourceHLTV, Key: "hltv", RunID: "abc123",
		Status: "RUNNING", Attempts: 1, PeriodStart: period, StartedAt: started,
	}
	if err := repo.SaveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	got, err := repo.Run(ctx, enrichment.SourceHLTV, "hltv")
	if err != nil || got == nil {
		t.Fatalf("expected the run back, got %+v, err %v", got, err)
	}
	if got.RunID != "abc123" || got.Attempts != 1 || !got.PeriodStart.Equal(period) || !got.StartedAt.Equal(started) {
		t.Fatalf("round-tripped run = %+v, want %+v", *got, run)
	}

	// The other ranking mode of the same actor is tracked separately.
	if other, err := repo.Run(ctx, enrichment.SourceValveVRS, "valve"); err != nil || other != nil {
		t.Fatalf("expected (provider, key) to be independent, got %+v, err %v", other, err)
	}

	run.Attempts = 2
	run.RunID = "def456"
	if err := repo.SaveRun(ctx, run); err != nil {
		t.Fatal(err)
	}
	if got, _ := repo.Run(ctx, enrichment.SourceHLTV, "hltv"); got.RunID != "def456" || got.Attempts != 2 {
		t.Fatalf("expected the second save to replace the first, got %+v", *got)
	}

	if err := repo.ClearRun(ctx, enrichment.SourceHLTV, "hltv"); err != nil {
		t.Fatal(err)
	}
	if got, err := repo.Run(ctx, enrichment.SourceHLTV, "hltv"); err != nil || got != nil {
		t.Fatalf("expected the run to be gone after ClearRun, got %+v, err %v", got, err)
	}
}

// TestOutbox_PendingPublishedAndBackoff verifies the enqueue -> pending ->
// published lifecycle, and that Failed schedules a future retry (so a
// second Pending call right after a failure doesn't return the same
// message again).
func TestOutbox_PendingPublishedAndBackoff(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)

	id, err := outbox.Enqueue(ctx, "MATCH_POLL", "poll-1", "telegram.match-result", `{"a":1}`)
	if err != nil {
		t.Fatal(err)
	}

	pending, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != id {
		t.Fatalf("expected the enqueued message to be pending, got %+v", pending)
	}
	occurredAt := pending[0].OccurredAt

	if err := outbox.Failed(ctx, id, occurredAt, "prefix\x00"+strings.Repeat("ё", 2001)); err != nil {
		t.Fatal(err)
	}
	var savedError string
	if err := pool.QueryRow(ctx, "SELECT last_error FROM outbox_event WHERE id=$1", id).Scan(&savedError); err != nil {
		t.Fatal(err)
	}
	if len(savedError) != 3999 || !strings.HasPrefix(savedError, "prefix�") {
		t.Fatalf("want bounded UTF-8 error with NUL replaced, got %d bytes", len(savedError))
	}
	pendingAfterFailure, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pendingAfterFailure) != 0 {
		t.Fatalf("expected the failed message to be backed off (not immediately pending again), got %+v", pendingAfterFailure)
	}

	if err := outbox.Discard(ctx, id, occurredAt, "superseded during delivery"); err != nil {
		t.Fatal(err)
	}
	if err := outbox.Failed(ctx, id, occurredAt, "stale failure"); err != nil {
		t.Fatal(err)
	}
	var attempts int
	var reason string
	if err := pool.QueryRow(ctx, "SELECT attempts, last_error FROM outbox_event WHERE id=$1", id).Scan(&attempts, &reason); err != nil {
		t.Fatal(err)
	}
	if attempts != 1 || reason != "superseded during delivery" {
		t.Fatalf("late failure changed discarded message: attempts=%d reason=%q", attempts, reason)
	}

	if err := outbox.Published(ctx, id, occurredAt); err != nil {
		t.Fatal(err)
	}
	if err := outbox.Discard(ctx, id, occurredAt, "late discard"); err != nil {
		t.Fatal(err)
	}
	var delivered bool
	if err := pool.QueryRow(ctx, `
		SELECT published_at IS NOT NULL AND discarded_at IS NULL AND last_error IS NULL
		FROM outbox_event WHERE id=$1`, id).Scan(&delivered); err != nil || !delivered {
		t.Fatalf("confirmed delivery must supersede discard: delivered=%v err=%v", delivered, err)
	}
}

// A message that keeps failing must stop being returned by Pending once it
// hits common.OutboxMaxAttempts — the cutoff app.OutboxDispatcher relies on
// to know when to stop treating a failure as "will retry" and start
// treating it as "gave up for good" (see its exhausted-metric logic).
func TestOutbox_StopsBeingPendingOnceItHitsMaxAttempts(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)

	id, err := outbox.Enqueue(ctx, "MATCH_POLL", "poll-2", "telegram.match-result", `{"a":1}`)
	if err != nil {
		t.Fatal(err)
	}
	initialPending, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var occurredAt time.Time
	for _, m := range initialPending {
		if m.ID == id {
			occurredAt = m.OccurredAt
		}
	}
	for range common.OutboxMaxAttempts {
		if err := outbox.Failed(ctx, id, occurredAt, "still unavailable"); err != nil {
			t.Fatal(err)
		}
	}

	pending, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range pending {
		if m.ID == id {
			t.Fatalf("message hit %d attempts but is still pending: %+v", common.OutboxMaxAttempts, m)
		}
	}
}

// TestOutboxPartitions_EnsureCreatesAndDropOnlyRemovesWhenEmpty covers
func TestOutboxPartitionRecoversRowsFromDefault(t *testing.T) {
	pool, ctx := newTestPool(t)
	day := time.Now().UTC().Truncate(24*time.Hour).AddDate(0, 0, 400)
	id := uuid.New()
	if _, err := pool.Exec(ctx, `INSERT INTO outbox_event(id,aggregate_type,aggregate_id,event_type,payload,occurred_at,attempts,last_error)
		VALUES ($1,'TEST','1','test','{}',$2,3,'retry')`, id, day); err != nil {
		t.Fatal(err)
	}
	retention := pg.NewRetentionRepository(pool)
	if err := retention.EnsureOutboxPartition(ctx, day); err != nil {
		t.Fatal(err)
	}
	if err := retention.EnsureOutboxPartition(ctx, day); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		cutoff time.Time
		want   bool
	}{{day, false}, {day.AddDate(0, 0, 1), true}} {
		days, err := retention.ListOutboxPartitionDaysBefore(ctx, tc.cutoff)
		if err != nil {
			t.Fatal(err)
		}
		found := false
		for _, candidate := range days {
			found = found || candidate.Equal(day)
		}
		if found != tc.want {
			t.Fatalf("recovered partition discovery before %v = %v, want %v", tc.cutoff, found, tc.want)
		}
	}
	var table, reason string
	var attempts int
	if err := pool.QueryRow(ctx, `SELECT tableoid::regclass::text,attempts,last_error FROM outbox_event WHERE id=$1 AND occurred_at=$2`, id, day).Scan(&table, &attempts, &reason); err != nil {
		t.Fatal(err)
	}
	if table != "outbox_event_"+day.Format("20060102") || attempts != 3 || reason != "retry" {
		t.Fatalf("recovered row: table=%s attempts=%d reason=%q", table, attempts, reason)
	}
}

// migration 0031's whole point: EnsureOutboxPartition must make a day's
// partition available for inserts, and DropOutboxPartitionIfEmpty must
// refuse to remove one still holding a row — only an empty one, or a day
// with no partition at all, goes.
func TestOutboxPartitions_EnsureCreatesAndDropOnlyRemovesWhenEmpty(t *testing.T) {
	pool, ctx := newTestPool(t)
	retention := pg.NewRetentionRepository(pool)
	outbox := pg.NewOutbox(pool)

	today := time.Now().UTC().Truncate(24 * time.Hour)

	id, err := outbox.Enqueue(ctx, "chat", "-1", "telegram.match-result", "{}")
	if err != nil {
		t.Fatal(err)
	}
	pending, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var occurredAt time.Time
	for _, m := range pending {
		if m.ID == id {
			occurredAt = m.OccurredAt
		}
	}
	if occurredAt.IsZero() {
		t.Fatal("enqueued message must come back from Pending")
	}

	// Today's partition already exists (migration 0031 creates it) and
	// holds the row just enqueued — it must not be dropped.
	dropped, err := retention.DropOutboxPartitionIfEmpty(ctx, today)
	if err != nil {
		t.Fatal(err)
	}
	if dropped {
		t.Fatal("a partition holding a row must never be dropped")
	}

	// A day with no partition at all is a safe no-op, not an error.
	farFuture := today.AddDate(0, 0, 365)
	dropped, err = retention.DropOutboxPartitionIfEmpty(ctx, farFuture)
	if err != nil {
		t.Fatal(err)
	}
	if dropped {
		t.Fatal("a nonexistent partition must never report as dropped")
	}

	// Ensure creates it; with nothing routed into it, it must then drop.
	if err := retention.EnsureOutboxPartition(ctx, farFuture); err != nil {
		t.Fatal(err)
	}
	dropped, err = retention.DropOutboxPartitionIfEmpty(ctx, farFuture)
	if err != nil {
		t.Fatal(err)
	}
	if !dropped {
		t.Fatal("an empty partition with no rows must be dropped")
	}
}

// TestCompetitionRepository_FindMatchesBatchFetchesStageAndBothTeams covers
// the join-based FindMatches/FindUnstartedMatches path directly (the main
// end-to-end test above only ever fetches a single match via FindMatch):
// multiple matches for one event, one of them with a stage set, must all
// come back fully hydrated (teams + stage) in one shot.
func TestCompetitionRepository_FindMatchesBatchFetchesStageAndBothTeams(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)

	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "E", ExternalID: "e1", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	firstTeam := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "t1"}
	secondTeam := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "t2"}
	stage := "Final"
	future := time.Now().Add(time.Hour).UTC()

	streams := []competition.Stream{
		{Language: "ru", URL: "https://www.twitch.tv/betboom_cs_ru3"},
		{Language: "en", URL: "https://kick.com/cct_cs2", Main: true, Official: true},
	}
	notStarted := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "m1", Status: competition.MatchNotStarted,
		Format: format, FirstTeam: &firstTeam, SecondTeam: &secondTeam, Stage: &stage, ScheduledAt: &future,
		Streams: streams,
	}
	if _, err := catalog.SaveMatch(ctx, notStarted); err != nil {
		t.Fatal(err)
	}
	finished := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "m2", Status: competition.MatchFinished, Format: format,
	}
	if _, err := catalog.SaveMatch(ctx, finished); err != nil {
		t.Fatal(err)
	}

	all, err := catalog.FindMatches(ctx, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("expected 2 matches for the event, got %d", len(all))
	}

	byIDs, err := catalog.FindMatchesByIDs(ctx, []common.MatchID{notStarted.ID, common.NewMatchID(), notStarted.ID})
	if err != nil || len(byIDs) != 1 || byIDs[0].ID != notStarted.ID {
		t.Fatalf("batch lookup returned %+v, %v", byIDs, err)
	}

	unstarted, err := catalog.FindUnstartedMatches(ctx, event.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(unstarted) != 1 || unstarted[0].ID != notStarted.ID {
		t.Fatalf("expected exactly the NOT_STARTED match, got %+v", unstarted)
	}
	got := unstarted[0]
	if got.FirstTeam == nil || got.FirstTeam.Name != "Spirit" || got.SecondTeam == nil || got.SecondTeam.Name != "NAVI" {
		t.Fatalf("expected both teams hydrated, got first=%+v second=%+v", got.FirstTeam, got.SecondTeam)
	}
	if got.Stage == nil || *got.Stage != "Final" {
		t.Fatalf("expected stage hydrated, got %v", got.Stage)
	}
	if stream, ok := got.StreamFor(common.LocaleEN); !ok || stream.URL != "https://kick.com/cct_cs2" {
		t.Fatalf("expected streams round-tripped through the jsonb column, StreamFor(EN) = %q, %v", stream.URL, ok)
	}

	t.Run("detail batch failure rolls back the snapshot", func(t *testing.T) {
		broken := notStarted
		broken.Status = competition.MatchFinished
		broken.Score = &competition.MatchScore{First: 2}
		broken.Streams = nil
		broken.SecondTeam = broken.FirstTeam
		if _, err := catalog.SaveMatch(ctx, broken); err == nil {
			t.Fatal("duplicate team must fail the detail batch")
		}
		stored, err := catalog.FindMatch(ctx, notStarted.ID)
		if err != nil || stored == nil {
			t.Fatalf("read match after rollback: match=%+v err=%v", stored, err)
		}
		if stored.Status != got.Status || stored.Score != nil || !slices.Equal(stored.Streams, got.Streams) ||
			stored.SecondTeam == nil || stored.SecondTeam.ID != got.SecondTeam.ID {
			t.Fatalf("failed batch changed the persisted snapshot: %+v", stored)
		}
	})

	t.Run("team-only change increments the snapshot version", func(t *testing.T) {
		var before, after int64
		if err := pool.QueryRow(ctx, "SELECT version FROM esport_match WHERE id=$1", notStarted.ID.Value).Scan(&before); err != nil {
			t.Fatal(err)
		}
		reversed := notStarted
		reversed.FirstTeam, reversed.SecondTeam = reversed.SecondTeam, reversed.FirstTeam
		if _, err := catalog.SaveMatch(ctx, reversed); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, "SELECT version FROM esport_match WHERE id=$1", notStarted.ID.Value).Scan(&after); err != nil {
			t.Fatal(err)
		}
		if after != before+1 {
			t.Fatalf("team change version = %d, want %d", after, before+1)
		}
	})
}

// TestCompetitionRepository_FindEventsBatchFetchesAndPreservesTier covers
// FindEvents (the N+1-avoidance batch lookup backing the Telegram
// subscribed-events/event-stats menus) and the tier column round trip:
// SaveEvent persists it, FindEvents/FindEvent read it back, and an unknown
// tier stays NULL rather than the empty string being stored literally.
func TestCompetitionRepository_FindEventsBatchFetchesAndPreservesTier(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)

	major := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Major", ExternalID: "e1", Status: competition.EventUpcoming, Provider: "PANDASCORE", Tier: competition.TierS}
	minor := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Minor", ExternalID: "e2", Status: competition.EventUpcoming, Provider: "PANDASCORE", Tier: competition.TierC}
	unranked := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Pickup Cup", ExternalID: "e3", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	for _, e := range []competition.Event{major, minor, unranked} {
		if _, err := catalog.SaveEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	got, err := catalog.FindEvents(ctx, []common.EventID{major.ID, minor.ID, unranked.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 events, got %d: %+v", len(got), got)
	}
	byID := map[common.EventID]competition.Event{}
	for _, e := range got {
		byID[e.ID] = e
	}
	if byID[major.ID].Tier != competition.TierS {
		t.Fatalf("major tier = %q, want %q", byID[major.ID].Tier, competition.TierS)
	}
	if byID[minor.ID].Tier != competition.TierC {
		t.Fatalf("minor tier = %q, want %q", byID[minor.ID].Tier, competition.TierC)
	}
	if byID[unranked.ID].Tier != competition.TierUnknown {
		t.Fatalf("unranked tier = %q, want empty/unknown", byID[unranked.ID].Tier)
	}

	empty, err := catalog.FindEvents(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("FindEvents(nil) = %+v, %v, want empty/nil", empty, err)
	}
}

// TestCompetitionRepository_FindUnstartedMatchesForEventsBatchesAcrossEvents
// covers the batch lookup backing the Telegram "upcoming" menu: matches
// from two different events must both come back from a single call, and a
// FINISHED match must still be excluded.
func TestCompetitionRepository_FindUnstartedMatchesForEventsBatchesAcrossEvents(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)

	eventA := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "A", ExternalID: "ea", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	eventB := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "B", ExternalID: "eb", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	for _, e := range []competition.Event{eventA, eventB} {
		if _, err := catalog.SaveEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	matchA := competition.Match{ID: common.NewMatchID(), EventID: eventA.ID, ExternalID: "ma", Status: competition.MatchNotStarted, Format: format}
	matchB := competition.Match{ID: common.NewMatchID(), EventID: eventB.ID, ExternalID: "mb", Status: competition.MatchNotStarted, Format: format}
	finishedInA := competition.Match{ID: common.NewMatchID(), EventID: eventA.ID, ExternalID: "mc", Status: competition.MatchFinished, Format: format}
	for _, m := range []competition.Match{matchA, matchB, finishedInA} {
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	got, err := catalog.FindUnstartedMatchesForEvents(ctx, []common.EventID{eventA.ID, eventB.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("expected 2 not-started matches across both events, got %d: %+v", len(got), got)
	}
	ids := map[common.MatchID]bool{}
	for _, m := range got {
		ids[m.ID] = true
	}
	if !ids[matchA.ID] || !ids[matchB.ID] {
		t.Fatalf("expected matchA and matchB, got %+v", got)
	}

	empty, err := catalog.FindUnstartedMatchesForEvents(ctx, nil)
	if err != nil || len(empty) != 0 {
		t.Fatalf("FindUnstartedMatchesForEvents(nil) = %+v, %v, want empty/nil", empty, err)
	}
}

// A match doesn't stop existing when it kicks off. Between the poll
// closing and the result landing it is the most interesting thing on the
// schedule, and the screen that lists what is on has to keep showing it —
// while the poll pipeline, which reads the narrower set, must not start
// offering votes on a match already in play.
func TestCompetitionRepository_PlayableMatchesKeepTheOnesInPlay(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)

	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Live",
		ExternalID: "e-live", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	soon := time.Now().UTC().Add(time.Hour)
	started := time.Now().UTC().Add(-time.Hour)
	upcoming := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "m-soon",
		Status: competition.MatchNotStarted, Format: format, ScheduledAt: &soon}
	running := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "m-running",
		Status: competition.MatchRunning, Format: format, ScheduledAt: &started, ActualStartedAt: &started}
	finished := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "m-done",
		Status: competition.MatchFinished, Format: format, ScheduledAt: &started, ActualStartedAt: &started}
	rescheduled := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "m-rescheduled",
		Status: competition.MatchPostponed, Format: format, ScheduledAt: &soon}
	undated := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "m-undated",
		Status: competition.MatchPostponed, Format: format}
	for _, m := range []competition.Match{upcoming, running, finished, rescheduled, undated} {
		if _, err := catalog.SaveMatch(ctx, m); err != nil {
			t.Fatal(err)
		}
	}

	playable, err := catalog.FindPlayableMatchesForEvents(ctx, []common.EventID{event.ID})
	if err != nil {
		t.Fatal(err)
	}
	seen := map[common.MatchID]bool{}
	for _, m := range playable {
		seen[m.ID] = true
	}
	if !seen[upcoming.ID] || !seen[running.ID] || !seen[rescheduled.ID] || seen[undated.ID] {
		t.Fatalf("expected upcoming, running and rescheduled matches, got %+v", playable)
	}
	if seen[finished.ID] {
		t.Fatal("a finished match is history, not something still on")
	}

	// The poll pipeline's own view stays exactly as narrow as it was.
	unstarted, err := catalog.FindUnstartedMatchesForEvents(ctx, []common.EventID{event.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(unstarted) != 1 || unstarted[0].ID != upcoming.ID {
		t.Fatalf("polls would now be offered on a match in play: %+v", unstarted)
	}
}

func TestPredictionRepository_PollsForMatchBatchFetchesOptionsPerPoll(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)

	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "E", ExternalID: "e1", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	bo3, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	bo5, _ := competition.NewSeriesFormat(competition.BestOf, 5)
	now := time.Now().UTC()

	match := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: "batch-match", Status: competition.MatchNotStarted, Format: bo3}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	makePoll := func(chatID common.ChatID, externalID string, format competition.SeriesFormat) prediction.Poll {
		if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
			t.Fatal(err)
		}
		var options []prediction.Option
		for i, s := range format.PossibleScores() {
			options = append(options, prediction.Option{Index: i, Score: s})
		}
		poll := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, Options: options, Status: prediction.PollOpen, ClosesAt: now, TelegramPollID: &externalID}
		if _, err := predictions.SavePoll(ctx, poll); err != nil {
			t.Fatal(err)
		}
		return poll
	}

	poll1 := makePoll(common.ChatID{Value: -999}, "m1", bo3) // 4 options
	poll2 := makePoll(common.ChatID{Value: -997}, "m2", bo5) // 6 options

	ids, err := predictions.OpenPollIDsDue(ctx, now.Add(time.Second))
	if err != nil || len(ids) != 2 || !slices.Contains(ids, poll1.ID) || !slices.Contains(ids, poll2.ID) {
		t.Fatalf("due poll IDs = %v, error %v", ids, err)
	}

	due, err := predictions.PollsAwaitingReminder(ctx, now.Add(-time.Second), now.Add(time.Second), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 2 {
		t.Fatalf("expected 2 due polls, got %d", len(due))
	}

	polls, err := predictions.PollsForMatch(ctx, match.ID)
	if err != nil || len(polls) != 2 {
		t.Fatalf("match polls = %v (error %v)", polls, err)
	}

	byID := map[string][]prediction.Option{}
	for _, p := range polls {
		byID[p.ID.Value.String()] = p.Options
	}
	if len(byID[poll1.ID.Value.String()]) != 4 {
		t.Fatalf("poll1 (BO3) expected 4 options, got %d", len(byID[poll1.ID.Value.String()]))
	}
	if len(byID[poll2.ID.Value.String()]) != 6 {
		t.Fatalf("poll2 (BO5) expected 6 options, got %d", len(byID[poll2.ID.Value.String()]))
	}
	candidate := due[0]
	beforeClose := candidate.ClosesAt.Add(-time.Second)
	claimed, err := predictions.ClaimReminder(ctx, candidate.ID, candidate.ClosesAt.Add(time.Hour), beforeClose)
	if err != nil || claimed {
		t.Fatalf("changed deadline: claimed=%v, error=%v", claimed, err)
	}
	claimed, err = predictions.ClaimReminder(ctx, candidate.ID, candidate.ClosesAt, candidate.ClosesAt)
	if err != nil || claimed {
		t.Fatalf("expired poll: claimed=%v, error=%v", claimed, err)
	}
	claimed, err = predictions.ClaimReminder(ctx, candidate.ID, candidate.ClosesAt, beforeClose)
	if err != nil || !claimed {
		t.Fatalf("eligible poll: claimed=%v, error=%v", claimed, err)
	}
	claimed, err = predictions.ClaimReminder(ctx, candidate.ID, candidate.ClosesAt, beforeClose)
	if err != nil || claimed {
		t.Fatalf("already claimed: claimed=%v, error=%v", claimed, err)
	}
}

func TestPollIDsForRescheduleSelectsOnlyEligiblePolls(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	next := now.Add(3 * time.Hour)
	if _, err := pool.Exec(ctx, `
		INSERT INTO telegram_chat(id,locale,timezone,title)
		SELECT -1000-n,'EN','UTC','Schedule fixture' FROM generate_series(1,6) n
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,telegram_message_id,status,closes_at,bot_managed_deadline)
		VALUES
		('00000000-0000-0000-0000-000000000001',-1001,$1,NULL,NULL,'OPEN',$2::timestamptz - interval '1 hour',false),
		('00000000-0000-0000-0000-000000000002',-1002,$1,'managed',NULL,'OPEN',$2::timestamptz + interval '1 hour',true),
		('00000000-0000-0000-0000-000000000003',-1003,$1,NULL,500,'OPEN',$2::timestamptz + interval '1 hour',false),
		('00000000-0000-0000-0000-000000000004',-1004,$1,NULL,501,'OPEN',$2,true),
		('00000000-0000-0000-0000-000000000005',-1005,$1,NULL,NULL,'OPEN',$3,false),
		('00000000-0000-0000-0000-000000000006',-1006,$1,NULL,NULL,'CLOSED',$2,false)
	`, match.ID.Value, now, next); err != nil {
		t.Fatal(err)
	}
	ids, err := pg.NewPredictionRepository(pool).PollIDsForReschedule(ctx, match.ID, next, now)
	if err != nil || len(ids) != 2 || ids[0].Value.String() != "00000000-0000-0000-0000-000000000001" ||
		ids[1].Value.String() != "00000000-0000-0000-0000-000000000002" {
		t.Fatalf("eligible poll IDs = %v, error %v", ids, err)
	}
}

// TestPredictionRepository_PollTeamAnchorRoundTripsAndIsWriteOnce covers the
// fix for a real, repeated production incident: a poll's FirstTeamID/
// SecondTeamID must survive exactly as saved through every read path
// (FindPoll and the batch PollsForMatch path both), and must never change on
// a later SavePoll (e.g. the one that fills in TelegramMessageID right
// after sending) — the whole point of the anchor is that it stays fixed
// even if the match's own team order drifts afterward.
func TestPredictionRepository_PollTeamAnchorRoundTripsAndIsWriteOnce(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)

	chatID := common.ChatID{Value: -998}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Anchor Cup", ExternalID: "anchor-event", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	g2 := competition.Team{ID: common.NewTeamID(), Name: "G2", ExternalID: "anchor-team-g2"}
	betboom := competition.Team{ID: common.NewTeamID(), Name: "BetBoom Team", ExternalID: "anchor-team-betboom"}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	now := time.Now().UTC()
	match := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "anchor-match", Status: competition.MatchNotStarted,
		Format: format, FirstTeam: &g2, SecondTeam: &betboom,
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}

	anchorTelegramPollID := "anchor-reminder"
	poll := prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, Status: prediction.PollOpen, ClosesAt: now,
		FirstTeamID: g2.ID, SecondTeamID: betboom.ID, TelegramPollID: &anchorTelegramPollID,
		Options: []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2, Second: 0}}},
	}
	saved, err := predictions.SavePoll(ctx, poll)
	if err != nil {
		t.Fatal(err)
	}
	if saved.FirstTeamID != g2.ID || saved.SecondTeamID != betboom.ID {
		t.Fatalf("SavePoll's own return value lost the anchor: %+v", saved)
	}

	found, err := predictions.FindPoll(ctx, poll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if found == nil || found.FirstTeamID != g2.ID || found.SecondTeamID != betboom.ID {
		t.Fatalf("FindPoll did not round-trip the anchor: %+v", found)
	}

	due, err := predictions.PollsForMatch(ctx, match.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0].FirstTeamID != g2.ID || due[0].SecondTeamID != betboom.ID {
		t.Fatalf("PollsForMatch's batch path did not round-trip the anchor: %+v", due)
	}

	// Simulate the real "fill in TelegramMessageID after sending" save —
	// a different team anchor passed here must be silently ignored, not
	// overwrite the original.
	messageID := int64(123)
	other := common.NewTeamID()
	resent := found
	resent.TelegramMessageID = &messageID
	resent.FirstTeamID = other
	if _, err := predictions.SavePoll(ctx, *resent); err != nil {
		t.Fatal(err)
	}
	after, err := predictions.FindPoll(ctx, poll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.FirstTeamID != g2.ID {
		t.Fatalf("a later SavePoll must not overwrite the original anchor, got %+v", after.FirstTeamID)
	}
	if after.TelegramMessageID == nil || *after.TelegramMessageID != messageID {
		t.Fatalf("expected the later save's TelegramMessageID to still take effect, got %+v", after.TelegramMessageID)
	}
}

// The announced broadcast has to survive a round trip through the real
// schema: it is the only thing standing between a retried poll closure and
// the same stream link being posted to a chat twice.
func TestPredictionRepository_AnnouncedStreamRoundTrips(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)

	chatID := common.ChatID{Value: -997}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Stream Cup", ExternalID: "stream-event", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	match := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "stream-match",
		Status: competition.MatchNotStarted, Format: format,
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	poll := prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, Status: prediction.PollOpen,
		ClosesAt: time.Now().UTC(),
		Options:  []prediction.Option{{Index: 0, Score: competition.MatchScore{First: 2, Second: 0}}},
	}
	if _, err := predictions.SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}

	fresh, err := predictions.FindPoll(ctx, poll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if fresh.StreamURL != "" {
		t.Fatalf("a poll starts with no announced broadcast, got %q", fresh.StreamURL)
	}
	const url = "https://twitch.tv/major_ru"
	if err := predictions.MarkPollStreamAnnounced(ctx, poll.ID, url); err != nil {
		t.Fatal(err)
	}
	marked, err := predictions.FindPoll(ctx, poll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if marked.StreamURL != url {
		t.Fatalf("StreamURL = %q, want the announced link", marked.StreamURL)
	}
	// The save that follows a closure must not erase it.
	if _, err := predictions.SavePoll(ctx, *marked); err != nil {
		t.Fatal(err)
	}
	after, err := predictions.FindPoll(ctx, poll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.StreamURL != url {
		t.Fatalf("a later SavePoll dropped the announced link: %q", after.StreamURL)
	}
}

// Auto-subscription lives on the chat's row for one game, so it has to
// survive both a reload and the chat turning other games on and off.
func TestChatRepository_AutoSubscribeIsPerGame(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)

	chatID := common.ChatID{Value: -996}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, chatID, []competition.GameCode{competition.GameCS2, competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetAutoSubscribeGame(ctx, chatID, competition.GameCS2, true); err != nil {
		t.Fatal(err)
	}

	found, err := chats.Find(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if !found.AutoSubscribesTo(competition.GameCS2) || found.AutoSubscribesTo(competition.GameDota2) {
		t.Fatalf("expected CS2 only, got %v", found.AutoSubscribeGames)
	}

	for _, games := range [][]competition.GameCode{
		{competition.GameCS2},
		{competition.GameCS2, competition.GameDota2},
	} {
		if err := chats.SetEnabledGames(ctx, chatID, games); err != nil {
			t.Fatal(err)
		}
		state, err := chats.Find(ctx, chatID)
		if err != nil || state == nil || !state.AutoSubscribesTo(competition.GameCS2) || state.AutoSubscribesTo(competition.GameDota2) {
			t.Fatal("changing the other game reset an existing auto-subscription")
		}
	}

	// A game switched off and back on starts from the default again —
	// re-enabling a game must not silently resurrect a choice made before
	// the chat stopped following it.
	if err := chats.SetEnabledGames(ctx, chatID, []competition.GameCode{competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, chatID, []competition.GameCode{competition.GameCS2, competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	after, err := chats.Find(ctx, chatID)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.AutoSubscribeGames) != 0 {
		t.Fatalf("expected the flag to be back at its default, got %v", after.AutoSubscribeGames)
	}

	if err := chats.SetEnabledGames(ctx, chatID, nil); err != nil {
		t.Fatal(err)
	}
	cleared, err := chats.Find(ctx, chatID)
	if err != nil || cleared == nil || len(cleared.EnabledGames) != 0 || len(cleared.AutoSubscribeGames) != 0 {
		t.Fatal("disabling the last game left subscriptions enabled")
	}
}

func TestRetentionRepository_PrunesOnlyEligibleRows(t *testing.T) {
	pool, ctx := newTestPool(t)
	retention := pg.NewRetentionRepository(pool)
	dedup := pg.NewUpdateDeduplicator(pool)
	outbox := pg.NewOutbox(pool)

	// Two dedup rows: one aged past the cutoff, one fresh.
	if _, err := dedup.Claim(ctx, 1001); err != nil {
		t.Fatal(err)
	}
	if _, err := dedup.Claim(ctx, 1002); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx,
		`UPDATE processed_telegram_update SET processed_at = now() - interval '10 days' WHERE update_id = $1`, 1001); err != nil {
		t.Fatal(err)
	}

	deleted, err := retention.DeleteProcessedUpdatesBefore(ctx, time.Now().Add(-48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 1 {
		t.Fatalf("deleted %d dedup rows, want exactly the aged one", deleted)
	}
	// The fresh one must survive: it still has a retry to suppress.
	claimed, err := dedup.Claim(ctx, 1002)
	if err != nil {
		t.Fatal(err)
	}
	if claimed {
		t.Fatal("the fresh dedup row was deleted — a retried update would now be processed twice")
	}

	// An unpublished outbox row is never eligible, however old.
	if _, err := outbox.Enqueue(ctx, "chat", "-1", "telegram.match-result", "{}"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE outbox_event SET occurred_at = now() - interval '90 days'`); err != nil {
		t.Fatal(err)
	}
	deletedOutbox, err := retention.DeletePublishedOutboxBefore(ctx, time.Now().Add(-14*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if deletedOutbox != 0 {
		t.Fatalf("deleted %d unpublished outbox rows, want 0 — those are still owed to someone", deletedOutbox)
	}

	// Once published and aged, it goes.
	if _, err := pool.Exec(ctx, `UPDATE outbox_event SET published_at = now() - interval '90 days'`); err != nil {
		t.Fatal(err)
	}
	deletedOutbox, err = retention.DeletePublishedOutboxBefore(ctx, time.Now().Add(-14*24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if deletedOutbox != 1 {
		t.Fatalf("deleted %d published outbox rows, want 1", deletedOutbox)
	}
}

// TestRetentionRepository_RowCountCapKeepsOnlyTheNewestRows covers the
// row-count backstop added alongside the TTL sweep: it must keep exactly
// the newest maxRows rows regardless of how young the deleted ones are —
// unlike the TTL delete, age plays no part in which rows survive.
func TestRetentionRepository_RowCountCapKeepsOnlyTheNewestRows(t *testing.T) {
	pool, ctx := newTestPool(t)
	retention := pg.NewRetentionRepository(pool)
	dedup := pg.NewUpdateDeduplicator(pool)
	outbox := pg.NewOutbox(pool)

	// Five dedup rows, all fresh (well within any TTL), with a shared timestamp at the cap.
	for i := int64(1); i <= 5; i++ {
		if _, err := dedup.Claim(ctx, 2000+i); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx,
			`UPDATE processed_telegram_update SET processed_at = date_trunc('day',now()) - ($2 * interval '1 hour') WHERE update_id = $1`,
			2000+i, 5-max(i, 3)); err != nil {
			t.Fatal(err)
		}
	}

	deleted, err := retention.DeleteProcessedUpdatesExceeding(ctx, 3)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 2 {
		t.Fatalf("deleted %d rows, want exactly the 2 oldest beyond the cap of 3", deleted)
	}
	// The 3 newest (2003, 2004, 2005) must survive; the 2 oldest (2001, 2002)
	// must not — re-claiming an id that survived must report "already seen".
	for id, wantClaimed := range map[int64]bool{2001: true, 2002: true, 2003: false, 2004: false, 2005: false} {
		claimed, err := dedup.Claim(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if claimed != wantClaimed {
			t.Fatalf("update %d: claimed=%v, want %v", id, claimed, wantClaimed)
		}
	}

	// maxRows <= 0 is the "keep everything" escape hatch, not "cap at zero".
	if _, err := dedup.Claim(ctx, 3001); err != nil {
		t.Fatal(err)
	}
	deleted, err = retention.DeleteProcessedUpdatesExceeding(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if deleted != 0 {
		t.Fatalf("deleted %d rows with maxRows<=0, want 0 (cap disabled)", deleted)
	}

	// Same behavior for published outbox rows: only unpublished-never-
	// touched and published-beyond-the-cap distinctions matter, not age.
	var ids []uuid.UUID
	for i := 0; i < 4; i++ {
		id, err := outbox.Enqueue(ctx, "chat", fmt.Sprintf("-%d", i+1), "telegram.match-result", "{}")
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
	}
	for i, id := range ids {
		if _, err := pool.Exec(ctx,
			`UPDATE outbox_event SET published_at = date_trunc('day',now()) - ($2 * interval '1 hour') WHERE id = $1`,
			id, len(ids)-max(i, 2)); err != nil {
			t.Fatal(err)
		}
	}
	deletedOutbox, err := retention.DeletePublishedOutboxExceeding(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if deletedOutbox != 2 {
		t.Fatalf("deleted %d published outbox rows, want exactly the 2 oldest beyond the cap of 2", deletedOutbox)
	}
}

func TestRetentionRowCapPreservesVoteRecoveryTime(t *testing.T) {
	pool, ctx := newTestPool(t)
	dedup := pg.NewUpdateDeduplicator(pool)
	retention := pg.NewRetentionRepository(pool)
	received := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Hour)
	claim, err := dedup.Begin(ctx, 4001, &received)
	if err != nil || claim.Token == uuid.Nil {
		t.Fatalf("initial vote claim: %+v, %v", claim, err)
	}
	if err := dedup.Finish(ctx, 4001, claim.Token, false); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `UPDATE processed_telegram_update SET processed_at=$1 WHERE update_id=4001`, received); err != nil {
		t.Fatal(err)
	}
	if claimed, err := dedup.Claim(ctx, 4002); err != nil || !claimed {
		t.Fatalf("completed claim=%v, error=%v", claimed, err)
	}

	if removed, err := retention.DeleteProcessedUpdatesExceeding(ctx, 1); err != nil || removed != 0 {
		t.Fatalf("removed=%d, error=%v", removed, err)
	}
	retryAt := received.Add(time.Hour)
	retry, err := dedup.Begin(ctx, 4001, &retryAt)
	if err != nil || retry.Token == uuid.Nil || retry.FirstReceivedAt == nil || !retry.FirstReceivedAt.Equal(received) {
		t.Fatalf("retry lost the original vote time: %+v, error=%v", retry, err)
	}
}

func TestAdminActionRepository_ReturnsNewestFirstPerChat(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	actions := pg.NewAdminActionRepository(pool)

	chatA := common.ChatID{Value: -8001}
	chatB := common.ChatID{Value: -8002}
	for id, title := range map[common.ChatID]string{chatA: "Chat A", chatB: "Chat B"} {
		if _, err := chats.Save(ctx, chat.Settings{ChatID: id, Title: title, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
			t.Fatal(err)
		}
	}

	for _, a := range []chat.AdminAction{
		{ChatID: chatA, ActorID: common.UserID{Value: 1}, ActorName: "First", Kind: "locale", Detail: "en"},
		{ChatID: chatA, ActorID: common.UserID{Value: 2}, ActorName: "Second", Kind: "timezone", Detail: "Europe/Berlin"},
		{ChatID: chatB, ActorID: common.UserID{Value: 3}, ActorName: "Elsewhere", Kind: "subscribe", Detail: "Major"},
	} {
		if err := actions.Record(ctx, a); err != nil {
			t.Fatal(err)
		}
	}

	recent, err := actions.Recent(ctx, chatA, chat.AdminActionHistorySize)
	if err != nil {
		t.Fatal(err)
	}
	if len(recent) != 2 {
		t.Fatalf("got %d actions for chat A, want 2 (chat B's must not leak in)", len(recent))
	}
	if recent[0].Kind != "timezone" || recent[0].ActorName != "Second" {
		t.Fatalf("newest = %q by %q, want timezone by Second", recent[0].Kind, recent[0].ActorName)
	}
	if recent[0].CreatedAt.IsZero() {
		t.Fatal("CreatedAt was not read back — the history screen has nothing to date entries by")
	}

	// The limit is what bounds the screen; 0 must not be read as "no limit".
	if capped, err := actions.Recent(ctx, chatA, 1); err != nil || len(capped) != 1 {
		t.Fatalf("Recent(limit=1) = %d rows, %v; want 1 row", len(capped), err)
	}
	if none, err := actions.Recent(ctx, chatA, 0); err != nil || len(none) != 0 {
		t.Fatalf("Recent(limit=0) = %d rows, %v; want none", len(none), err)
	}
}

// UserPredictions is the only query that reads votes individually rather
// than as an aggregate, and the team it reports is derived from the
// scoreline the person picked — worth pinning down against real SQL.
func TestScoringRepository_UserPredictionsReportsTheTeamBackedAndWhetherItWon(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	chatID := common.ChatID{Value: -100789}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Insights chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "Insights Cup", ExternalID: "insights-event",
		Status: competition.EventRunning, StartsAt: &now, Provider: "PANDASCORE",
	}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	options := make([]prediction.Option, 0)
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}
	spirit := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "insights-team-1"}
	navi := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "insights-team-2"}
	voter := common.UserID{Value: 77}

	// Two matches with the same two teams: the voter backs the first team
	// in both, and is right once.
	type seeded struct {
		playedAt time.Time
		score    competition.MatchScore
		external string
		message  int64
	}
	for i, s := range []seeded{
		{now.Add(-24 * time.Hour), competition.MatchScore{First: 2, Second: 0}, "insights-match-1", 21},
		{now.Add(-48 * time.Hour), competition.MatchScore{First: 0, Second: 2}, "insights-match-2", 22},
	} {
		playedAt, score := s.playedAt, s.score
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: s.external,
			FirstTeam: &spirit, SecondTeam: &navi,
			ScheduledAt: &playedAt, ActualStartedAt: &playedAt, Status: competition.MatchFinished,
			Format: format, Score: &score,
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := fmt.Sprintf("insights-poll-%d", i)
		messageID := s.message
		poll := prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
			FirstTeamID: spirit.ID, SecondTeamID: navi.ID,
			TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
			Options: options, Status: prediction.PollClosed, ClosesAt: playedAt,
		}
		if _, err := predictions.SavePoll(ctx, poll); err != nil {
			t.Fatal(err)
		}
		// Option 0 is 2:0 — a win for the first team, Spirit.
		if err := predictions.SaveVote(ctx, prediction.Vote{
			PollID: poll.ID, UserID: voter, OptionIndex: 0, DisplayName: "Alex", VotedAt: playedAt.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			match.FirstTeam, match.SecondTeam = match.SecondTeam, match.FirstTeam
			match.Score = &competition.MatchScore{First: score.Second, Second: score.First}
			if _, err := catalog.SaveMatch(ctx, match); err != nil {
				t.Fatal(err)
			}
		}
	}

	got, err := scoringRepo.UserPredictions(ctx, voter, scoring.InsightsMaxPredictions)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d predictions, want 2: %+v", len(got), got)
	}
	// Newest first.
	if !got[0].PlayedAt.After(got[1].PlayedAt) {
		t.Fatalf("predictions are not newest-first: %+v", got)
	}
	for _, p := range got {
		if p.TeamName != "Spirit" {
			t.Fatalf("team = %q, want the team whose win was predicted (Spirit)", p.TeamName)
		}
		if p.TeamID != spirit.ID {
			t.Fatalf("teamID = %v, want Spirit's real id %v — grouping in teamAccuracy relies on this being a real, stable identity", p.TeamID, spirit.ID)
		}
	}
	if !got[0].Correct || got[1].Correct {
		t.Fatalf("correctness = %v/%v, want the 2:0 win right and the 0:2 loss wrong", got[0].Correct, got[1].Correct)
	}

	// The insights the screen shows are built from exactly these rows.
	insights := scoring.BuildPersonalInsights(got, now)
	if insights.CurrentStreak != 1 || insights.LongestStreak != 1 {
		t.Fatalf("streaks = %d/%d, want 1/1", insights.CurrentStreak, insights.LongestStreak)
	}
	facts, err := scoringRepo.UserPredictionFacts(ctx, voter, 10)
	if err != nil || len(facts) != 2 || facts[0].PickedTeam != "Spirit" || !facts[0].Correct || facts[1].Correct {
		t.Fatalf("reordered match changed the analytics facts: %+v, %v", facts, err)
	}
	biases, err := scoringRepo.UserTeamBias(ctx, voter, 10)
	if err != nil || len(biases) != 2 {
		t.Fatalf("team bias: %+v, %v", biases, err)
	}
	for _, bias := range biases {
		if bias.Wins != 1 || bias.Correct != 1 || (bias.TeamID == spirit.ID && bias.Picks != 2) {
			t.Fatalf("reordered match changed team bias: %+v", bias)
		}
	}
	for _, tc := range []struct {
		game competition.GameCode
		chat common.ChatID
		want int
	}{
		{competition.GameCS2, chatID, 2},
		{competition.GameDota2, chatID, 0},
		{competition.GameCS2, common.ChatID{Value: chatID.Value - 1}, 0},
	} {
		got, err := scoringRepo.ScopedUserTeamBias(ctx, voter, tc.game, &tc.chat, 10)
		if err != nil || len(got) != tc.want {
			t.Fatalf("team bias for %s/%v: %+v, %v", tc.game, tc.chat, got, err)
		}
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET actual_started_at=$1 WHERE event_id=$2", now, event.ID.Value); err != nil {
		t.Fatal(err)
	}
	sameTime, err := scoringRepo.ScopedUserPredictions(ctx, voter, competition.GameCS2, &chatID, 2)
	if err != nil || len(sameTime) != 2 || sameTime[0].PollID == (common.PollID{}) {
		t.Fatalf("predictions sharing a timestamp: %+v, %v", sameTime, err)
	}
	latest, err := scoringRepo.ScopedUserPredictions(ctx, voter, competition.GameCS2, &chatID, 1)
	if err != nil || len(latest) != 1 || latest[0].PollID != sameTime[0].PollID {
		t.Fatalf("latest prediction changed at the query limit: %+v, %v", latest, err)
	}
	form := scoring.BuildPersonalInsights(sameTime, now).RecentForm
	if len(form) != 2 || form[1] != latest[0].Correct {
		t.Fatalf("form ended on a different prediction than the newest row: %v, latest=%+v", form, latest)
	}
	if insights.Efficiency != nil {
		t.Fatal("unsettled polls included in efficiency")
	}
	if _, err := pool.Exec(ctx, `UPDATE match_poll SET points_mode='series' WHERE id=$1`, got[0].PollID.Value); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO match_settlement(poll_id,result_hash,settled_at) SELECT id,'result',now() FROM match_poll WHERE chat_id=$1`, chatID.Value); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO score_award(poll_id,user_id,points,kind,awarded_at) VALUES($1,$2,3,'EXACT_SCORE',now())`, got[0].PollID.Value, voter.Value); err != nil {
		t.Fatal(err)
	}
	mixed, err := scoringRepo.ScopedUserPredictions(ctx, voter, competition.GameCS2, &chatID, 2)
	if err != nil {
		t.Fatal(err)
	}
	if e := scoring.BuildPersonalInsights(mixed, now).Efficiency; e == nil || e.Percent() != 60 || e.Possible != 5 || e.Points != 3 {
		t.Fatalf("mixed BO3 scales: %+v", e)
	}
}

// UserBets backs the "my bets" DM screen: it must report the exact
// predicted scoreline (not just who was picked to win), the exact actual
// scoreline, the points a settled award earned, and — the point of the
// chatID filter — narrow to one chat without touching the other.
func TestScoringRepository_UserBetsReportsScorelinesAndFiltersByChat(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	chatA := common.ChatID{Value: -200781}
	chatB := common.ChatID{Value: -200782}
	for _, c := range []common.ChatID{chatA, chatB} {
		if _, err := chats.Save(ctx, chat.Settings{ChatID: c, Title: fmt.Sprintf("Bets chat %d", c.Value), Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	event := competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "Bets Cup", ExternalID: "bets-event",
		Status: competition.EventRunning, StartsAt: &now, Provider: "PANDASCORE",
	}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	options := make([]prediction.Option, 0)
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}
	spirit := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "bets-team-1"}
	navi := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "bets-team-2"}
	voter := common.UserID{Value: 78}

	seedBet := func(c common.ChatID, external string, messageID int64, playedAt time.Time, actual competition.MatchScore, predictedOption int, points int) common.PollID {
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: external,
			FirstTeam: &spirit, SecondTeam: &navi,
			ScheduledAt: &playedAt, ActualStartedAt: &playedAt, Status: competition.MatchFinished,
			Format: format, Score: &actual,
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := "bets-poll-" + external
		poll := prediction.Poll{
			ID: common.NewPollID(), ChatID: c, MatchID: match.ID,
			TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
			Options: options, Status: prediction.PollClosed, ClosesAt: playedAt,
		}
		saved, err := predictions.SavePoll(ctx, poll)
		if err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{
			PollID: saved.ID, UserID: voter, OptionIndex: predictedOption, DisplayName: "Alex", VotedAt: playedAt.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if points > 0 {
			if err := scoringRepo.ReplaceAwards(ctx, saved.ID, []scoring.Award{{
				PollID: saved.ID, UserID: voter,
				Points: points, Kind: scoring.AwardExactScore, AwardedAt: playedAt,
			}}); err != nil {
				t.Fatal(err)
			}
		}
		return saved.ID
	}

	// Chat A: predicted 2:0, actual 2:0 — an exact, awarded hit.
	seedBet(chatA, "bets-match-a", 31, now.Add(-time.Hour), competition.MatchScore{First: 2, Second: 0}, 0, 3)
	// Chat B: predicted 2:1, actual 0:2 — a miss, no award.
	seedBet(chatB, "bets-match-b", 32, now.Add(-2*time.Hour), competition.MatchScore{First: 0, Second: 2}, optionIndexFor(options, competition.MatchScore{First: 2, Second: 1}), 0)

	all, err := scoringRepo.UserBets(ctx, voter, nil, scoring.UserBetsMaxRows)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 2 {
		t.Fatalf("got %d bets across both chats, want 2: %+v", len(all), all)
	}
	if all[0].MatchID == (common.MatchID{}) || all[1].MatchID == (common.MatchID{}) || all[0].MatchID == all[1].MatchID {
		t.Fatalf("expected two distinct match identities: %+v", all)
	}

	if !all[0].PlayedAt.After(all[1].PlayedAt) {
		t.Fatalf("bets are not newest-first: %+v", all)
	}

	onlyA, err := scoringRepo.UserBets(ctx, voter, &chatA, scoring.UserBetsMaxRows)
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyA) != 1 || onlyA[0].ChatID != chatA {
		t.Fatalf("chat filter leaked or dropped rows, got %+v", onlyA)
	}
	bet := onlyA[0]
	if bet.PredictedScore != (competition.MatchScore{First: 2, Second: 0}) || bet.ActualScore != (competition.MatchScore{First: 2, Second: 0}) {
		t.Fatalf("scorelines = predicted %v actual %v, want 2:0/2:0", bet.PredictedScore, bet.ActualScore)
	}
	if !bet.Correct || bet.Points != 3 {
		t.Fatalf("correct/points = %v/%d, want true/3", bet.Correct, bet.Points)
	}
	if bet.FirstTeamName != "Spirit" || bet.SecondTeamName != "NAVI" {
		t.Fatalf("team names = %q/%q, want Spirit/NAVI", bet.FirstTeamName, bet.SecondTeamName)
	}

	onlyB, err := scoringRepo.UserBets(ctx, voter, &chatB, scoring.UserBetsMaxRows)
	if err != nil {
		t.Fatal(err)
	}
	if len(onlyB) != 1 {
		t.Fatalf("got %d bets for chat B, want 1: %+v", len(onlyB), onlyB)
	}
	if onlyB[0].Correct || onlyB[0].Points != 0 {
		t.Fatalf("chat B's bet correct/points = %v/%d, want false/0", onlyB[0].Correct, onlyB[0].Points)
	}
	duplicate, err := predictions.SavePoll(ctx, prediction.Poll{
		ID: common.NewPollID(), ChatID: chatB, MatchID: all[0].MatchID,
		Options: options, Status: prediction.PollClosed, ClosesAt: now,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := predictions.SaveVote(ctx, prediction.Vote{
		PollID: duplicate.ID, UserID: voter, OptionIndex: 0, VotedAt: now.Add(-time.Hour),
	}); err != nil {
		t.Fatal(err)
	}
	firstPage, next, err := scoringRepo.UserBetsPage(ctx, voter, nil, competition.GameCS2, "", 1, nil)
	if err != nil || len(firstPage) != 2 || next == nil || firstPage[0].MatchID != firstPage[1].MatchID {
		t.Fatalf("want combined prediction on page one, got %+v cursor=%+v: %v", firstPage, next, err)
	}
	secondPage, end, err := scoringRepo.UserBetsPage(ctx, voter, nil, competition.GameCS2, "", 1, next)
	if err != nil || len(secondPage) != 1 || end != nil || secondPage[0].MatchID != all[1].MatchID {
		t.Fatalf("want only the older match on page two, got %+v cursor=%+v: %v", secondPage, end, err)
	}

	if _, err := pool.Exec(ctx, "UPDATE match_poll SET first_team_id=$2, second_team_id=$3 WHERE match_id=$1", all[0].MatchID.Value, spirit.ID.Value, navi.ID.Value); err != nil {
		t.Fatal(err)
	}
	reordered, err := catalog.FindMatch(ctx, all[0].MatchID)
	if err != nil || reordered == nil {
		t.Fatalf("find bet match: %+v, %v", reordered, err)
	}
	reordered.FirstTeam, reordered.SecondTeam = reordered.SecondTeam, reordered.FirstTeam
	reordered.Score = &competition.MatchScore{First: 0, Second: 2}
	if _, err := catalog.SaveMatch(ctx, *reordered); err != nil {
		t.Fatal(err)
	}
	firstPage, next, err = scoringRepo.UserBetsPage(ctx, voter, nil, competition.GameCS2, "", 1, nil)
	if err != nil || len(firstPage) != 2 || next == nil || next.PredictedScore != *reordered.Score {
		t.Fatalf("reordered prediction page: %+v cursor=%+v: %v", firstPage, next, err)
	}
	for _, bet := range firstPage {
		if !bet.Correct || bet.PredictedScore != *reordered.Score || bet.ActualScore != *reordered.Score || bet.FirstTeamName != "NAVI" {
			t.Fatalf("history did not align prediction to the displayed teams: %+v", bet)
		}
	}
	secondPage, end, err = scoringRepo.UserBetsPage(ctx, voter, nil, competition.GameCS2, "", 1, next)
	if err != nil || len(secondPage) != 1 || end != nil || secondPage[0].MatchID != all[1].MatchID {
		t.Fatalf("reordered prediction cursor skipped or duplicated an entry: %+v, %v, %v", secondPage, end, err)
	}
	if hits, err := scoringRepo.ScopedUserBets(ctx, voter, &chatA, competition.GameCS2, "correct", 10); err != nil || len(hits) != 1 || hits[0].Points != 3 {
		t.Fatalf("reordered prediction was excluded from correct history: %+v, %v", hits, err)
	}
	if bets, err := scoringRepo.UserBetsForEvent(ctx, voter, chatA, event.ID, 10); err != nil || len(bets) != 1 || !bets[0].Correct {
		t.Fatalf("event history misreported the reordered prediction: %+v, %v", bets, err)
	}

}

// TestScoringRepository_UserBetsForEventFiltersByTournamentAndOrdersOldestFirst
// covers the tournament-results table: two events in the same chat must not
// leak into each other, and — unlike UserBets' newest-first "recent
// activity" ordering — a tournament reads chronologically, oldest match
// first.
func TestScoringRepository_UserBetsForEventFiltersByTournamentAndOrdersOldestFirst(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	chatID := common.ChatID{Value: -200790}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Event bets chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	eventA := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Cup A", ExternalID: "evbets-event-a", Status: competition.EventRunning, StartsAt: &now, Provider: "PANDASCORE"}
	eventB := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Cup B", ExternalID: "evbets-event-b", Status: competition.EventRunning, StartsAt: &now, Provider: "PANDASCORE"}
	for _, e := range []competition.Event{eventA, eventB} {
		if _, err := catalog.SaveEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}

	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	options := make([]prediction.Option, 0)
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}
	spirit := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "evbets-team-1"}
	navi := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "evbets-team-2"}
	voter := common.UserID{Value: 78}

	seed := func(eventID common.EventID, external string, messageID int64, playedAt time.Time) {
		actual := competition.MatchScore{First: 2, Second: 0}
		match := competition.Match{
			ID: common.NewMatchID(), EventID: eventID, ExternalID: external,
			FirstTeam: &spirit, SecondTeam: &navi,
			ScheduledAt: &playedAt, ActualStartedAt: &playedAt, Status: competition.MatchFinished,
			Format: format, Score: &actual,
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := "evbets-poll-" + external
		poll := prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
			TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
			Options: options, Status: prediction.PollClosed, ClosesAt: playedAt,
		}
		saved, err := predictions.SavePoll(ctx, poll)
		if err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{
			PollID: saved.ID, UserID: voter, OptionIndex: 0, DisplayName: "Alex", VotedAt: playedAt.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Two matches in event A (oldest first when read back), one in event B.
	seed(eventA.ID, "evbets-match-a1", 41, now.Add(-2*time.Hour))
	seed(eventA.ID, "evbets-match-a2", 42, now.Add(-time.Hour))
	seed(eventB.ID, "evbets-match-b1", 43, now.Add(-3*time.Hour))

	got, err := scoringRepo.UserBetsForEvent(ctx, voter, chatID, eventA.ID, scoring.UserBetsMaxRows)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("got %d bets for event A, want 2 (event B's match must not leak in): %+v", len(got), got)
	}
	if !got[0].PlayedAt.Before(got[1].PlayedAt) {
		t.Fatalf("event bets are not oldest-first: %+v", got)
	}
}

// TestScoringRepository_PointsProgressionOrdersEventsAndSumsPerUser is the
// raw material a rating chart cumulates client-side: one row per settled
// prediction, oldest first, so two participants' interleaved match
// histories come back correctly ordered and separable by user id.
func TestScoringRepository_PointsProgressionOrdersEventsAndSumsPerUser(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	now := time.Date(2026, 9, 10, 12, 0, 0, 0, time.UTC)
	chatID := common.ChatID{Value: -200795}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Progression chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Progression Cup", ExternalID: "progression-event", Status: competition.EventRunning, StartsAt: &now, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	options := make([]prediction.Option, 0)
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}
	spirit := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "progression-team-1"}
	navi := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "progression-team-2"}
	alex := common.UserID{Value: 81}
	sam := common.UserID{Value: 82}

	seed := func(external string, messageID int64, playedAt time.Time, actual competition.MatchScore, alexOption, samOption, alexPoints, samPoints int) {
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: external,
			FirstTeam: &spirit, SecondTeam: &navi,
			ScheduledAt: &playedAt, ActualStartedAt: &playedAt, Status: competition.MatchFinished,
			Format: format, Score: &actual,
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := "progression-poll-" + external
		poll := prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
			TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
			Options: options, Status: prediction.PollClosed, ClosesAt: playedAt,
		}
		saved, err := predictions.SavePoll(ctx, poll)
		if err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{PollID: saved.ID, UserID: alex, OptionIndex: alexOption, DisplayName: "Alex", VotedAt: playedAt.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{PollID: saved.ID, UserID: sam, OptionIndex: samOption, DisplayName: "Sam", VotedAt: playedAt.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		var awards []scoring.Award
		if alexPoints > 0 {
			awards = append(awards, scoring.Award{PollID: saved.ID, UserID: alex, Points: alexPoints, Kind: scoring.AwardExactScore, AwardedAt: playedAt})
		}
		if samPoints > 0 {
			awards = append(awards, scoring.Award{PollID: saved.ID, UserID: sam, Points: samPoints, Kind: scoring.AwardExactScore, AwardedAt: playedAt})
		}
		if len(awards) > 0 {
			if err := scoringRepo.ReplaceAwards(ctx, saved.ID, awards); err != nil {
				t.Fatal(err)
			}
		}
	}

	exact := optionIndexFor(options, competition.MatchScore{First: 2, Second: 0})
	wrong := optionIndexFor(options, competition.MatchScore{First: 0, Second: 2})
	// Match 1 (earliest): Alex predicts right (+3), Sam wrong (+0).
	seed("progression-match-1", 51, now.Add(-2*time.Hour), competition.MatchScore{First: 2, Second: 0}, exact, wrong, 3, 0)
	// Match 2 (latest): reversed — Sam catches up, Alex doesn't score.
	seed("progression-match-2", 52, now.Add(-time.Hour), competition.MatchScore{First: 0, Second: 2}, wrong, exact, 0, 3)

	rows, err := scoringRepo.PointsProgression(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 4 {
		t.Fatalf("got %d progression rows, want 4 (2 matches x 2 users): %+v", len(rows), rows)
	}
	for i := 1; i < len(rows); i++ {
		if rows[i].PlayedAt.Before(rows[i-1].PlayedAt) {
			t.Fatalf("progression rows are not oldest-first: %+v", rows)
		}
	}
	var alexTotal, samTotal int
	for _, r := range rows {
		switch r.UserID {
		case alex:
			alexTotal += r.Points
		case sam:
			samTotal += r.Points
		default:
			t.Fatalf("unexpected user id in progression row: %+v", r)
		}
	}
	if alexTotal != 3 || samTotal != 3 {
		t.Fatalf("alexTotal=%d samTotal=%d, want 3/3 (each won exactly one match)", alexTotal, samTotal)
	}
}

// optionIndexFor finds the poll option index matching score s, so the test
// can vote for a specific predicted scoreline by name instead of a bare
// index into format.PossibleScores()'s own ordering.
func optionIndexFor(options []prediction.Option, s competition.MatchScore) int {
	for _, o := range options {
		if o.Score == s {
			return o.Index
		}
	}
	panic(fmt.Sprintf("no option for score %v", s))
}

// Both nudges are gated on the same two conditions, and getting either
// wrong means messaging someone who never asked or repeatedly failing to
// reach someone who left.
func TestChatRepository_NotificationRecipientsNeedBothOptInAndReachability(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)

	optedInReachable := common.UserID{Value: 9001}
	optedInUnreachable := common.UserID{Value: 9002}
	reachableNoOptIn := common.UserID{Value: 9003}
	otherKindOnly := common.UserID{Value: 9004}

	for _, id := range []common.UserID{optedInReachable, reachableNoOptIn, otherKindOnly} {
		if err := chats.SetDMReachable(ctx, id, true); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []common.UserID{optedInReachable, optedInUnreachable} {
		if err := chats.SetNotifyEnabled(ctx, common.ScopeUser, id.Value, string(common.NotifyResultRecaps), true); err != nil {
			t.Fatal(err)
		}
	}
	// Opted into the other kind only: must not receive recaps.
	if err := chats.SetNotifyEnabled(ctx, common.ScopeUser, otherKindOnly.Value, string(common.NotifyPollReminders), true); err != nil {
		t.Fatal(err)
	}

	got, err := chats.Recipients(ctx, common.NotifyResultRecaps,
		[]common.UserID{optedInReachable, optedInUnreachable, reachableNoOptIn, otherKindOnly})
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0] != optedInReachable {
		t.Fatalf("recipients = %v, want only the opted-in reachable user %v", got, optedInReachable)
	}

	// The kinds are independent switches.
	prefs, err := chats.NotifySettings(ctx, common.ScopeUser, otherKindOnly.Value)
	if err != nil {
		t.Fatal(err)
	}
	if prefs[string(common.NotifyResultRecaps)] || !prefs[string(common.NotifyPollReminders)] {
		t.Fatalf("prefs = %+v, want reminders on and recaps off", prefs)
	}

	// An unknown kind must be an error, never a query.
	if _, err := chats.Recipients(ctx, common.NotificationKind("everything"), []common.UserID{optedInReachable}); err == nil {
		t.Fatal("an unknown notification kind was accepted")
	}
}

// pgxTxCloser lets a test hold a transaction open across goroutines and
// release it (rolling back — nothing in these tests needs the write kept)
// from more than one place (an explicit release plus a deferred safety net)
// without a second Rollback call's "already closed" error needing handling.
type pgxTxCloser struct{ tx pgx.Tx }

func (c pgxTxCloser) rollback(ctx context.Context) { _ = c.tx.Rollback(ctx) }

// LockEventCompletion is app.EventCompletionService.completeForChat's guard
// against two different scheduled jobs (DiscoverEvents and
// SynchronizeMatches) both reaching event completion for the same
// (chat, event) pair around the same time: a second transaction attempting
// the same pair must block until the first transaction holding it commits
// or rolls back, while two DIFFERENT pairs must not serialize against each
// other at all (or every unrelated event completing in the same chat would
// contend needlessly).
func TestScoringRepository_LockEventCompletionSerializesOnlyTheSamePair(t *testing.T) {
	pool, ctx := newTestPool(t)
	scoringRepo := pg.NewScoringRepository(pool)

	chatID := common.ChatID{Value: -300901}
	eventA, eventB := common.NewEventID(), common.NewEventID()

	// beginLocked starts a transaction, acquires the lock for (chatID, id)
	// inside it, and returns the still-open transaction — the caller
	// decides when to commit, simulating "this job's completion pass is
	// still in progress".
	beginLocked := func(t *testing.T, id common.EventID) pgxTxCloser {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin tx: %v", err)
		}
		if err := scoringRepo.LockEventCompletion(pg.WithTx(ctx, tx), chatID, id); err != nil {
			t.Fatalf("lock: %v", err)
		}
		return pgxTxCloser{tx}
	}

	t.Run("same pair blocks until released", func(t *testing.T) {
		first := beginLocked(t, eventA)
		defer first.rollback(ctx)

		acquired := make(chan error, 1)
		go func() {
			tx, err := pool.Begin(ctx)
			if err != nil {
				acquired <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			acquired <- scoringRepo.LockEventCompletion(pg.WithTx(ctx, tx), chatID, eventA)
		}()

		select {
		case err := <-acquired:
			t.Fatalf("second lock attempt on the same pair acquired immediately (err=%v), want it blocked", err)
		case <-time.After(300 * time.Millisecond):
			// Still blocked, as expected.
		}

		first.rollback(ctx) // releases the advisory lock

		select {
		case err := <-acquired:
			if err != nil {
				t.Fatalf("second lock attempt failed after release: %v", err)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("second lock attempt never unblocked after the first transaction ended")
		}
	})

	t.Run("different pair does not block", func(t *testing.T) {
		first := beginLocked(t, eventA)
		defer first.rollback(ctx)

		done := make(chan error, 1)
		go func() {
			tx, err := pool.Begin(ctx)
			if err != nil {
				done <- err
				return
			}
			defer func() { _ = tx.Rollback(ctx) }()
			done <- scoringRepo.LockEventCompletion(pg.WithTx(ctx, tx), chatID, eventB)
		}()

		select {
		case err := <-done:
			if err != nil {
				t.Fatalf("lock on a different event id failed: %v", err)
			}
		case <-time.After(2 * time.Second):
			t.Fatal("a different (chat, event) pair must not be blocked by an unrelated lock")
		}
	})
}

// EnrichmentRepository's team-match-request lifecycle end to end: the
// snapshot cache, creating a request with an initial candidate, a crowd
// response nudging that candidate's score and re-electing the request's
// best candidate, the per-user ask/opt-out bookkeeping, and finally
// resolving the request.
func TestEnrichmentRepository_TeamMatchRequestLifecycle(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	repo := pg.NewEnrichmentRepository(pool)

	// Seed two local teams the normal way (via a match), and one Telegram
	// user (via any upsert path — SetUserLocale is the simplest).
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "TM Cup", ExternalID: "tm-event", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	teamA := competition.Team{ID: common.NewTeamID(), Name: "Avangarr", ExternalID: "tm-team-a"}
	teamB := competition.Team{ID: common.NewTeamID(), Name: "Avangaar", ExternalID: "tm-team-b"}
	match := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "tm-match-1",
		FirstTeam: &teamA, SecondTeam: &teamB, Status: competition.MatchNotStarted, Format: format,
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	helper := common.UserID{Value: 90001}
	if err := chats.SetUserLocale(ctx, helper, common.LocaleRU); err != nil {
		t.Fatal(err)
	}

	// Snapshot cache.
	rank := 12
	if err := repo.SaveSnapshot(ctx, []enrichment.RankedTeam{
		{Identity: enrichment.TeamIdentity{Name: "Avangar"}, GlobalRank: &rank, Source: enrichment.SourceValveVRS},
	}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := repo.AllSnapshot(ctx, enrichment.SourceValveVRS)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot) != 1 || snapshot[0].Identity.Name != "Avangar" || *snapshot[0].GlobalRank != 12 {
		t.Fatalf("unexpected snapshot: %+v", snapshot)
	}

	// Create a request with one candidate.
	req := enrichment.TeamMatchRequest{
		ID: common.NewRequestID(), ExternalName: "Avangar", Source: enrichment.SourceValveVRS,
		Status: enrichment.TeamMatchPending, BestTeamID: &teamA.ID, BestScore: 70, CreatedAt: time.Now().UTC(),
	}
	candidate := enrichment.TeamMatchCandidate{TeamID: teamA.ID, Score: 70, Kind: enrichment.CandidateKindFuzzy}
	if err := repo.CreateRequest(ctx, req, []enrichment.TeamMatchCandidate{candidate}); err != nil {
		t.Fatal(err)
	}

	if existing, err := repo.FindByExternalName(ctx, enrichment.SourceValveVRS, "Avangar"); err != nil {
		t.Fatal(err)
	} else if existing == nil || existing.ID.String() != req.ID.String() {
		t.Fatalf("expected to find the just-created pending request, got %+v", existing)
	}
	if pending, err := repo.ListPending(ctx, 10); err != nil {
		t.Fatal(err)
	} else if len(pending) != 1 {
		t.Fatalf("expected exactly one pending request, got %+v", pending)
	}

	// A "yes" response must nudge the candidate's score up (capped below
	// auto-accept) and re-elect it as the request's best candidate.
	if err := repo.RecordResponse(ctx, req.ID, helper, teamA.ID, enrichment.TeamMatchAnswerYes); err != nil {
		t.Fatal(err)
	}
	gotReq, gotCandidates, err := repo.FindRequest(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	wantScore := enrichment.CrowdAdjustedScore(70, enrichment.TeamMatchAnswerYes)
	if gotReq.BestScore != wantScore || gotReq.BestTeamID == nil || *gotReq.BestTeamID != teamA.ID {
		t.Fatalf("request not re-elected after response: %+v", gotReq)
	}
	if len(gotCandidates) != 1 || gotCandidates[0].Score != wantScore || gotCandidates[0].Yes != 1 || gotCandidates[0].No != 0 {
		t.Fatalf("candidate tally wrong after one 'yes': %+v", gotCandidates)
	}

	if answered, err := repo.HasResponded(ctx, req.ID, helper); err != nil {
		t.Fatal(err)
	} else if !answered {
		t.Fatal("expected HasResponded to be true after RecordResponse")
	}

	// Helper prefs: not eligible until asked-count/opt-out say otherwise.
	if eligible, err := repo.EligibleHelpers(ctx, []common.UserID{helper}); err != nil {
		t.Fatal(err)
	} else if len(eligible) != 1 {
		t.Fatalf("expected helper to be eligible before any asks, got %+v", eligible)
	}
	for range enrichment.MaxLifetimeAsksPerUser {
		if err := repo.RecordAsk(ctx, helper, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
	}
	if eligible, err := repo.EligibleHelpers(ctx, []common.UserID{helper}); err != nil {
		t.Fatal(err)
	} else if len(eligible) != 0 {
		t.Fatalf("expected helper to be ineligible after hitting the lifetime cap, got %+v", eligible)
	}

	otherHelper := common.UserID{Value: 90002}
	if err := chats.SetUserLocale(ctx, otherHelper, common.LocaleRU); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetOptedOut(ctx, otherHelper, true); err != nil {
		t.Fatal(err)
	}
	if eligible, err := repo.EligibleHelpers(ctx, []common.UserID{otherHelper}); err != nil {
		t.Fatal(err)
	} else if len(eligible) != 0 {
		t.Fatalf("expected the opted-out helper to be excluded, got %+v", eligible)
	}

	if err := repo.IncrementCrowdAsksSent(ctx, req.ID, 2); err != nil {
		t.Fatal(err)
	}
	if gotReq, _, err := repo.FindRequest(ctx, req.ID); err != nil {
		t.Fatal(err)
	} else if gotReq.CrowdAsksSent != 2 {
		t.Fatalf("CrowdAsksSent = %d, want 2", gotReq.CrowdAsksSent)
	}

	if err := repo.Resolve(ctx, req.ID, enrichment.TeamMatchConfirmed, &teamA.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	resolved, _, err := repo.FindRequest(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	if resolved.Status != enrichment.TeamMatchConfirmed || resolved.ResolvedAt == nil {
		t.Fatalf("expected the request resolved as confirmed, got %+v", resolved)
	}
	if pending, err := repo.ListPending(ctx, 10); err != nil {
		t.Fatal(err)
	} else if len(pending) != 0 {
		t.Fatalf("a resolved request must no longer be pending, got %+v", pending)
	}
}

// RecordResponse used to read a candidate's score, adjust it in Go, then
// write it back with no row lock — two people answering about the same
// candidate at nearly the same time could read the same starting score and
// have one's effect silently overwritten by the other's (a lost update).
// This drives two concurrent "yes" votes from different helpers at real
// Postgres and asserts both boosts land — CrowdYesBoost is small enough
// (well under half of CrowdScoreCap starting from a mid-range score) that
// "both applied" is unambiguous regardless of which transaction's SELECT ...
// FOR UPDATE wins the row lock first.
func TestEnrichmentRepository_ConcurrentCrowdResponsesDoNotLoseAnUpdate(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	chats := pg.NewChatRepository(pool)
	repo := pg.NewEnrichmentRepository(pool)

	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Concurrency Cup", ExternalID: "cc-event", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	teamA := competition.Team{ID: common.NewTeamID(), Name: "Avangarr", ExternalID: "cc-team-a"}
	teamB := competition.Team{ID: common.NewTeamID(), Name: "Avangaar", ExternalID: "cc-team-b"}
	match := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "cc-match-1",
		FirstTeam: &teamA, SecondTeam: &teamB, Status: competition.MatchNotStarted, Format: format,
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	helper1 := common.UserID{Value: 90101}
	helper2 := common.UserID{Value: 90102}
	if err := chats.SetUserLocale(ctx, helper1, common.LocaleRU); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetUserLocale(ctx, helper2, common.LocaleRU); err != nil {
		t.Fatal(err)
	}

	req := enrichment.TeamMatchRequest{
		ID: common.NewRequestID(), ExternalName: "Avangar", Source: enrichment.SourceValveVRS,
		Status: enrichment.TeamMatchPending, BestTeamID: &teamA.ID, BestScore: 50, CreatedAt: time.Now().UTC(),
	}
	candidate := enrichment.TeamMatchCandidate{TeamID: teamA.ID, Score: 50, Kind: enrichment.CandidateKindFuzzy}
	if err := repo.CreateRequest(ctx, req, []enrichment.TeamMatchCandidate{candidate}); err != nil {
		t.Fatal(err)
	}

	var wg sync.WaitGroup
	errs := make(chan error, 2)
	for _, h := range []common.UserID{helper1, helper2} {
		wg.Add(1)
		go func(helper common.UserID) {
			defer wg.Done()
			errs <- repo.RecordResponse(ctx, req.ID, helper, teamA.ID, enrichment.TeamMatchAnswerYes)
		}(h)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}

	_, candidates, err := repo.FindRequest(ctx, req.ID)
	if err != nil {
		t.Fatal(err)
	}
	want := 50 + 2*enrichment.CrowdYesBoost
	if len(candidates) != 1 || candidates[0].Score != want {
		t.Fatalf("expected both concurrent 'yes' votes to apply (score = %d), got %+v", want, candidates)
	}
	if candidates[0].Yes != 2 {
		t.Fatalf("expected both responses recorded in the yes tally, got %+v", candidates[0])
	}
}

// Two different ranking sources (Valve VRS, HLTV) reporting a
// similarly-named team must never collide in ranking_snapshot — this is
// exactly the bug migration 0028 fixes (the table used to key solely on
// normalized_name, shared across every source).
func TestEnrichmentRepository_SnapshotIsScopedPerSource(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewEnrichmentRepository(pool)

	valveRank, hltvRank := 3, 7
	if err := repo.SaveSnapshot(ctx, []enrichment.RankedTeam{
		{Identity: enrichment.TeamIdentity{Name: "Vitality"}, GlobalRank: &valveRank, Source: enrichment.SourceValveVRS},
	}); err != nil {
		t.Fatal(err)
	}
	if err := repo.SaveSnapshot(ctx, []enrichment.RankedTeam{
		{Identity: enrichment.TeamIdentity{Name: "Vitality"}, GlobalRank: &hltvRank, Source: enrichment.SourceHLTV},
	}); err != nil {
		t.Fatal(err)
	}

	valveSnapshot, err := repo.AllSnapshot(ctx, enrichment.SourceValveVRS)
	if err != nil {
		t.Fatal(err)
	}
	if len(valveSnapshot) != 1 || *valveSnapshot[0].GlobalRank != valveRank {
		t.Fatalf("Valve VRS snapshot was overwritten by the HLTV save, got %+v", valveSnapshot)
	}

	hltvSnapshot, err := repo.AllSnapshot(ctx, enrichment.SourceHLTV)
	if err != nil {
		t.Fatal(err)
	}
	if len(hltvSnapshot) != 1 || *hltvSnapshot[0].GlobalRank != hltvRank {
		t.Fatalf("unexpected HLTV snapshot: %+v", hltvSnapshot)
	}

	// A save for one source must not clear or affect the other's rows —
	// re-saving Valve's alone shouldn't touch the HLTV row from above.
	newValveRank := 4
	if err := repo.SaveSnapshot(ctx, []enrichment.RankedTeam{
		{Identity: enrichment.TeamIdentity{Name: "Vitality"}, GlobalRank: &newValveRank, Source: enrichment.SourceValveVRS},
	}); err != nil {
		t.Fatal(err)
	}
	if hltvSnapshot, err := repo.AllSnapshot(ctx, enrichment.SourceHLTV); err != nil {
		t.Fatal(err)
	} else if len(hltvSnapshot) != 1 || *hltvSnapshot[0].GlobalRank != hltvRank {
		t.Fatalf("HLTV snapshot changed after an unrelated Valve VRS save, got %+v", hltvSnapshot)
	}
}

// A chosen nickname must win over the Telegram-sourced display_name on
// every result list, and clearing it (SetNickname with "") must fall back
// to that Telegram name again — the whole point of keeping it a separate
// column from the one SaveVote refreshes on every vote.
func TestScoringRepository_LeaderboardPrefersTheChosenNickname(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	chatID := common.ChatID{Value: -100999}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Nickname chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Nickname Cup", ExternalID: "nickname-event", Status: competition.EventRunning, StartsAt: &now, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	firstTeam := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "nickname-team-1"}
	secondTeam := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "nickname-team-2"}
	score := competition.MatchScore{First: 2, Second: 1}
	match := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "nickname-match",
		FirstTeam: &firstTeam, SecondTeam: &secondTeam, ScheduledAt: &now, ActualStartedAt: &now,
		Status: competition.MatchFinished, Format: format, Score: &score,
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	options := make([]prediction.Option, 0)
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}
	telegramPollID, messageID := "nickname-poll", int64(99)
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, TelegramPollID: &telegramPollID, TelegramMessageID: &messageID, Options: options, Status: prediction.PollClosed, ClosesAt: now}
	if _, err := predictions.SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}
	voter := common.UserID{Value: 4242}
	if err := predictions.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: voter, OptionIndex: 1, DisplayName: "Alex From Telegram", VotedAt: now.Add(-time.Minute)}); err != nil {
		t.Fatal(err)
	}
	if err := scoringRepo.ReplaceAwards(ctx, poll.ID, []scoring.Award{{
		PollID: poll.ID, UserID: voter,
		Points: 2, Kind: scoring.AwardExactScore, AwardedAt: now.Add(time.Minute),
	}}); err != nil {
		t.Fatal(err)
	}

	standings, err := scoringRepo.Leaderboard(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatal(err)
	}
	if len(standings) != 1 || standings[0].DisplayName != "Alex From Telegram" {
		t.Fatalf("before setting a nickname, DisplayName = %+v, want the Telegram name", standings)
	}

	if err := chats.SetNickname(ctx, voter, "Captain Clutch"); err != nil {
		t.Fatal(err)
	}
	standings, err = scoringRepo.Leaderboard(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatal(err)
	}
	if len(standings) != 1 || standings[0].DisplayName != "Captain Clutch" {
		t.Fatalf("DisplayName = %+v, want the chosen nickname", standings)
	}

	// A vote cast after the nickname was set must not clobber it — this is
	// the entire reason nickname is a separate column from display_name.
	if err := predictions.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: voter, OptionIndex: 0, DisplayName: "Alex From Telegram (renamed again)", VotedAt: now.Add(-time.Second)}); err != nil {
		t.Fatal(err)
	}
	nickname, err := chats.Nickname(ctx, voter)
	if err != nil || nickname == nil || *nickname != "Captain Clutch" {
		t.Fatalf("Nickname() after a vote = %v, %v; a vote must never overwrite it", nickname, err)
	}

	if err := chats.SetNickname(ctx, voter, ""); err != nil {
		t.Fatal(err)
	}
	if nickname, err := chats.Nickname(ctx, voter); err != nil || nickname != nil {
		t.Fatalf("Nickname() after clearing = %v, %v; want nil", nickname, err)
	}
	standings, err = scoringRepo.Leaderboard(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatal(err)
	}
	if len(standings) != 1 || standings[0].DisplayName != "Alex From Telegram (renamed again)" {
		t.Fatalf("after clearing the nickname, DisplayName = %+v, want the latest Telegram name", standings)
	}
}

// TestChatRepository_EventTopicLifecycle exercises the event_topic table —
// including its FK on tournament_event, which only a real Postgres (not the
// fakes the telegram package's unit tests use) can enforce or violate.
func TestChatRepository_EventTopicLifecycle(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)

	chatID := common.ChatID{Value: -781}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "Topic Test Event", ExternalID: "topic-event-1",
		Status: competition.EventRunning, Provider: "PANDASCORE",
	}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	if topicID, err := chats.EventTopic(ctx, chatID, event.ID); err != nil || topicID != nil {
		t.Fatalf("expected no topic bound yet, got %v, err=%v", topicID, err)
	}

	if err := chats.SaveEventTopic(ctx, chat.EventTopic{ChatID: chatID, EventID: event.ID, TopicID: 42}); err != nil {
		t.Fatal(err)
	}
	topicID, err := chats.EventTopic(ctx, chatID, event.ID)
	if err != nil || topicID == nil || *topicID != 42 {
		t.Fatalf("EventTopic() = %v, %v, want 42", topicID, err)
	}

	// Re-binding the same (chat, event) pair to a different topic replaces
	// it rather than erroring or creating a second row.
	if err := chats.SaveEventTopic(ctx, chat.EventTopic{ChatID: chatID, EventID: event.ID, TopicID: 99}); err != nil {
		t.Fatal(err)
	}
	topicID, err = chats.EventTopic(ctx, chatID, event.ID)
	if err != nil || topicID == nil || *topicID != 99 {
		t.Fatalf("EventTopic() after rebind = %v, %v, want 99", topicID, err)
	}

	if err := chats.ClearEventTopic(ctx, chatID, event.ID); err != nil {
		t.Fatal(err)
	}
	if topicID, err := chats.EventTopic(ctx, chatID, event.ID); err != nil || topicID != nil {
		t.Fatalf("expected the binding to be cleared, got %v, err=%v", topicID, err)
	}
}

// TestPredictionRepository_VotesAndRemoveVote covers the two prediction
// repository methods no existing integration test touches: reading back a
// poll's raw votes, and RemoveVote (the "cancel my prediction" feature) —
// including that it only removes the intended (poll, user) pair.
func TestPredictionRepository_VotesAndRemoveVote(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)

	now := time.Date(2026, 9, 4, 12, 0, 0, 0, time.UTC)
	chatID := common.ChatID{Value: -782}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Vote Test Event", ExternalID: "vote-event-1", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	firstTeam := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "vote-team-1"}
	secondTeam := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "vote-team-2"}
	match := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "vote-match-1",
		FirstTeam: &firstTeam, SecondTeam: &secondTeam, ScheduledAt: &now, Status: competition.MatchNotStarted, Format: format,
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}
	options := make([]prediction.Option, 0)
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}
	poll := prediction.Poll{ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID, Options: options, Status: prediction.PollOpen, ClosesAt: now}
	if _, err := predictions.SavePoll(ctx, poll); err != nil {
		t.Fatal(err)
	}

	voterA, voterB := common.UserID{Value: 1}, common.UserID{Value: 2}
	usernameA := "alex"
	if err := predictions.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: voterA, OptionIndex: 0, Username: &usernameA, DisplayName: "Alex", VotedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := predictions.SaveVote(ctx, prediction.Vote{PollID: poll.ID, UserID: voterB, OptionIndex: 1, DisplayName: "Bo", VotedAt: now}); err != nil {
		t.Fatal(err)
	}

	votes, err := predictions.Votes(ctx, poll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(votes) != 2 {
		t.Fatalf("Votes() = %+v, want 2 votes", votes)
	}

	if err := predictions.RemoveVote(ctx, poll.ID, voterA); err != nil {
		t.Fatal(err)
	}
	votes, err = predictions.Votes(ctx, poll.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(votes) != 1 || votes[0].UserID != voterB {
		t.Fatalf("Votes() after removing voterA = %+v, want only voterB left", votes)
	}

	// Removing an already-removed (or never-existing) vote is a no-op, not
	// an error.
	if err := predictions.RemoveVote(ctx, poll.ID, voterA); err != nil {
		t.Fatalf("expected removing an absent vote to be a no-op, got %v", err)
	}
}

// TestScheduledReportRepository_ClaimIsExclusiveThenIdempotent mirrors
// TestClusterLock_MutualExclusion for the digest idempotency store: Claim
// must be the exclusive "was this the first claim" signal Postgres's own
// ON CONFLICT DO NOTHING guarantees, not something a fake could get subtly
// wrong (e.g. by not being atomic under concurrent callers).
func TestScheduledReportRepository_ClaimIsExclusiveThenIdempotent(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	reports := pg.NewScheduledReportRepository(pool)

	chatID := common.ChatID{Value: -783}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	if claimed, err := reports.Claimed(ctx, chatID, "monthly", "2026-09"); err != nil || claimed {
		t.Fatalf("expected unclaimed initially, got %v, err=%v", claimed, err)
	}

	const attempts = 8
	results := make(chan bool, attempts)
	for i := 0; i < attempts; i++ {
		go func() {
			ok, err := reports.Claim(ctx, chatID, "monthly", "2026-09")
			if err != nil {
				t.Error(err)
				results <- false
				return
			}
			results <- ok
		}()
	}
	successes := 0
	for i := 0; i < attempts; i++ {
		if <-results {
			successes++
		}
	}
	if successes != 1 {
		t.Fatalf("expected exactly one of %d concurrent Claim calls to succeed, got %d", attempts, successes)
	}

	if claimed, err := reports.Claimed(ctx, chatID, "monthly", "2026-09"); err != nil || !claimed {
		t.Fatalf("expected Claimed to report true after a successful Claim, got %v, err=%v", claimed, err)
	}
	// A different report_type/period_key for the same chat is independent.
	if claimed, err := reports.Claimed(ctx, chatID, "annual", "2026"); err != nil || claimed {
		t.Fatalf("expected a different report type/period to remain unclaimed, got %v, err=%v", claimed, err)
	}
}

// TestChatRepository_MigrateChatIDCascadesEverywhere is the regression test
// for Telegram's basic-group -> supergroup migration: MigrateChatID must
// rename the chat's id everywhere in one shot — including through the
// chat_moderator -> chat_moderator_permission transitive foreign key —
// which only a real Postgres (enforcing the actual ON UPDATE CASCADE
// constraints from migration 0025) can verify; a fake repository would
// just simulate "it worked" without ever exercising the constraints.
func TestChatRepository_MigrateChatIDCascadesEverywhere(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)

	oldID := common.ChatID{Value: -100900001}
	newID := common.ChatID{Value: -100900002}
	manager := common.UserID{Value: 1}
	moderator := common.UserID{Value: 2}

	if _, err := chats.Save(ctx, chat.Settings{ChatID: oldID, Title: "Migrating Group", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.RecordManaged(ctx, oldID, manager); err != nil {
		t.Fatal(err)
	}
	if err := chats.AddModerator(ctx, chat.Moderator{ChatID: oldID, UserID: moderator, AppointedBy: manager, Permissions: chat.PresetContent()}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Migration Test Event", ExternalID: "migrate-event-1", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	if err := chats.SaveEventTopic(ctx, chat.EventTopic{ChatID: oldID, EventID: event.ID, TopicID: 7}); err != nil {
		t.Fatal(err)
	}

	if err := chats.MigrateChatID(ctx, oldID, newID); err != nil {
		t.Fatal(err)
	}

	if settings, err := chats.Find(ctx, oldID); err != nil || settings != nil {
		t.Fatalf("expected the old id to no longer exist, got %+v, err=%v", settings, err)
	}
	settings, err := chats.Find(ctx, newID)
	if err != nil || settings == nil || settings.Title != "Migrating Group" {
		t.Fatalf("expected the new id to hold the migrated chat, got %+v, err=%v", settings, err)
	}

	managed, err := chats.ManagedChats(ctx, manager)
	if err != nil {
		t.Fatal(err)
	}
	if len(managed) != 1 || managed[0].ChatID != newID {
		t.Fatalf("expected exactly one managed chat under the new id, got %+v", managed)
	}

	isMod, err := chats.IsModerator(ctx, newID, moderator)
	if err != nil || !isMod {
		t.Fatalf("expected the moderator row to have followed the migration, isMod=%v err=%v", isMod, err)
	}
	perms, err := chats.ModeratorPermissions(ctx, newID, moderator)
	if err != nil {
		t.Fatal(err)
	}
	if !chat.HasPermission(perms, chat.PermissionManageEvents) || !chat.HasPermission(perms, chat.PermissionManageMatches) {
		// This is the transitive hop: chat_moderator_permission references
		// chat_moderator, not telegram_chat, so it only survives if THAT
		// foreign key also cascades.
		t.Fatalf("expected the moderator's permissions to have survived via the transitive cascade, got %v", perms)
	}

	topicID, err := chats.EventTopic(ctx, newID, event.ID)
	if err != nil || topicID == nil || *topicID != 7 {
		t.Fatalf("expected the event topic binding to have followed the migration, got %v, err=%v", topicID, err)
	}
}

// TestChatRepository_MigrateChatIDDeletesOldRowWhenNewIDAlreadyExists covers
// the race where the bot was somehow already contacted under the new id
// before the migration service message arrived: the new id's row is
// already the source of truth, so the old id's orphaned row is dropped
// rather than the migration failing on a duplicate key.
func TestChatRepository_MigrateChatIDDeletesOldRowWhenNewIDAlreadyExists(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)

	oldID := common.ChatID{Value: -100900003}
	newID := common.ChatID{Value: -100900004}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: oldID, Title: "Old", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: newID, Title: "Already Migrated", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}

	if err := chats.MigrateChatID(ctx, oldID, newID); err != nil {
		t.Fatal(err)
	}
	if settings, err := chats.Find(ctx, oldID); err != nil || settings != nil {
		t.Fatalf("expected the old id's row to be deleted, got %+v, err=%v", settings, err)
	}
	settings, err := chats.Find(ctx, newID)
	if err != nil || settings == nil || settings.Title != "Already Migrated" {
		t.Fatalf("expected the new id's existing row to be left untouched, got %+v, err=%v", settings, err)
	}
}

// A message that exhausts its retries disappears from every other query
// here, which is exactly why the operator view and the replay have to work
// against the real schema — nothing else would ever notice them again.
func TestOutbox_DeadLettersAreVisibleAndReplayable(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)

	id, err := outbox.Enqueue(ctx, "TELEGRAM_CHAT", "-1:recap", "telegram.result-recap", `{"chatId":-1}`)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var occurredAt time.Time
	for _, m := range pending {
		if m.ID == id {
			occurredAt = m.OccurredAt
		}
	}
	if occurredAt.IsZero() {
		t.Fatal("expected the new message to be pending")
	}

	// Burn the whole retry budget the way a permanently failing publisher
	// would.
	for i := 0; i < common.OutboxMaxAttempts; i++ {
		if err := outbox.Failed(ctx, id, occurredAt, "chat not found"); err != nil {
			t.Fatal(err)
		}
	}

	groups, err := outbox.DeadLetters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var found *common.DeadLetterGroup
	for i := range groups {
		if groups[i].EventType == "telegram.result-recap" {
			found = &groups[i]
		}
	}
	if found == nil || found.Count < 1 {
		t.Fatalf("expected the exhausted message to show up as a dead letter, got %+v", groups)
	}
	if found.LastError == "" {
		t.Fatal("the operator needs the error that killed it, not just a count")
	}

	count, review, err := outbox.ReplayPreview(ctx)
	if err != nil || count < 1 || len(review) != 32 {
		t.Fatal("missing preview", err)
	}
	if err := outbox.Failed(ctx, id, occurredAt, "retry"); err != nil {
		t.Fatal(err)
	}
	if n, err := outbox.ReplayReviewed(ctx, review); err != nil || n != 0 {
		t.Fatal("stale review", err)
	}
	_, second, err := outbox.ReplayPreview(ctx)
	if err != nil || second == review {
		t.Fatal("missing changed row revision", err)
	}
	extra, err := outbox.Enqueue(ctx, "TELEGRAM_CHAT", "-1:other", "telegram.result-recap", `{"chatId":-1}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = pool.Exec(ctx, "UPDATE outbox_event SET attempts=$1 WHERE id=$2", common.OutboxMaxAttempts, extra); err != nil {
		t.Fatal(err)
	}
	if n, e := outbox.ReplayReviewed(ctx, second); e != nil || n != 0 {
		t.Fatal("new arrival replayed", e)
	}
	count++
	_, fresh, err := outbox.ReplayPreview(ctx)
	if err != nil || fresh == review {
		t.Fatal("missing new revision", err)
	}
	type result struct {
		n   int
		err error
	}
	results := make(chan result, 6)
	for range 6 {
		go func() { n, e := pg.NewOutbox(pool).ReplayReviewed(ctx, fresh); results <- result{n, e} }()
	}
	replayed := 0
	for range 6 {
		res := <-results
		if res.err != nil {
			t.Fatal(res.err)
		}
		replayed += res.n
	}
	if replayed != count {
		t.Fatal("concurrent release count", replayed, count)
	}
	if n, e := outbox.ReplayReviewed(ctx, fresh); e != nil || n != 0 {
		t.Fatal("repeated confirmation", e)
	}

	after, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var back bool
	for _, m := range after {
		if m.ID == id {
			back = true
		}
	}
	if !back {
		t.Fatal("a replayed message must be selectable for delivery again")
	}
}

// The Ideas channel's rate limits are computed from what this table
// stores, so the two reads behind them have to work against the real
// schema: what has this person tried lately, and have they sent this exact
// idea before.
func TestFeedbackRepository_RecordsAttemptsAndFindsDuplicates(t *testing.T) {
	pool, ctx := newTestPool(t)
	repo := pg.NewFeedbackRepository(pool)
	userID := common.UserID{Value: 4242}
	now := time.Now().UTC()

	suggestion := &feedback.Suggestion{
		ID: common.NewRequestID(), UserID: userID,
		Text: "Добавьте статистику по картам", Fingerprint: feedback.Fingerprint("Добавьте статистику по картам"),
		CreatedAt: now,
	}
	if err := repo.RecordAttempt(ctx, feedback.Attempt{UserID: userID, Outcome: feedback.OutcomeAccepted, CreatedAt: now}, suggestion); err != nil {
		t.Fatal(err)
	}
	// A refusal is recorded too — it is what the flood threshold counts.
	if err := repo.RecordAttempt(ctx, feedback.Attempt{UserID: userID, Outcome: feedback.OutcomeTooLong, CreatedAt: now}, nil); err != nil {
		t.Fatal(err)
	}

	attempts, err := repo.RecentAttempts(ctx, userID, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 2 {
		t.Fatalf("expected both attempts, got %+v", attempts)
	}
	var accepted, refused int
	for _, a := range attempts {
		switch a.Outcome {
		case feedback.OutcomeAccepted:
			accepted++
		case feedback.OutcomeTooLong:
			refused++
		}
	}
	if accepted != 1 || refused != 1 {
		t.Fatalf("outcomes did not round-trip: %+v", attempts)
	}

	dupe, err := repo.HasFingerprint(ctx, userID, suggestion.Fingerprint, now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if !dupe {
		t.Fatal("expected the stored idea to be recognized as already sent")
	}
	other, err := repo.HasFingerprint(ctx, userID, feedback.Fingerprint("что-то совсем другое"), now.Add(-time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if other {
		t.Fatal("a different idea must not look like a duplicate")
	}
	// Yesterday's copy doesn't block today's send.
	stale, err := repo.HasFingerprint(ctx, userID, suggestion.Fingerprint, now.Add(time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	if stale {
		t.Fatal("the duplicate check has to respect its window")
	}
}

// Teams are per game, and so are the rankings that may be attached to
// them: the ranking sync asks for the games its feed covers, and this is
// the query that has to honour that.
func TestEnrichmentRepository_ListTeamsFiltersByGame(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	enrich := pg.NewEnrichmentRepository(pool)

	cs2Event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "CS Cup", ExternalID: "cs-cup", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	dotaEvent := competition.Event{ID: common.NewEventID(), Game: competition.GameDota2, Name: "Dota Cup", ExternalID: "dota-cup", Status: competition.EventUpcoming, Provider: "PANDASCORE"}
	for _, e := range []competition.Event{cs2Event, dotaEvent} {
		if _, err := catalog.SaveEvent(ctx, e); err != nil {
			t.Fatal(err)
		}
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	// The same organisation in both games, which is exactly the case that
	// used to produce a wrong ranking.
	cs2Team := competition.Team{ID: common.NewTeamID(), Name: "BetBoom Team", ExternalID: "bb-cs2"}
	dotaTeam := competition.Team{ID: common.NewTeamID(), Name: "BetBoom Team", ExternalID: "bb-dota"}
	other := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "spirit-cs2"}
	if _, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: cs2Event.ID, ExternalID: "cs-m1", Status: competition.MatchNotStarted,
		Format: format, FirstTeam: &cs2Team, SecondTeam: &other,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: dotaEvent.ID, ExternalID: "dota-m1", Status: competition.MatchNotStarted,
		Format: format, FirstTeam: &dotaTeam, SecondTeam: &competition.Team{ID: common.NewTeamID(), Name: "Falcons", ExternalID: "falcons-dota"},
	}); err != nil {
		t.Fatal(err)
	}

	cs2Teams, err := enrich.ListTeams(ctx, competition.GameCS2)
	if err != nil {
		t.Fatal(err)
	}
	found := map[common.TeamID]bool{}
	for _, team := range cs2Teams {
		found[team.ID] = true
	}
	if !found[cs2Team.ID] {
		t.Fatal("expected the Counter-Strike team in a CS2-scoped listing")
	}
	if found[dotaTeam.ID] {
		t.Fatal("a Dota 2 team must never be offered to a Counter-Strike ranking feed")
	}

	all, err := enrich.ListTeams(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(all) <= len(cs2Teams) {
		t.Fatalf("an unscoped listing still returns every team, got %d vs %d", len(all), len(cs2Teams))
	}
}

// The reader's own timezone: absent until they choose one, and then
// exactly what they chose.
func TestChatRepository_UserTimezoneRoundTrips(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	userID := common.UserID{Value: 5150}

	zone, err := chats.UserTimezone(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if zone != nil {
		t.Fatalf("a person who never chose has no zone of their own, got %v", *zone)
	}

	if err := chats.SetUserTimezone(ctx, userID, "Europe/Berlin"); err != nil {
		t.Fatal(err)
	}
	zone, err = chats.UserTimezone(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if zone == nil || *zone != "Europe/Berlin" {
		t.Fatalf("zone = %v, want Europe/Berlin", zone)
	}

	// Clearing it puts them back on the chat's zone rather than on UTC.
	if err := chats.SetUserTimezone(ctx, userID, ""); err != nil {
		t.Fatal(err)
	}
	zone, err = chats.UserTimezone(ctx, userID)
	if err != nil {
		t.Fatal(err)
	}
	if zone != nil {
		t.Fatalf("expected the choice to be cleared, got %v", *zone)
	}
}

// Holding a message and failing to deliver it are different things in the
// schema too: Defer moves the next attempt without spending one.
func TestOutbox_DeferHoldsWithoutSpendingAnAttempt(t *testing.T) {
	pool, ctx := newTestPool(t)
	outbox := pg.NewOutbox(pool)

	id, err := outbox.Enqueue(ctx, "TELEGRAM_CHAT", "-1:big-event", "telegram.big-event-discovered", `{"chatId":-1}`)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	var occurredAt time.Time
	for _, m := range pending {
		if m.ID == id {
			occurredAt = m.OccurredAt
		}
	}
	if occurredAt.IsZero() {
		t.Fatal("expected the message to be pending")
	}

	if err := outbox.Defer(ctx, id, occurredAt, time.Now().Add(6*time.Hour)); err != nil {
		t.Fatal(err)
	}

	after, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range after {
		if m.ID == id {
			t.Fatal("a held message must not be selected for delivery before its time")
		}
	}
	// And it is still unspent: a nine-hour night must not cost nine
	// attempts, or the retry budget would run out before morning.
	var attempts int
	if err := pool.QueryRow(ctx, `SELECT attempts FROM outbox_event WHERE id = $1`, id).Scan(&attempts); err != nil {
		t.Fatal(err)
	}
	if attempts != 0 {
		t.Fatalf("attempts = %d, want the hold to have cost none", attempts)
	}
}

// The game filter has to reach the SQL, and it has to compose with a date
// range rather than fight it for placeholders — hand-numbered $2/$3 is
// exactly what would break there.
func TestScoringRepository_LeaderboardNarrowsToOneGame(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	playedAt := time.Now().UTC().Add(-2 * time.Hour)
	chatID := common.ChatID{Value: -200796}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Two games", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	var options []prediction.Option
	for i, score := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: score})
	}
	player := common.UserID{Value: 8401}

	// One finished match per game, each worth a different number of points
	// so the two slices can't be confused for one another.
	seed := func(game competition.GameCode, external string, points int) {
		event := competition.Event{
			ID: common.NewEventID(), Game: game, Name: string(game) + " Cup",
			ExternalID: external + "-event", Status: competition.EventRunning, Provider: "PANDASCORE",
		}
		if _, err := catalog.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		score := competition.MatchScore{First: 2, Second: 0}
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: external + "-match",
			FirstTeam:   &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: external + "-a"},
			SecondTeam:  &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: external + "-b"},
			ScheduledAt: &playedAt, ActualStartedAt: &playedAt, Status: competition.MatchFinished,
			Format: format, Score: &score,
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := external + "-poll"
		messageID := int64(len(external))
		saved, err := predictions.SavePoll(ctx, prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
			TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
			Options: options, Status: prediction.PollClosed, ClosesAt: playedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{PollID: saved.ID, UserID: player, OptionIndex: 0, DisplayName: "Player", VotedAt: playedAt.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if err := scoringRepo.ReplaceAwards(ctx, saved.ID, []scoring.Award{{
			PollID: saved.ID, UserID: player,
			Points: points, Kind: scoring.AwardExactScore, AwardedAt: playedAt,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	seed(competition.GameCS2, "cs2", 3)
	seed(competition.GameDota2, "dota", 5)

	points := func(period scoring.StatsPeriod) int {
		rows, err := scoringRepo.Leaderboard(ctx, chatID, period)
		if err != nil {
			t.Fatal(err)
		}
		sum := 0
		for _, row := range rows {
			sum += row.Points
		}
		return sum
	}

	if got := points(scoring.AllTime()); got != 8 {
		t.Fatalf("the unfiltered board = %d points, want both games (8)", got)
	}
	if got := points(scoring.AllTime().ForGame(competition.GameCS2)); got != 3 {
		t.Fatalf("the CS2 board = %d points, want 3", got)
	}
	if got := points(scoring.AllTime().ForGame(competition.GameDota2)); got != 5 {
		t.Fatalf("the Dota 2 board = %d points, want 5", got)
	}
	// Composed with a date range — the case that needs the placeholders to
	// be numbered as they are appended rather than assumed.
	if got := points(scoring.ForYear(playedAt.Year()).ForGame(competition.GameDota2)); got != 5 {
		t.Fatalf("this year's Dota 2 board = %d points, want 5", got)
	}
}

// TestScoringRepository_LeaderboardCountsRealLosses guards against a
// regression where correct_count was derived from the votes row instead of
// the score_award join, which silently made every miss count as a win (the
// leaderboard, and everything downstream of CorrectPredictions/Predictions,
// always showed zero losses regardless of how many predictions actually
// missed).
func TestScoringRepository_LeaderboardCountsRealLosses(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	playedAt := time.Now().UTC().Add(-3 * time.Hour)
	chatID := common.ChatID{Value: -200797}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Losses", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	var options []prediction.Option
	for i, score := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: score})
	}
	event := competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "Loss Cup",
		ExternalID: "loss-event", Status: competition.EventRunning, Provider: "PANDASCORE",
	}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	player := common.UserID{Value: 8402}

	// seedMatch saves one finished match+poll+vote, awarding points only
	// when won is true — a false vote never gets a score_award row, exactly
	// like a real miss.
	seedMatch := func(external string, won bool) {
		score := competition.MatchScore{First: 2, Second: 0}
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: external + "-match",
			FirstTeam:   &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: external + "-a"},
			SecondTeam:  &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: external + "-b"},
			ScheduledAt: &playedAt, ActualStartedAt: &playedAt, Status: competition.MatchFinished,
			Format: format, Score: &score,
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := external + "-poll"
		messageID := int64(len(external))
		saved, err := predictions.SavePoll(ctx, prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
			TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
			Options: options, Status: prediction.PollClosed, ClosesAt: playedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{PollID: saved.ID, UserID: player, OptionIndex: 0, DisplayName: "Player", VotedAt: playedAt.Add(-time.Minute)}); err != nil {
			t.Fatal(err)
		}
		if !won {
			return
		}
		if err := scoringRepo.ReplaceAwards(ctx, saved.ID, []scoring.Award{{
			PollID: saved.ID, UserID: player,
			Points: 3, Kind: scoring.AwardExactScore, AwardedAt: playedAt,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	seedMatch("win", true)
	seedMatch("loss", false)

	standings, err := scoringRepo.Leaderboard(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatal(err)
	}
	if len(standings) != 1 {
		t.Fatalf("expected 1 standing, got %d: %+v", len(standings), standings)
	}
	s := standings[0]
	losses := s.Predictions - s.CorrectPredictions
	if s.Predictions != 2 || s.CorrectPredictions != 1 || losses != 1 {
		t.Fatalf("unexpected standing: %+v (losses=%d), want Predictions=2 CorrectPredictions=1 losses=1", s, losses)
	}
}

// TestScoringRepository_LeaderboardCountsMedals guards the per-chat medal
// counts (formerly a win-only ⭐N badge): each user's gold/silver/bronze
// count must reflect the tournaments they finished dense rank
// 1/2/3 in, not everyone who merely participated.
func TestScoringRepository_LeaderboardCountsMedals(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	playedAt := time.Now().UTC().Add(-time.Hour)
	chatID := common.ChatID{Value: -200798}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Wins", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	var options []prediction.Option
	for i, score := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: score})
	}
	alex := common.UserID{Value: 8501}
	bob := common.UserID{Value: 8502}
	carl := common.UserID{Value: 8503}

	// seedEvent gives one tournament a single finished match, then awards
	// exact-score points to each of alex/bob/carl (0 skips that user
	// entirely) so their per-event dense rank is deterministic.
	seedEvent := func(external string, alexPoints, bobPoints, carlPoints int) {
		event := competition.Event{
			ID: common.NewEventID(), Game: competition.GameCS2, Name: external + " Cup",
			ExternalID: external + "-event", Status: competition.EventRunning, Provider: "PANDASCORE",
		}
		if _, err := catalog.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		score := competition.MatchScore{First: 2, Second: 0}
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: external + "-match",
			FirstTeam:   &competition.Team{ID: common.NewTeamID(), Name: "A", ExternalID: external + "-a"},
			SecondTeam:  &competition.Team{ID: common.NewTeamID(), Name: "B", ExternalID: external + "-b"},
			ScheduledAt: &playedAt, ActualStartedAt: &playedAt, Status: competition.MatchFinished,
			Format: format, Score: &score,
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := external + "-poll"
		messageID := int64(len(external))
		saved, err := predictions.SavePoll(ctx, prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
			TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
			Options: options, Status: prediction.PollClosed, ClosesAt: playedAt,
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, u := range []struct {
			id   common.UserID
			name string
		}{{alex, "Alex"}, {bob, "Bob"}, {carl, "Carl"}} {
			if err := predictions.SaveVote(ctx, prediction.Vote{PollID: saved.ID, UserID: u.id, OptionIndex: 0, DisplayName: u.name, VotedAt: playedAt.Add(-time.Minute)}); err != nil {
				t.Fatal(err)
			}
		}
		var awards []scoring.Award
		for id, points := range map[common.UserID]int{alex: alexPoints, bob: bobPoints, carl: carlPoints} {
			if points > 0 {
				awards = append(awards, scoring.Award{PollID: saved.ID, UserID: id, Points: points, Kind: scoring.AwardExactScore, AwardedAt: playedAt})
			}
		}
		if err := scoringRepo.ReplaceAwards(ctx, saved.ID, awards); err != nil {
			t.Fatal(err)
		}
		if external != "ongoing" {
			event.Status = competition.EventFinished
			if _, err := catalog.SaveEvent(ctx, event); err != nil {
				t.Fatal(err)
			}
			board, err := scoringRepo.Leaderboard(ctx, chatID, scoring.ForEvent(event.ID))
			if err != nil {
				t.Fatal(err)
			}
			if err := scoringRepo.AwardMedals(ctx, chatID, event.ID, board, playedAt); err != nil {
				t.Fatal(err)
			}
		}

	}
	// First tournament: Alex gold, Bob silver, Carl bronze.
	// Second tournament: Bob gold, Carl silver, Alex bronze.
	seedEvent("first", 3, 2, 1)
	seedEvent("second", 1, 3, 2)
	seedEvent("ongoing", 3, 2, 1)

	standings, err := scoringRepo.Leaderboard(ctx, chatID, scoring.AllTime())
	if err != nil {
		t.Fatal(err)
	}
	byUser := map[common.UserID]scoring.UserStanding{}
	for _, s := range standings {
		byUser[s.UserID] = s
	}
	if got := byUser[alex]; got.GoldMedals != 1 || got.SilverMedals != 0 || got.BronzeMedals != 1 {
		t.Fatalf("alex medals = gold=%d silver=%d bronze=%d, want gold=1 silver=0 bronze=1: %+v", got.GoldMedals, got.SilverMedals, got.BronzeMedals, standings)
	}
	if got := byUser[bob]; got.GoldMedals != 1 || got.SilverMedals != 1 || got.BronzeMedals != 0 {
		t.Fatalf("bob medals = gold=%d silver=%d bronze=%d, want gold=1 silver=1 bronze=0: %+v", got.GoldMedals, got.SilverMedals, got.BronzeMedals, standings)
	}
	if got := byUser[carl]; got.GoldMedals != 0 || got.SilverMedals != 1 || got.BronzeMedals != 1 {
		t.Fatalf("carl medals = gold=%d silver=%d bronze=%d, want gold=0 silver=1 bronze=1: %+v", got.GoldMedals, got.SilverMedals, got.BronzeMedals, standings)
	}
	personal, err := scoringRepo.UserStats(ctx, alex, scoring.AllTime())
	if err != nil || personal.GoldMedals != 1 || personal.BronzeMedals != 1 {
		t.Fatalf("personal medals %+v %v", personal, err)
	}
	if _, err := pool.Exec(ctx, `UPDATE event_medal SET awarded_at=$1`, playedAt.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	monthly, err := scoringRepo.Leaderboard(ctx, chatID, scoring.ForMonth(playedAt.Year(), playedAt.Month()))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range monthly {
		if row.GoldMedals+row.SilverMedals+row.BronzeMedals != 0 {
			t.Fatalf("future medal in current month %+v", row)
		}
	}
	personal, err = scoringRepo.UserStats(ctx, alex, scoring.ForMonth(playedAt.Year(), playedAt.Month()))
	if err != nil || personal.GoldMedals+personal.SilverMedals+personal.BronzeMedals != 0 {
		t.Fatalf("personal medal period %+v %v", personal, err)
	}

}

// Crests come from two places and are kept in two columns: the match
// provider's (every game, arriving with the ordinary sync) and HLTV's
// ranking (Counter-Strike, ranked teams only). Which one is shown is a
// preference, so neither write may clobber the other.
func TestCompetitionRepository_TeamCrestsFromBothSources(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	enrich := pg.NewEnrichmentRepository(pool)

	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Crest Cup",
		ExternalID: "crest-event", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	ranked := competition.Team{ID: common.NewTeamID(), Name: "Vitality", ExternalID: "crest-vit",
		LogoURL: "https://cdn-api.pandascore.co/vitality.png"}
	unranked := competition.Team{ID: common.NewTeamID(), Name: "Qualifier Five", ExternalID: "crest-five",
		LogoURL: "https://cdn-api.pandascore.co/five.png"}
	if _, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "crest-match",
		Status: competition.MatchNotStarted, Format: format, FirstTeam: &ranked, SecondTeam: &unranked,
	}); err != nil {
		t.Fatal(err)
	}

	// HLTV's ranking then adds its own picture and its own country for the
	// ranked team. Both travel together: they come from the same feed row.
	if err := enrich.SetRankingAppearance(ctx, ranked.ID, enrichment.SourceHLTV,
		"https://img-cdn.hltv.org/vitality.png", "FR"); err != nil {
		t.Fatal(err)
	}
	// A source that isn't HLTV must not write into HLTV's columns.
	if err := enrich.SetRankingAppearance(ctx, unranked.ID, enrichment.SourceValveVRS,
		"https://example.invalid/vrs.png", "SE"); err != nil {
		t.Fatal(err)
	}

	teams, err := catalog.TeamsForGame(ctx, competition.GameCS2, 50)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]competition.Team{}
	for _, team := range teams {
		byName[team.Name] = team
	}
	named, err := catalog.NamedTeamsForGame(ctx, competition.GameCS2, []string{"vitality"})
	if err != nil || len(named) != 1 || named[0].Name != "Vitality" {
		t.Fatalf("named team lookup: %+v %v", named, err)
	}
	wrongGame, err := catalog.NamedTeamsForGame(ctx, competition.GameDota2, []string{"vitality"})
	if err != nil || len(wrongGame) != 0 {
		t.Fatalf("named lookup leaked another game: %+v %v", wrongGame, err)
	}
	vit, five := byName["Vitality"], byName["Qualifier Five"]
	if vit.LogoURL != "https://cdn-api.pandascore.co/vitality.png" || vit.HLTVLogoURL != "https://img-cdn.hltv.org/vitality.png" {
		t.Fatalf("expected both crests side by side, got %+v", vit)
	}
	if five.HLTVLogoURL != "" {
		t.Fatalf("Valve's feed publishes no crest and must not write one, got %q", five.HLTVLogoURL)
	}
	// The preference picks, and falls back for the teams HLTV never ranked.
	if vit.LogoFor(true) != vit.HLTVLogoURL || vit.LogoFor(false) != vit.LogoURL {
		t.Fatalf("LogoFor ignored the preference: %+v", vit)
	}
	if five.LogoFor(true) != five.LogoURL {
		t.Fatalf("an unranked team must keep the provider's crest, got %q", five.LogoFor(true))
	}
	// The flag follows the same rule as the crest, on its own switch: a
	// chat may well want the provider's picture with HLTV's country.
	if vit.HLTVLocation != "FR" {
		t.Fatalf("HLTV's country was not stored: %+v", vit)
	}
	if five.HLTVLocation != "" {
		t.Fatalf("a non-HLTV source wrote into HLTV's country column: %q", five.HLTVLocation)
	}
	if vit.LocationFor(true) != "FR" {
		t.Fatalf("LocationFor ignored the preference: %+v", vit)
	}

	// A crest-only refresh must not blank the country it stored last week.
	if err := enrich.SetRankingAppearance(ctx, ranked.ID, enrichment.SourceHLTV,
		"https://img-cdn.hltv.org/vitality-2.png", ""); err != nil {
		t.Fatal(err)
	}
	refreshed, err := catalog.TeamsForGame(ctx, competition.GameCS2, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, team := range refreshed {
		if team.ID == ranked.ID && team.HLTVLocation != "FR" {
			t.Fatalf("a crest-only refresh erased the country: %+v", team)
		}
	}

	// A later match sync that carries no crest must not erase the stored one.
	if _, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "crest-match-2",
		Status: competition.MatchNotStarted, Format: format,
		FirstTeam:  &competition.Team{ID: ranked.ID, Name: ranked.Name, ExternalID: ranked.ExternalID},
		SecondTeam: &unranked,
	}); err != nil {
		t.Fatal(err)
	}
	after, err := catalog.TeamsForGame(ctx, competition.GameCS2, 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, team := range after {
		if team.ID == ranked.ID && (team.LogoURL == "" || team.HLTVLogoURL == "") {
			t.Fatalf("a sync without crests erased the stored ones: %+v", team)
		}
	}
}

// Mini App access is an access grant: closed until somebody opens it,
// recorded with who decided, and not reopened by asking twice.
func TestChatRepository_MiniAppAccessLifecycle(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	person := common.UserID{Value: 9001}
	operator := common.UserID{Value: 9002}
	now := time.Now().UTC()

	access, err := chats.MiniAppAccess(ctx, person)
	if err != nil {
		t.Fatal(err)
	}
	if access != nil {
		t.Fatalf("nobody has access until they are given it, got %+v", access)
	}

	type result struct {
		created bool
		err     error
	}
	attempts := make(chan result, 8)
	for range 8 {
		go func() {
			created, err := pg.NewChatRepository(pool).RequestMiniAppAccess(ctx, person, now)
			attempts <- result{created, err}
		}()
	}
	created := 0
	for range 8 {
		r := <-attempts
		if r.err != nil {
			t.Fatal(r.err)
		}
		if r.created {
			created++
		}
	}
	if created != 1 {
		t.Fatalf("created %d access requests", created)
	}
	if ok, err := chats.RequestMiniAppAccess(ctx, person, now.Add(time.Hour)); err != nil || ok {
		t.Fatal("request reopened", err)
	}
	access, err = chats.MiniAppAccess(ctx, person)
	if err != nil {
		t.Fatal(err)
	}
	// The point is that the second ask did not reset the first, not that
	// the timestamp round-trips to the nanosecond: Postgres stores
	// microseconds, so equality here is a flake waiting for a machine
	// whose clock has a finer tail than the last one's.
	if access == nil || access.Status != chat.MiniAppPending {
		t.Fatalf("access = %+v, want a pending request", access)
	}
	if !access.RequestedAt.Before(now.Add(time.Hour)) {
		t.Fatalf("requested at %s, want the first request preserved rather than the later one", access.RequestedAt)
	}

	pending, err := chats.PendingMiniAppRequests(ctx, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	var listed bool
	for _, row := range pending {
		if row.UserID == person {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("expected the request in the pending list, got %+v", pending)
	}

	nextPerson := common.UserID{Value: 9004}
	cursor := &chat.MiniAppRequestCursor{RequestedAt: access.RequestedAt, UserID: person}
	if _, err := chats.RequestMiniAppAccess(ctx, nextPerson, cursor.RequestedAt); err != nil {
		t.Fatal(err)
	}

	if decided, err := chats.DecidePendingMiniAppAccess(ctx, person, chat.MiniAppGranted, operator, now.Add(2*time.Hour)); err != nil || !decided {
		t.Fatalf("approve pending request: decided=%v error=%v", decided, err)
	}
	if decided, err := chats.DecidePendingMiniAppAccess(ctx, person, chat.MiniAppDenied, common.UserID{Value: 9003}, now.Add(3*time.Hour)); err != nil || decided {
		t.Fatalf("stale decision: decided=%v error=%v", decided, err)
	}
	access, err = chats.MiniAppAccess(ctx, person)
	if err != nil {
		t.Fatal(err)
	}
	if access.Status != chat.MiniAppGranted || access.DecidedBy == nil || *access.DecidedBy != operator {
		t.Fatalf("access = %+v, want granted and signed by the operator", access)
	}
	after, err := chats.PendingMiniAppRequests(ctx, cursor, 1)
	if err != nil || len(after) != 1 || after[0].UserID != nextPerson {
		t.Fatalf("page after resolved request with a tied timestamp = %+v, %v", after, err)
	}
	if err := chats.DecideMiniAppAccess(ctx, nextPerson, chat.MiniAppGranted, operator, now.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}

	// A decided request leaves the queue.
	pending, err = chats.PendingMiniAppRequests(ctx, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range pending {
		if row.UserID == person {
			t.Fatal("a decided request must not stay in the pending list")
		}
	}

	// Asking again after a decision changes nothing: the decision stands
	// until an operator changes it.
	if _, err := chats.RequestMiniAppAccess(ctx, person, now.Add(3*time.Hour)); err != nil {
		t.Fatal(err)
	}
	access, err = chats.MiniAppAccess(ctx, person)
	if err != nil {
		t.Fatal(err)
	}
	if access.Status != chat.MiniAppGranted {
		t.Fatalf("status = %s, want the decision to stand", access.Status)
	}
}

// The unsettled half of a record: what somebody has riding right now, with
// the broadcast to watch it on. Written against the real schema because
// the stream lives in a JSON column and the language preference lives on
// the chat — two things a fake would quietly get right.
func TestScoringRepository_ActivePredictionsCarryStreamsAndSkipFinishedMatches(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	chatID := common.ChatID{Value: -300100}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Активные", Locale: common.LocaleRU,
		Timezone: chat.DefaultTimezone, Active: true, StreamLanguage: common.LocaleRU}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Active Cup",
		ExternalID: "active-event", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	// A prediction only counts as pending while the chat is still
	// following the tournament and still has the game switched on — see
	// the dropped-tournament case at the end of this test.
	subs := pg.NewSubscriptionRepository(pool)
	if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: chatID, EventID: event.ID,
		SubscribedAt: time.Now(), Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, chatID, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	var options []prediction.Option
	for i, score := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: score})
	}
	player := common.UserID{Value: 7301}
	soon := time.Now().UTC().Add(3 * time.Hour)

	seed := func(external string, status competition.MatchStatus, streams []competition.Stream) {
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: external, Status: status, Format: format,
			FirstTeam:   &competition.Team{ID: common.NewTeamID(), Name: "G2", ExternalID: external + "-a"},
			SecondTeam:  &competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: external + "-b"},
			ScheduledAt: &soon, Streams: streams,
		}
		if status == competition.MatchFinished {
			score := competition.MatchScore{First: 2, Second: 0}
			match.Score = &score
			match.ActualStartedAt = &soon
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := external + "-poll"
		messageID := int64(len(external))
		saved, err := predictions.SavePoll(ctx, prediction.Poll{
			ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
			TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
			Options: options, Status: prediction.PollOpen, ClosesAt: soon,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{PollID: saved.ID, UserID: player,
			OptionIndex: 0, DisplayName: "Player", VotedAt: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	seed("active-upcoming", competition.MatchNotStarted, []competition.Stream{
		{Language: "ru", URL: "https://twitch.tv/major_ru", Main: true, Official: true},
		{Language: "en", URL: "https://twitch.tv/major_en", Official: true},
	})
	seed("active-no-stream", competition.MatchRunning, nil)
	seed("active-finished", competition.MatchFinished, nil)
	seed("active-cancelled-poll", competition.MatchNotStarted, nil)
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET status='CANCELLED' WHERE telegram_poll_id='active-cancelled-poll-poll'"); err != nil {
		t.Fatal(err)
	}

	rows, err := scoringRepo.ActivePredictions(ctx, player, scoring.ActivePredictionsMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 {
		t.Fatalf("expected only eligible unsettled predictions, got %d", len(rows))
	}
	var withStream, withoutStream int
	for _, row := range rows {
		if row.PollMessageID == nil || *row.PollMessageID <= 0 {
			t.Fatalf("published poll message missing: %+v", row)
		}
		if row.PredictedScore.String() == "" {
			t.Fatalf("a prediction without its call is not worth showing: %+v", row)
		}
		if row.Live && row.VotingOpen {
			t.Fatalf("live match still accepts votes: %+v", row)
		}
		switch row.StreamURL {
		case "https://twitch.tv/major_ru":
			withStream++
		case "":
			withoutStream++
		default:
			t.Fatalf("stream = %q, want the chat's own language or none", row.StreamURL)
		}
	}
	if withStream != 1 || withoutStream != 1 {
		t.Fatalf("expected one match with a broadcast and one without, got %d/%d", withStream, withoutStream)
	}

	scoped, err := scoringRepo.ScopedActivePredictions(ctx, player, competition.GameCS2, &chatID, 1)
	if err != nil || len(scoped) != 1 || scoped[0].ChatID != chatID || scoped[0].Game != competition.GameCS2 {
		t.Fatalf("want scoped CS2 row at limit 1, got %+v: %v", scoped, err)
	}
	dota, err := scoringRepo.ScopedActivePredictions(ctx, player, competition.GameDota2, &chatID, 1)
	if err != nil || len(dota) != 0 {
		t.Fatalf("CS2 forecasts leaked into Dota scope: %+v: %v", dota, err)
	}

	// The chat drops the tournament. Nobody in that room is waiting on
	// these polls any more — they will never be settled there or talked
	// about again — so they stop being "what you have riding right now".
	if err := subs.Unsubscribe(ctx, chatID, event.ID); err != nil {
		t.Fatal(err)
	}
	dropped, err := scoringRepo.ActivePredictions(ctx, player, scoring.ActivePredictionsMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(dropped) != 0 {
		t.Fatalf("a dropped tournament still shows %d pending predictions", len(dropped))
	}

	var followedMatch common.MatchID
	var followedTeam common.TeamID
	if err := pool.QueryRow(ctx, `
		SELECT m.id, mt.team_id FROM esport_match m JOIN match_team mt ON mt.match_id=m.id AND mt.position=1
		WHERE m.external_id='active-upcoming'`).Scan(&followedMatch.Value, &followedTeam.Value); err != nil {
		t.Fatal(err)
	}
	targets := pg.NewTargetSubscriptionRepository(pool)
	follow, err := targets.SubscribeTarget(ctx, subscription.TargetSubscription{
		ChatID: chatID, Kind: subscription.TargetTeam, TargetID: followedTeam.Value.String(), SubscribedAt: time.Now(),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := targets.RecordFollowMatch(ctx, follow, followedMatch); err != nil {
		t.Fatal(err)
	}
	followed, err := scoringRepo.ActivePredictions(ctx, player, scoring.ActivePredictionsMax)
	if err != nil || len(followed) != 1 || followed[0].StreamURL != "https://twitch.tv/major_ru" {
		t.Fatalf("want only the match from the team subscription, got %+v: %v", followed, err)
	}
	if err := targets.UnsubscribeTarget(ctx, chatID, follow.Kind, follow.TargetID); err != nil {
		t.Fatal(err)
	}
	followed, err = scoringRepo.ActivePredictions(ctx, player, scoring.ActivePredictionsMax)
	if err != nil || len(followed) != 0 {
		t.Fatalf("unsubscribed team still appears in active predictions: %+v: %v", followed, err)
	}

	// Same for a discipline the chat has switched off.
	if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: chatID, EventID: event.ID,
		SubscribedAt: time.Now(), Active: true}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, chatID, []competition.GameCode{competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	offGame, err := scoringRepo.ActivePredictions(ctx, player, scoring.ActivePredictionsMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(offGame) != 0 {
		t.Fatalf("a switched-off discipline still shows %d pending predictions", len(offGame))
	}
	if err := chats.SetEnabledGames(ctx, chatID, []competition.GameCode{competition.GameCS2, competition.GameDota2}); err != nil {
		t.Fatal(err)
	}
	event = competition.Event{ID: common.NewEventID(), Game: competition.GameDota2, Name: "Dota Cup",
		ExternalID: "active-dota-event", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	if _, err := subs.Subscribe(ctx, subscription.EventSubscription{ChatID: chatID, EventID: event.ID,
		SubscribedAt: time.Now(), Active: true}); err != nil {
		t.Fatal(err)
	}
	soon = soon.Add(time.Hour)
	seed("active-dota-match", competition.MatchPostponed, nil)
	one, err := scoringRepo.ActivePredictions(ctx, player, 1)
	if err != nil || len(one) != 1 || one[0].Game != competition.GameCS2 {
		t.Fatalf("want earlier CS2 match in the unfiltered first result, got %+v: %v", one, err)
	}
	one, err = scoringRepo.ScopedActivePredictions(ctx, player, competition.GameDota2, &chatID, 1)
	if err != nil || len(one) != 1 || one[0].Game != competition.GameDota2 || one[0].Status != competition.MatchPostponed {
		t.Fatalf("game filter must run before limit, got %+v: %v", one, err)
	}
	if _, err := pool.Exec(ctx, "UPDATE esport_match SET scheduled_at=NULL WHERE external_id='active-dota-match'"); err != nil {
		t.Fatal(err)
	}
	undated, err := scoringRepo.ScopedActivePredictions(ctx, player, competition.GameDota2, &chatID, 1)
	if err != nil || len(undated) != 0 {
		t.Fatalf("postponed predictions without a future date must stay hidden: %+v: %v", undated, err)
	}
	if _, err := pool.Exec(ctx, `
		UPDATE match_poll p SET first_team_id=t2.team_id, second_team_id=t1.team_id
		FROM match_team t1 JOIN match_team t2 ON t2.match_id=t1.match_id AND t2.position=2
		WHERE p.match_id=t1.match_id AND t1.position=1 AND p.telegram_poll_id='active-upcoming-poll'
	`); err != nil {
		t.Fatal(err)
	}
	swapped, err := scoringRepo.ActivePredictions(ctx, player, scoring.ActivePredictionsMax)
	if err != nil || len(swapped) != 2 {
		t.Fatalf("reordered participants should stay eligible: %v, %v", swapped, err)
	}
	var checked bool
	for _, row := range swapped {
		if row.StreamURL == "https://twitch.tv/major_ru" {
			checked = true
			want := competition.MatchScore{First: options[0].Score.Second, Second: options[0].Score.First}
			if row.PredictedScore != want || row.FirstTeamName != "G2" || row.SecondTeamName != "NAVI" {
				t.Fatalf("reordered prediction = %+v, want %s", row, want.String())
			}
		}
	}
	if !checked {
		t.Fatal("reordered prediction was absent")
	}
	if _, err := pool.Exec(ctx, `
		UPDATE match_poll p SET second_team_id=other.team_id
		FROM match_team other JOIN esport_match m ON m.id=other.match_id AND m.external_id='active-finished'
		WHERE p.telegram_poll_id='active-upcoming-poll' AND other.position=2
	`); err != nil {
		t.Fatal(err)
	}
	replaced, err := scoringRepo.ActivePredictions(ctx, player, scoring.ActivePredictionsMax)
	if err != nil || len(replaced) != 1 || !replaced[0].Live {
		t.Fatalf("prediction against a replaced opponent remained active: %v, %v", replaced, err)
	}

	if _, err := pool.Exec(ctx, "UPDATE telegram_chat SET active=false WHERE id=$1", chatID.Value); err != nil {
		t.Fatal(err)
	}
	inactive, err := scoringRepo.ActivePredictions(ctx, player, scoring.ActivePredictionsMax)
	if err != nil || len(inactive) != 0 {
		t.Fatalf("inactive chat must not show active predictions: %+v: %v", inactive, err)
	}
}

// Both ranks in a comparison have to come from the same feed.
//
// Valve's standings run to about 390 places and HLTV's to about 100, so a
// team's position means a different thing in each. Taking whichever number
// is smaller — which is what this did at first — compares a top-ten place
// on one scale against a hundred-and-twentieth on the other and calls the
// difference a gap. On production data that mis-sorted a quarter of the
// matches into the wrong bucket.
func TestScoringRepository_RankGapComesFromOneFeed(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	enrich := pg.NewEnrichmentRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)

	chatID := common.ChatID{Value: -770100}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "Ranks", Locale: common.LocaleRU,
		Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Name: "Rank Cup",
		ExternalID: "rank-event", Status: competition.EventRunning, Provider: "PANDASCORE"}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}

	// Two teams both feeds know, ranked so that the smallest number for
	// each comes from a DIFFERENT feed. That is what makes this fixture
	// able to tell the two implementations apart: picking the minimum per
	// team silently reads one side off HLTV and the other off Valve.
	picked := competition.Team{ID: common.NewTeamID(), Name: "Near", ExternalID: "rank-near"}
	other := competition.Team{ID: common.NewTeamID(), Name: "Far", ExternalID: "rank-far"}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	started := time.Now().UTC().Add(-2 * time.Hour)
	score := competition.MatchScore{First: 2, Second: 0}
	match := competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "rank-match",
		Status: competition.MatchFinished, Format: format, FirstTeam: &picked, SecondTeam: &other,
		ScheduledAt: &started, ActualStartedAt: &started, Score: &score,
	}
	if _, err := catalog.SaveMatch(ctx, match); err != nil {
		t.Fatal(err)
	}

	rank := func(v int) *int { return &v }
	for _, r := range []enrichment.TeamRanking{
		{TeamID: picked.ID, Source: enrichment.SourceHLTV, GlobalRank: rank(40), PublishedAt: started},
		{TeamID: other.ID, Source: enrichment.SourceHLTV, GlobalRank: rank(9), PublishedAt: started},
		{TeamID: picked.ID, Source: enrichment.SourceValveVRS, GlobalRank: rank(11), PublishedAt: started},
		{TeamID: other.ID, Source: enrichment.SourceValveVRS, GlobalRank: rank(240), PublishedAt: started},
	} {
		if err := enrich.SaveRanking(ctx, r); err != nil {
			t.Fatal(err)
		}
	}

	player := common.UserID{Value: 7711}
	var options []prediction.Option
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}
	telegramPollID, messageID := "rank-poll", int64(11)
	saved, err := predictions.SavePoll(ctx, prediction.Poll{
		ID: common.NewPollID(), ChatID: chatID, MatchID: match.ID,
		TelegramPollID: &telegramPollID, TelegramMessageID: &messageID,
		Options: options, Status: prediction.PollClosed, ClosesAt: started,
		FirstTeamID: picked.ID, SecondTeamID: other.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Option 0 of a BO3 is 2:0 — backing the first team, which is picked.
	if err := predictions.SaveVote(ctx, prediction.Vote{PollID: saved.ID, UserID: player,
		OptionIndex: 0, DisplayName: "Player", VotedAt: started}); err != nil {
		t.Fatal(err)
	}

	facts, err := scoringRepo.UserPredictionFacts(ctx, player, scoring.PredictionFactsMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(facts) != 1 {
		t.Fatalf("facts = %d, want the one settled prediction", len(facts))
	}
	fact := facts[0]
	if !fact.Ranked() {
		t.Fatal("both teams are ranked by both feeds; this must be readable")
	}
	// HLTV is preferred and ranks both: 9 − 40 = −31, a heavy underdog
	// call. Taking each team's smallest number instead reads the picked
	// side off Valve (11) and the other off HLTV (9), giving −2 and
	// calling the same match even.
	if gap := fact.RankGap(); gap != -31 {
		t.Fatalf("gap = %d, want −31 from HLTV alone — mixing feeds gives −2", gap)
	}
	if bucket := scoring.ClassifyRankGap(fact.RankGap()); bucket != scoring.RankHeavyUnderdog {
		t.Fatalf("bucket = %q, want a heavy underdog call", bucket)
	}
}

// TestEventOfferRepository_ClaimsOncePerPair covers both halves of the
// (chat, tournament) claim against the real schema: the primary key is what
// makes the second claim lose, and UndecidedEvents must answer in the
// caller's own order (the per-run cap spends itself in that order) while
// dropping whatever is already claimed.
func TestEventOfferRepository_ClaimsOncePerPair(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	offers := pg.NewEventOfferRepository(pool)

	chatID := common.ChatID{Value: -777}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: chatID, Title: "C", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	var ids []common.EventID
	for i, name := range []string{"First", "Second", "Third"} {
		event := competition.Event{
			ID: common.NewEventID(), Game: competition.GameCS2, Name: name,
			ExternalID: fmt.Sprintf("offer-e%d", i), Status: competition.EventUpcoming, Provider: "PANDASCORE",
		}
		if _, err := catalog.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, event.ID)
	}

	now := time.Now().UTC().Truncate(time.Millisecond)
	isNew, err := offers.RecordEventOffer(ctx, chatID, ids[1], subscription.EventOffered, now)
	if err != nil {
		t.Fatal(err)
	}
	if !isNew {
		t.Fatal("expected the first claim on a pair to win")
	}
	again, err := offers.RecordEventOffer(ctx, chatID, ids[1], subscription.EventAutoSubscribed, now)
	if err != nil {
		t.Fatal(err)
	}
	if again {
		t.Fatal("expected a second claim on the same pair to lose")
	}

	open, err := offers.UndecidedEvents(ctx, chatID, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(open) != 2 || open[0] != ids[0] || open[1] != ids[2] {
		t.Fatalf("expected the unclaimed pairs in the order asked, got %v", open)
	}

	// Another chat has decided nothing, so every pair is still open for it.
	other := common.ChatID{Value: -778}
	if _, err := chats.Save(ctx, chat.Settings{ChatID: other, Title: "D", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
		t.Fatal(err)
	}
	openForOther, err := offers.UndecidedEvents(ctx, other, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(openForOther) != len(ids) {
		t.Fatalf("a claim must be per chat, got %v", openForOther)
	}
}

// TestRosterRepository_PlayersAndRosters covers the player catalogue against
// the real schema: a player is keyed by the feed's own id (so a nickname
// change keeps the same player), a roster is replaced as a set, a second
// feed's nickname attaches to the player rather than creating another one,
// and a nickname another player already holds is refused instead of being
// reassigned.
func TestRosterRepository_PlayersAndRosters(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	rosters := pg.NewRosterRepository(pool)

	event := competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "Roster Cup",
		ExternalID: "roster-e1", Status: competition.EventUpcoming, Provider: "PANDASCORE",
	}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	navi := competition.Team{ID: common.NewTeamID(), Name: "NAVI", ExternalID: "roster-t1"}
	spirit := competition.Team{ID: common.NewTeamID(), Name: "Spirit", ExternalID: "roster-t2"}
	scheduled := time.Now().UTC().Add(time.Hour)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	if _, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "roster-m1",
		FirstTeam: &navi, SecondTeam: &spirit, ScheduledAt: &scheduled,
		Status: competition.MatchNotStarted, Format: format,
	}); err != nil {
		t.Fatal(err)
	}

	simple, err := rosters.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "ps-1",
		competition.Player{Nickname: "s1mple", FullName: "Oleksandr Kostyliev", Nationality: "UA"})
	if err != nil {
		t.Fatal(err)
	}
	b1t, err := rosters.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "ps-2", competition.Player{Nickname: "b1t"})
	if err != nil {
		t.Fatal(err)
	}

	// A nickname change is the same person: the feed's key decides identity.
	renamed, err := rosters.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "ps-1", competition.Player{Nickname: "s1mple2"})
	if err != nil {
		t.Fatal(err)
	}
	if renamed.ID != simple.ID {
		t.Fatalf("a rename must keep the player id: %v vs %v", renamed.ID, simple.ID)
	}

	if err := rosters.ReplaceRoster(ctx, navi.ID, []competition.RosterMember{
		{Player: renamed, Role: "awp"}, {Player: b1t},
	}); err != nil {
		t.Fatal(err)
	}
	stored, err := rosters.Roster(ctx, navi.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored) != 2 || stored[0].Player.ID != renamed.ID || stored[0].Role != "awp" {
		t.Fatalf("roster not stored in order, got %+v", stored)
	}
	if stored[0].Player.Nickname != "s1mple2" || stored[0].Player.Game != competition.GameCS2 {
		t.Fatalf("roster read back the wrong player details: %+v", stored[0].Player)
	}

	// Replace-the-set: whoever left is off it.
	if err := rosters.ReplaceRoster(ctx, navi.ID, []competition.RosterMember{{Player: b1t}}); err != nil {
		t.Fatal(err)
	}
	after, err := rosters.Roster(ctx, navi.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) != 1 || after[0].Player.ID != b1t.ID {
		t.Fatalf("expected the departed player dropped, got %+v", after)
	}

	// HLTV's nickname attaches to the player the match provider reported.
	claimed, err := rosters.SavePlayerIdentity(ctx, b1t.ID, "HLTV", "b1t", "b1t", "exact_name")
	if err != nil {
		t.Fatal(err)
	}
	if !claimed {
		t.Fatal("expected HLTV's nickname to attach to the player")
	}
	// Re-running the same pairing is idempotent, not a conflict.
	if again, err := rosters.SavePlayerIdentity(ctx, b1t.ID, "HLTV", "b1t", "b1t", "exact_name"); err != nil || !again {
		t.Fatalf("re-pairing the same player must succeed, got %v (%v)", again, err)
	}
	// A namesake must not take it away from them.
	stolen, err := rosters.SavePlayerIdentity(ctx, simple.ID, "HLTV", "b1t", "b1t", "exact_name")
	if err != nil {
		t.Fatal(err)
	}
	if stolen {
		t.Fatal("a nickname already held must not be reassigned to another player")
	}

	found, err := rosters.SearchPlayers(ctx, "1t", 10, []competition.GameCode{competition.GameCS2})
	if err != nil {
		t.Fatal(err)
	}
	if len(found) != 1 || found[0].ID != b1t.ID {
		t.Fatalf("expected the nickname search to find b1t, got %+v", found)
	}
	if none, err := rosters.SearchPlayers(ctx, "1t", 10, nil); err != nil || none != nil {
		t.Fatalf("no games enabled must mean no results, got %+v (%v)", none, err)
	}

	byID, err := rosters.FindPlayer(ctx, b1t.ID)
	if err != nil || byID == nil || byID.Nickname != "b1t" {
		t.Fatalf("expected b1t by id, got %+v (%v)", byID, err)
	}
	if missing, err := rosters.FindPlayer(ctx, common.NewPlayerID()); err != nil || missing != nil {
		t.Fatalf("an unknown player is (nil, nil), got %+v (%v)", missing, err)
	}

	teams, err := rosters.TeamsOfPlayer(ctx, b1t.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(teams) != 1 || teams[0] != navi.ID {
		t.Fatalf("expected b1t on NAVI, got %v", teams)
	}

	// The team read a callback carrying only an id depends on.
	team, err := catalog.FindTeam(ctx, navi.ID)
	if err != nil || team == nil || team.Name != "NAVI" {
		t.Fatalf("expected NAVI by id, got %+v (%v)", team, err)
	}
	if unknown, err := catalog.FindTeam(ctx, common.NewTeamID()); err != nil || unknown != nil {
		t.Fatalf("an unknown team is (nil, nil), got %+v (%v)", unknown, err)
	}
}

// TestCompetitionRepository_FillTeamAppearanceOnlyFillsGaps pins the rule the
// crest fix depends on: the roster sync may fill a crest the match payload
// never carried, but must never replace one already stored — which of the two
// pictures a chat sees is a preference, not a sync job's decision.
func TestCompetitionRepository_FillTeamAppearanceOnlyFillsGaps(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)

	event := competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "Crest Cup",
		ExternalID: "crest-e1", Status: competition.EventUpcoming, Provider: "PANDASCORE",
	}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	// Exactly the shape the live data is in: a country, and no crest at all.
	bare := competition.Team{ID: common.NewTeamID(), Name: "Astralis", ExternalID: "crest-t1", Location: "DK"}
	pictured := competition.Team{
		ID: common.NewTeamID(), Name: "NAVI", ExternalID: "crest-t2", Location: "UA",
		LogoURL: "https://cdn.pandascore.co/from-the-match.png",
	}
	scheduled := time.Now().UTC().Add(time.Hour)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	if _, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "crest-m1",
		FirstTeam: &bare, SecondTeam: &pictured, ScheduledAt: &scheduled,
		Status: competition.MatchNotStarted, Format: format,
	}); err != nil {
		t.Fatal(err)
	}

	if err := catalog.FillTeamAppearance(ctx, bare.ID, "https://cdn.pandascore.co/astralis.png", "DK"); err != nil {
		t.Fatal(err)
	}
	filled, err := catalog.FindTeam(ctx, bare.ID)
	if err != nil || filled == nil {
		t.Fatalf("expected the team back, got %+v (%v)", filled, err)
	}
	if filled.LogoURL != "https://cdn.pandascore.co/astralis.png" {
		t.Fatalf("expected the missing crest filled in, got %q", filled.LogoURL)
	}

	// A crest already stored is the one chats have been seeing: leave it.
	if err := catalog.FillTeamAppearance(ctx, pictured.ID, "https://cdn.pandascore.co/other.png", "PL"); err != nil {
		t.Fatal(err)
	}
	untouched, err := catalog.FindTeam(ctx, pictured.ID)
	if err != nil || untouched == nil {
		t.Fatalf("expected the team back, got %+v (%v)", untouched, err)
	}
	if untouched.LogoURL != "https://cdn.pandascore.co/from-the-match.png" {
		t.Fatalf("a stored crest must not be replaced, got %q", untouched.LogoURL)
	}
	if untouched.Location != "UA" {
		t.Fatalf("a stored country must not be replaced, got %q", untouched.Location)
	}

	// Nothing to say isn't an error, and changes nothing.
	if err := catalog.FillTeamAppearance(ctx, bare.ID, "", ""); err != nil {
		t.Fatal(err)
	}
	same, err := catalog.FindTeam(ctx, bare.ID)
	if err != nil || same == nil || same.LogoURL != "https://cdn.pandascore.co/astralis.png" {
		t.Fatalf("an empty fill must change nothing, got %+v (%v)", same, err)
	}
}

// TestSearch_FindsNamesTheWayPeopleTypeThem is the reported failure, against
// real SQL: a team searched for in Russian and a player searched for by a
// nickname spelled with letters instead of digits both used to return
// nothing, because the query was a substring test over the stored spelling.
func TestSearch_FindsNamesTheWayPeopleTypeThem(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	rosters := pg.NewRosterRepository(pool)

	event := competition.Event{
		ID: common.NewEventID(), Game: competition.GameCS2, Name: "Search Cup",
		ExternalID: "search-e1", Status: competition.EventUpcoming, Provider: "PANDASCORE",
	}
	if _, err := catalog.SaveEvent(ctx, event); err != nil {
		t.Fatal(err)
	}
	spirit := competition.Team{ID: common.NewTeamID(), Name: "Team Spirit", ExternalID: "search-t1"}
	navi := competition.Team{ID: common.NewTeamID(), Name: "Natus Vincere", ExternalID: "search-t2"}
	scheduled := time.Now().UTC().Add(time.Hour)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	if _, err := catalog.SaveMatch(ctx, competition.Match{
		ID: common.NewMatchID(), EventID: event.ID, ExternalID: "search-m1",
		FirstTeam: &spirit, SecondTeam: &navi, ScheduledAt: &scheduled,
		Status: competition.MatchNotStarted, Format: format,
	}); err != nil {
		t.Fatal(err)
	}
	ropz, err := rosters.SavePlayer(ctx, competition.GameCS2, "PANDASCORE", "search-p1",
		competition.Player{Nickname: "r0pz", FullName: "Robin Kool"})
	if err != nil {
		t.Fatal(err)
	}

	games := []competition.GameCode{competition.GameCS2}
	for _, query := range []string{"спирит", "spirit", "Team Spirit", "СПИРИТ"} {
		found, err := catalog.SearchTeams(ctx, query, 10, games)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) == 0 || found[0].ID != spirit.ID {
			t.Fatalf("%q did not find Team Spirit, got %+v", query, found)
		}
	}
	for _, query := range []string{"ropz", "rops", "ропз", "ропс", "r0pz", "Robin"} {
		found, err := rosters.SearchPlayers(ctx, query, 10, games)
		if err != nil {
			t.Fatal(err)
		}
		if len(found) == 0 || found[0].ID != ropz.ID {
			t.Fatalf("%q did not find r0pz, got %+v", query, found)
		}
	}

	// Still discriminating: a different name must not come back.
	if found, err := rosters.SearchPlayers(ctx, "s1mple", 10, games); err != nil || len(found) != 0 {
		t.Fatalf("an unrelated nickname must find nothing, got %+v (%v)", found, err)
	}

	// The backfill fills whatever predates the column, and is idempotent.
	if _, err := pool.Exec(ctx, `UPDATE team SET search_key = '' WHERE id = $1`, spirit.ID.Value); err != nil {
		t.Fatal(err)
	}
	filled, err := rosters.BackfillSearchKeys(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	if filled == 0 {
		t.Fatal("expected the emptied key to be backfilled")
	}
	if again, err := rosters.BackfillSearchKeys(ctx, 100); err != nil || again != 0 {
		t.Fatalf("a second pass has nothing left to do, filled %d (%v)", again, err)
	}
	found, err := catalog.SearchTeams(ctx, "спирит", 10, games)
	if err != nil || len(found) == 0 || found[0].ID != spirit.ID {
		t.Fatalf("after backfill the folded search must work, got %+v (%v)", found, err)
	}
}

// TestMilestoneRepository_ClaimsOnceAndReportsWhatItTook covers the two
// halves against real SQL: the claim that makes a congratulation happen
// exactly once, and the journey figures the congratulation quotes.
func TestMilestoneRepository_ClaimsOnceAndReportsWhatItTook(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	predictions := pg.NewPredictionRepository(pool)
	scoringRepo := pg.NewScoringRepository(pool)
	milestones := pg.NewMilestoneRepository(pool)

	now := time.Date(2026, 9, 28, 12, 0, 0, 0, time.UTC)
	chatID := common.ChatID{Value: -330011}
	other := common.ChatID{Value: -330012}
	for _, c := range []common.ChatID{chatID, other} {
		if _, err := chats.Save(ctx, chat.Settings{ChatID: c, Title: "Milestone chat", Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}); err != nil {
			t.Fatal(err)
		}
	}
	voter := common.UserID{Value: 4242}
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	var options []prediction.Option
	for i, s := range format.PossibleScores() {
		options = append(options, prediction.Option{Index: i, Score: s})
	}

	// Two tournaments, so the "across N tournaments" figure has something to
	// count; three predictions, two of them exactly right.
	seed := func(c common.ChatID, eventName, external string, at time.Time, exact bool) {
		event := competition.Event{
			ID: common.NewEventID(), Game: competition.GameCS2, Name: eventName,
			ExternalID: "ms-" + external, Status: competition.EventRunning, StartsAt: &at, Provider: "PANDASCORE",
		}
		if _, err := catalog.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		score := competition.MatchScore{First: 2, Second: 0}
		match := competition.Match{
			ID: common.NewMatchID(), EventID: event.ID, ExternalID: "ms-m-" + external,
			ScheduledAt: &at, ActualStartedAt: &at, Status: competition.MatchFinished,
			Format: format, Score: &score,
		}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
		telegramPollID := "ms-poll-" + external
		saved, err := predictions.SavePoll(ctx, prediction.Poll{
			ID: common.NewPollID(), ChatID: c, MatchID: match.ID, TelegramPollID: &telegramPollID,
			Options: options, Status: prediction.PollClosed, ClosesAt: at,
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := predictions.SaveVote(ctx, prediction.Vote{
			PollID: saved.ID, UserID: voter, OptionIndex: 0, DisplayName: "Alex", VotedAt: at.Add(-time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		if exact {
			if err := scoringRepo.ReplaceAwards(ctx, saved.ID, []scoring.Award{{
				PollID: saved.ID, UserID: voter, Points: 3, Kind: scoring.AwardExactScore, AwardedAt: at,
			}}); err != nil {
				t.Fatal(err)
			}
		}
	}
	seed(chatID, "First Cup", "a", now.Add(-72*time.Hour), true)
	seed(chatID, "Second Cup", "b", now.Add(-48*time.Hour), true)
	seed(chatID, "Second Cup Again", "c", now.Add(-24*time.Hour), false)
	// Another chat's exact score counts for the person, not for this chat.
	seed(other, "Elsewhere", "d", now.Add(-12*time.Hour), true)

	inChat, err := milestones.ExactCount(ctx, chatID, voter)
	if err != nil {
		t.Fatal(err)
	}
	if inChat != 2 {
		t.Fatalf("exact count in this chat = %d, want 2 (the other chat's must not leak in)", inChat)
	}
	total, err := milestones.UserExactTotal(ctx, voter)
	if err != nil {
		t.Fatal(err)
	}
	if total != 3 {
		t.Fatalf("exact total across chats = %d, want 3", total)
	}

	journey, err := milestones.MilestoneJourney(ctx, chatID, voter, 10)
	if err != nil {
		t.Fatal(err)
	}
	if journey.Predictions != 3 {
		t.Fatalf("predictions = %d, want the 3 finished ones in this chat", journey.Predictions)
	}
	if journey.Events != 3 {
		t.Fatalf("tournaments = %d, want 3", journey.Events)
	}
	if journey.FirstPredictionAt.IsZero() {
		t.Fatal("the journey has no start, so the congratulation can say nothing about how long it took")
	}
	if !journey.PreviousMilestoneAt.IsZero() {
		t.Fatal("there is no earlier milestone yet")
	}

	// The claim: once per (chat, person, milestone), and per chat.
	claimed, err := milestones.ClaimMilestone(ctx, chatID, voter, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	if !claimed {
		t.Fatal("expected the first claim to win")
	}
	again, err := milestones.ClaimMilestone(ctx, chatID, voter, 10, now)
	if err != nil {
		t.Fatal(err)
	}
	if again {
		t.Fatal("a second claim must lose — this is what stops the congratulation repeating")
	}
	if elsewhere, err := milestones.ClaimMilestone(ctx, other, voter, 10, now); err != nil || !elsewhere {
		t.Fatalf("the same milestone in another chat is its own moment, got %v (%v)", elsewhere, err)
	}

	// With one on record, the next milestone's journey can date the last leg.
	next, err := milestones.MilestoneJourney(ctx, chatID, voter, 25)
	if err != nil {
		t.Fatal(err)
	}
	if !next.PreviousMilestoneAt.Equal(now) {
		t.Fatalf("previous milestone = %v, want %v", next.PreviousMilestoneAt, now)
	}

	shelf, err := milestones.UserMilestones(ctx, voter)
	if err != nil {
		t.Fatal(err)
	}
	if len(shelf) != 2 {
		t.Fatalf("the shelf spans every chat, got %+v", shelf)
	}
}

func TestChatImprovementsPersistAndRetireOnlyGroupDelivery(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	settings := chat.Settings{ChatID: common.ChatID{Value: -987}, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true, ResultLeaderboardSize: 15}
	if _, err := chats.Save(ctx, settings); err != nil {
		t.Fatal(err)
	}
	found, err := chats.Find(ctx, settings.ChatID)
	if err != nil {
		t.Fatal(err)
	}
	if found.ResultLeaderboardSize != 15 {
		t.Fatalf("size not persisted: %+v", found)
	}
	outbox := pg.NewOutbox(pool)
	groupID, err := outbox.Enqueue(ctx, "chat", "-987", "telegram.match-result", `{"chatId":-987}`)
	if err != nil {
		t.Fatal(err)
	}
	personalID, err := outbox.Enqueue(ctx, "chat", "-987", "telegram.result-recap", `{"chatId":-987,"userId":7}`)
	if err != nil {
		t.Fatal(err)
	}
	pending, err := outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range pending {
		if m.ID == groupID {
			for i := 0; i < common.OutboxMaxAttempts; i++ {
				if err := outbox.Failed(ctx, m.ID, m.OccurredAt, "chat not found"); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	settings.Active = false
	if _, err := chats.Save(ctx, settings); err != nil {
		t.Fatal(err)
	}
	groups, err := outbox.DeadLetters(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(groups) != 0 {
		t.Fatalf("inactive chat still alerted: %+v", groups)
	}
	replayed, err := replayCurrent(ctx, outbox)
	if err != nil || replayed != 0 {
		t.Fatalf("replay %d, %v", replayed, err)
	}
	pending, err = outbox.Pending(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pending) != 1 || pending[0].ID != personalID {
		t.Fatalf("personal delivery affected: %+v", pending)
	}
	var published, discarded *time.Time
	if err := pool.QueryRow(ctx, `SELECT published_at,discarded_at FROM outbox_event WHERE id=$1`, groupID).Scan(&published, &discarded); err != nil {
		t.Fatal(err)
	}
	if published != nil || discarded == nil {
		t.Fatal("discarded message was marked as delivered")
	}
}

func TestMenuLifetimeDoesNotExtendWithButtonActivity(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	settings := chat.Settings{ChatID: common.ChatID{Value: -988}, Locale: common.LocaleRU, Timezone: chat.DefaultTimezone, Active: true}
	if _, err := chats.Save(ctx, settings); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	old := chat.MenuMessage{ChatID: settings.ChatID, MessageID: 1, Locale: common.LocaleRU, LastActivity: now.Add(-47*time.Hour - time.Minute)}
	fresh := old
	fresh.MessageID = 2
	fresh.LastActivity = now.Add(-46 * time.Hour)
	for _, m := range []chat.MenuMessage{old, fresh} {
		if err := chats.TrackMenu(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	if err := chats.TouchMenu(ctx, old.ChatID, old.MessageID, now); err != nil {
		t.Fatal(err)
	}
	stale, err := chats.StaleMenus(ctx, now.Add(-chat.MenuLifetime), now, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(stale) != 1 || stale[0].MessageID != 1 {
		t.Fatalf("unexpected stale menus: %+v", stale)
	}
	if stale[0].CreatedAt.After(now.Add(-chat.MenuLifetime)) {
		t.Fatal("creation timestamp was extended")
	}
	failed := stale[0]
	retryAt := now.Add(30 * time.Minute)
	if err := chats.DeferMenuCleanup(ctx, failed, retryAt); err != nil {
		t.Fatal(err)
	}
	stale, err = chats.StaleMenus(ctx, now.Add(-chat.MenuLifetime), now, 100)
	if err != nil || len(stale) != 0 {
		t.Fatalf("deferred menu still eligible: %+v, %v", stale, err)
	}
	stale, err = chats.StaleMenus(ctx, now.Add(-chat.MenuLifetime), retryAt, 100)
	if err != nil || len(stale) != 1 || stale[0].MessageID != failed.MessageID {
		t.Fatalf("menu not retried at deadline: %+v, %v", stale, err)
	}
	if err := chats.ForgetMenu(ctx, stale[0]); err != nil {
		t.Fatal(err)
	}
	stale, err = chats.StaleMenus(ctx, now.Add(-chat.MenuLifetime), now, 100)
	if err != nil || len(stale) != 0 {
		t.Fatalf("closed menu still tracked: %+v, %v", stale, err)
	}
}

func TestChatRepository_MatchPublicationDefaultsAndRoundTrips(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	id := common.ChatID{Value: -988}
	if _, err := pool.Exec(ctx, `INSERT INTO telegram_chat(id,title,locale,timezone,active,created_at,updated_at) VALUES ($1,'C','RU','Europe/Moscow',true,now(),now())`, id.Value); err != nil {
		t.Fatal(err)
	}
	for _, immediate := range []bool{false, true, false} {
		got, err := chats.Find(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if !immediate && got.PublishMatchesImmediately && got.Title == "C" {
			t.Fatal("delay must default to on")
		}
		got.PublishMatchesImmediately = immediate
		got.Title = "Saved"
		if _, err := chats.Save(ctx, *got); err != nil {
			t.Fatal(err)
		}
		got, err = chats.Find(ctx, id)
		if err != nil || got.PublishMatchesImmediately != immediate {
			t.Fatalf("round trip: %+v %v", got, err)
		}
		active, err := chats.ListActive(ctx)
		if err != nil || len(active) != 1 || active[0].PublishMatchesImmediately != immediate {
			t.Fatalf("list: %+v %v", active, err)
		}
	}
}

func TestMatchPublicationMigrationPreservesOldNoticeDeliveryState(t *testing.T) {
	pool, ctx := newTestPool(t)
	if err := pg.MigrateDownTo(ctx, sharedDSN, 75); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := pg.Migrate(ctx, sharedDSN); err != nil {
			t.Error(err)
		}
	})
	chatID := common.ChatID{Value: -998}
	if _, err := pool.Exec(ctx, `INSERT INTO telegram_chat(id,title,locale,timezone,active,created_at,updated_at) VALUES ($1,'C','RU','Europe/Moscow',true,now(),now())`, chatID.Value); err != nil {
		t.Fatal(err)
	}
	reports := pg.NewScheduledReportRepository(pool)
	outbox := pg.NewOutbox(pool)
	ids := []common.EventID{common.NewEventID(), common.NewEventID(), common.NewEventID()}
	for i, id := range ids {
		if _, err := reports.Claim(ctx, chatID, "EVENT_EVE", id.Value.String()); err != nil {
			t.Fatal(err)
		}
		if i == 2 {
			continue
		} // Published payloads may already have expired from the outbox.
		messageID, err := outbox.Enqueue(ctx, "EVENT", id.Value.String(), "telegram.event-eve", fmt.Sprintf(`{"chatId":%d}`, chatID.Value))
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			if _, err := pool.Exec(ctx, `UPDATE outbox_event SET published_at=now() WHERE id=$1`, messageID); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := pg.Migrate(ctx, sharedDSN); err != nil {
		t.Fatal(err)
	}
	for i, id := range ids {
		delivered, err := reports.Claimed(ctx, chatID, "EVENT_EVE_DELIVERED", id.Value.String())
		if err != nil || delivered != (i != 1) {
			t.Fatalf("notice %d delivered=%v err=%v", i, delivered, err)
		}
		if i == 2 {
			continue
		}
		var payloadID string
		if err := pool.QueryRow(ctx, `SELECT payload->>'eventId' FROM outbox_event WHERE aggregate_id=$1`, id.Value.String()).Scan(&payloadID); err != nil {
			t.Fatal(err)
		}
		if payloadID != id.Value.String() {
			t.Fatalf("old notice missing tournament ID: %q", payloadID)
		}
	}
}

func TestCompetitionRepositoryMatchSyncActivity(t *testing.T) {
	pool, ctx := newTestPool(t)
	catalog := pg.NewCompetitionRepository(pool)
	format, _ := competition.NewSeriesFormat(competition.BestOf, 3)
	cutoff := time.Now().UTC().Truncate(time.Microsecond)
	later := cutoff.Add(time.Microsecond)
	earlier := cutoff.Add(-time.Hour)
	cases := []struct {
		name  string
		match competition.MatchStatus
		start *time.Time
		known bool
		hot   bool
	}{
		{name: "unknown", match: competition.MatchNotStarted, known: true, hot: true},
		{name: "overdue", match: competition.MatchNotStarted, start: &earlier, known: true, hot: true},
		{name: "boundary", match: competition.MatchNotStarted, start: &cutoff, known: true, hot: true},
		{name: "later", match: competition.MatchNotStarted, start: &later, known: true},
		{name: "live", match: competition.MatchRunning, start: &later, known: true, hot: true},
		{name: "finished", match: competition.MatchFinished, start: &earlier},
		{name: "empty"},
		{name: "postponed-near", match: competition.MatchPostponed, start: &cutoff, known: true, hot: true},
		{name: "postponed-later", match: competition.MatchPostponed, start: &later, known: true},
		{name: "postponed-undated", match: competition.MatchPostponed},
	}
	ids := make([]common.EventID, 0, len(cases))
	for _, tc := range cases {
		event := competition.Event{ID: common.NewEventID(), Game: competition.GameCS2, Provider: "PANDASCORE",
			Name: tc.name, ExternalID: tc.name, Status: competition.EventRunning}
		if _, err := catalog.SaveEvent(ctx, event); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, event.ID)
		if tc.match == "" {
			continue
		}
		match := competition.Match{ID: common.NewMatchID(), EventID: event.ID, ExternalID: tc.name,
			Status: tc.match, Format: format, ScheduledAt: tc.start}
		if _, err := catalog.SaveMatch(ctx, match); err != nil {
			t.Fatal(err)
		}
	}
	// A second, distant match cannot hide an event's near-term activity.
	if _, err := catalog.SaveMatch(ctx, competition.Match{ID: common.NewMatchID(), EventID: ids[2], ExternalID: "later-in-boundary",
		Status: competition.MatchNotStarted, Format: format, ScheduledAt: &later}); err != nil {
		t.Fatal(err)
	}

	for i, id := range ids {
		ready, err := catalog.MatchSnapshotReady(ctx, id)
		if want := cases[i].match == competition.MatchFinished; err != nil || ready != want {
			t.Fatalf("%s: snapshot ready=%v, want %v: %v", cases[i].name, ready, want, err)
		}
	}

	incompleteID := ids[5]
	if err := catalog.SetMatchSnapshotIncomplete(ctx, []common.EventID{incompleteID}, true); err != nil {
		t.Fatal(err)
	}
	if ready, err := catalog.MatchSnapshotReady(ctx, incompleteID); err != nil || ready {
		t.Fatalf("incomplete snapshot ready=%v: %v", ready, err)
	}
	cases[5].known, cases[5].hot = true, true

	activity, err := catalog.MatchSyncActivity(ctx, ids, cutoff)
	if err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		if hot, known := activity[ids[i]]; known != tc.known || hot != tc.hot {
			t.Errorf("%s: got known=%v hot=%v, want known=%v hot=%v", tc.name, known, hot, tc.known, tc.hot)
		}
	}
}

func TestPollReminderDeadlineUsesCurrentVoteAndSchedule(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	repo := pg.NewPredictionRepository(pool)
	repo.ReminderLead = 30 * time.Minute
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(15 * time.Minute)
	pollID := common.NewPollID()
	userID := common.UserID{Value: 98765}
	if _, err := pool.Exec(ctx, `
		INSERT INTO telegram_chat(id,locale,timezone,title) VALUES(-1001234567890,'EN','UTC','Reminder');
		INSERT INTO telegram_user(id,display_name) VALUES(98765,'Reminder voter')
	`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,status,closes_at,reminded_at,telegram_message_id,topic_id)
		VALUES($1,-1001234567890,$2,'reminder-fixture','OPEN',$3,$4,42,17)
	`, pollID.Value, match.ID.Value, deadline, now); err != nil {
		t.Fatal(err)
	}
	chats := pg.NewChatRepository(pool)
	if err := chats.SetNotifyEnabled(ctx, common.ScopeUser, userID.Value, string(common.NotifyPollReminders), true); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetEnabledGames(ctx, common.ChatID{Value: -1001234567890}, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	assertDeadline := func(at, claimedAt, want time.Time) {
		t.Helper()
		target, err := repo.PollReminderTarget(ctx, pollID, userID, at, at.Add(repo.ReminderLead), claimedAt)
		got, link := target.ClosesAt, target.Link
		expected := "https://t.me/c/1234567890/17/42"
		if want.IsZero() {
			expected = ""
		}
		if link != expected {
			t.Fatalf("link %q want %q", link, expected)
		}
		if err != nil || !got.Equal(want) {
			t.Fatalf("deadline = %v, want %v (error: %v)", got, want, err)
		}
	}
	reschedule := func(next time.Time) {
		t.Helper()
		poll, err := repo.FindPoll(ctx, pollID)
		if err != nil || poll == nil {
			t.Fatalf("poll = %v (error: %v)", poll, err)
		}
		poll.ClosesAt = next
		if _, err := repo.SavePoll(ctx, *poll); err != nil {
			t.Fatal(err)
		}
	}
	assertDeadline(now, now, deadline)
	reschedule(deadline.Add(5 * time.Minute))
	assertDeadline(now, now, deadline.Add(5*time.Minute))
	newDeadline := now.Add(2 * time.Hour)
	reschedule(newDeadline)
	newClaimAt := newDeadline.Add(-10 * time.Minute)
	assertDeadline(newClaimAt, now, time.Time{})
	claimed, err := repo.ClaimReminder(ctx, pollID, newDeadline, newClaimAt)
	if err != nil || !claimed {
		t.Fatalf("new reminder claimed = %v (error: %v)", claimed, err)
	}
	assertDeadline(newClaimAt, now, time.Time{})
	assertDeadline(newClaimAt, newClaimAt, newDeadline)
	if _, err := pool.Exec(ctx, `
		INSERT INTO early_telegram_vote(telegram_poll_id,update_id,user_id,option_index,display_name,received_at)
		VALUES('reminder-fixture',112,98765,0,'Reminder voter',now())
	`); err != nil {
		t.Fatal(err)
	}
	assertDeadline(newClaimAt, newClaimAt, time.Time{})
}

func TestUserLocaleDistinguishesMissingPreferenceFromReadFailure(t *testing.T) {
	pool, ctx := newTestPool(t)
	chats := pg.NewChatRepository(pool)
	user := common.UserID{Value: 9981}
	if locale, err := chats.UserLocale(ctx, user); err != nil || locale != nil {
		t.Fatalf("unknown user's locale = %v (error: %v)", locale, err)
	}
	if _, err := pool.Exec(ctx, "INSERT INTO telegram_user(id,display_name) VALUES($1,'Unset locale')", user.Value); err != nil {
		t.Fatal(err)
	}
	if locale, err := chats.UserLocale(ctx, user); err != nil || locale != nil {
		t.Fatalf("unset locale = %v (error: %v)", locale, err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	if locale, err := chats.UserLocale(canceled, user); !errors.Is(err, context.Canceled) || locale != nil {
		t.Fatalf("canceled locale lookup = %v (error: %v)", locale, err)
	}
}

func pendingPollFixture(t *testing.T) (*pgxpool.Pool, context.Context, common.PollID) {
	t.Helper()
	pool, ctx, match := normalizationFixture(t)
	prior := match
	prior.ID = common.NewMatchID()
	prior.ExternalID = "prior-reminder-match"
	if _, err := pg.NewCompetitionRepository(pool).SaveMatch(ctx, prior); err != nil {
		t.Fatal(err)
	}
	pollID, priorID := common.NewPollID(), common.NewPollID()
	if _, err := pool.Exec(ctx, `
		INSERT INTO match_poll(id,chat_id,match_id,telegram_poll_id,status,closes_at)
		VALUES($1,-883,$2,'current-reminder','OPEN',now()),
		      ($3,-883,$4,'prior-reminder','CLOSED',now())
	`, pollID.Value, match.ID.Value, priorID.Value, prior.ID.Value); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		INSERT INTO telegram_user(id,display_name) VALUES(101,'Pending'),(102,'Voted'),(103,'Buffered');
		INSERT INTO poll_option(poll_id,option_index,first_score,second_score)
		SELECT id,0,2,0 FROM match_poll;
		INSERT INTO prediction_vote(poll_id,user_id,option_index,voted_at)
		SELECT id,u,0,now() FROM match_poll CROSS JOIN generate_series(101,103) u
		WHERE telegram_poll_id='prior-reminder' OR (telegram_poll_id='current-reminder' AND u=102);
		INSERT INTO early_telegram_vote(telegram_poll_id,update_id,user_id,option_index,display_name,received_at)
		VALUES('current-reminder',1,103,0,'Buffered',now())
	`); err != nil {
		t.Fatal(err)
	}
	return pool, ctx, pollID
}

func TestPendingPolls(t *testing.T) {
	pool, ctx, id := pendingPollFixture(t)
	now := time.Now().UTC().Truncate(time.Second)
	deadline := now.Add(time.Hour)
	if err := pg.NewChatRepository(pool).SetEnabledGames(ctx, common.ChatID{Value: -883}, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `WITH scheduled AS (
 UPDATE esport_match SET scheduled_at=$2 WHERE id=(SELECT match_id FROM match_poll WHERE id=$1) RETURNING event_id)
 INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) SELECT -883,event_id,now(),true FROM scheduled`, id.Value, deadline); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET closes_at=$2,telegram_message_id=42,topic_id=17 WHERE id=$1", id.Value, deadline); err != nil {
		t.Fatal(err)
	}
	repo := pg.NewScoringRepository(pool)
	for _, user := range []int64{101, 102, 103, 104} {
		polls, err := repo.PendingPolls(ctx, common.UserID{Value: user}, now, 4)
		if err != nil || len(polls) > 1 || (len(polls) == 1) != (user == 101) {
			t.Fatal("unexpected pending poll count")
		}
		if len(polls) == 0 {
			continue
		}
		poll := &polls[0]
		if poll != nil && (poll.TopicID == nil || *poll.TopicID != 17 || poll.MessageID != 42 || poll.First != "A" || poll.Second != "B") {
			t.Fatalf("poll=%v", poll)
		}
	}
	if poll, err := repo.PendingPolls(ctx, common.UserID{Value: 101}, deadline, 4); err != nil || len(poll) != 0 {
		t.Fatalf("closed poll=%v err=%v", poll, err)
	}
}

func TestPollReminderDeliversToOptedInParticipantInTheirLanguage(t *testing.T) {
	pool, ctx, pollID := pendingPollFixture(t)
	ids, err := pg.NewPredictionRepository(pool).PendingReminderParticipants(ctx, common.ChatID{Value: -883}, pollID, time.Now().Add(-time.Hour))
	if err != nil || len(ids) != 1 || ids[0].Value != 101 {
		t.Fatalf("pending participants = %v (error: %v)", ids, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	if _, err := pool.Exec(ctx, "UPDATE match_poll SET closes_at = $2 WHERE id = $1", pollID.Value, now.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, "UPDATE telegram_user SET dm_reachable = true WHERE id = 101"); err != nil {
		t.Fatal(err)
	}
	chats := pg.NewChatRepository(pool)
	if err := chats.SetEnabledGames(ctx, common.ChatID{Value: -883}, []competition.GameCode{competition.GameCS2}); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetUserLocale(ctx, common.UserID{Value: 101}, common.LocaleEN); err != nil {
		t.Fatal(err)
	}
	if err := chats.SetNotifyEnabled(ctx, common.ScopeUser, 101, string(common.NotifyPollReminders), true); err != nil {
		t.Fatal(err)
	}
	repo, outbox, lock := pg.NewPredictionRepository(pool), pg.NewOutbox(pool), pg.NewClusterLock(pool)
	scheduler := &app.PollReminderScheduler{
		Predictions: repo, Catalog: pg.NewCompetitionRepository(pool), Audience: chats, Outbox: outbox,
		Lock: lock, Clock: common.FixedClock(now), Lead: 30 * time.Minute, Log: slog.Default(),
		RunTx: func(ctx context.Context, fn func(context.Context) error) error { return pg.RunInTx(ctx, pool, fn) },
	}
	scheduler.Dispatch(ctx)
	messages, err := outbox.Pending(ctx, 10)
	if err != nil || len(messages) != 1 || messages[0].AggregateID != pollID.Value.String() {
		t.Fatalf("queued reminders = %v (error: %v)", messages, err)
	}

	deliveredText := make(chan string, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/bot-test/getChatMember" {
			var member struct {
				ChatID int64 `json:"chat_id"`
				UserID int64 `json:"user_id"`
			}
			if err := json.NewDecoder(r.Body).Decode(&member); err != nil || member.ChatID != -883 || member.UserID != 101 {
				t.Error("membership checked for wrong recipient")
			}
			_, _ = io.WriteString(w, `{"ok":true,"result":{"status":"member"}}`)
			return
		}
		var req struct {
			ChatID int64  `json:"chat_id"`
			Text   string `json:"text"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.ChatID != 101 || r.URL.Path != "/bot-test/sendMessage" {
			t.Errorf("unexpected Telegram request: path=%s chat=%d error=%v", r.URL.Path, req.ChatID, err)
		}
		select {
		case deliveredText <- req.Text:
		default:
			t.Error("duplicate Telegram reminder")
		}
		_, _ = io.WriteString(w, `{"ok":true,"result":{"message_id":123}}`)
	}))
	defer server.Close()
	client := telegram.NewClient(telegram.Config{BaseURL: server.URL, Token: "-test"}, server.Client())
	texts, err := telegram.LoadTexts()
	if err != nil {
		t.Fatal(err)
	}
	publisher := telegram.NewPollReminderPublisher(client, chats, texts, nil, repo, common.FixedClock(now.Add(5*time.Minute)), scheduler.Lead)
	dispatcher := &app.OutboxDispatcher{
		Outbox: outbox, Lock: lock, BatchSize: 10, Publishers: []common.OutboxPublisher{publisher},
		Metrics: app.NewMetrics(prometheus.NewRegistry()), Log: slog.Default(),
	}
	dispatcher.Dispatch(ctx)
	select {
	case text := <-deliveredText:
		if !strings.Contains(text, "Voting closes in about 15 min") {
			t.Fatalf("unexpected reminder: %q", text)
		}
	default:
		t.Fatal("no reminder reached Telegram")
	}
	var published bool
	err = pool.QueryRow(ctx, "SELECT published_at IS NOT NULL FROM outbox_event WHERE id=$1 AND occurred_at=$2",
		messages[0].ID, messages[0].OccurredAt).Scan(&published)
	if err != nil || !published {
		t.Fatalf("delivery marked published = %v (error: %v)", published, err)
	}
}

func TestPollPreviewMatchUsesOpenPollsAndActiveSubscriptions(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	repo := pg.NewChatRepository(pool)
	chatID := common.ChatID{Value: -883}
	assertMatch := func(want *common.MatchID) {
		t.Helper()
		got, err := repo.PollPreviewMatch(ctx, chatID)
		if err != nil || (got == nil) != (want == nil) || (got != nil && *got != *want) {
			t.Fatalf("preview match = %v, want %v (error: %v)", got, want, err)
		}
	}
	assertMatch(nil)
	if _, err := pool.Exec(ctx, `
		INSERT INTO match_poll(id,chat_id,match_id,status,closes_at) VALUES($1,$2,$3,'OPEN',now())
	`, common.NewPollID().Value, chatID.Value, match.ID.Value); err != nil {
		t.Fatal(err)
	}
	assertMatch(&match.ID)
	if _, err := pool.Exec(ctx, `UPDATE match_poll SET status='CLOSED'`); err != nil {
		t.Fatal(err)
	}
	assertMatch(nil)
	if _, err := pool.Exec(ctx, `
		INSERT INTO event_subscription(chat_id,event_id,subscribed_at,active) VALUES($1,$2,now(),true)
	`, chatID.Value, match.EventID.Value); err != nil {
		t.Fatal(err)
	}
	assertMatch(&match.ID)
	if _, err := pool.Exec(ctx, `DELETE FROM match_team WHERE match_id=$1 AND position=2`, match.ID.Value); err != nil {
		t.Fatal(err)
	}
	assertMatch(nil)
}

func TestLogoMetadataLoadsOnlyRequestedTeams(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	light := true
	if _, err := pool.Exec(ctx, `UPDATE team SET logo_url='provider',hltv_logo_url='hltv' WHERE id IN ($1,$2)`, match.FirstTeam.ID.Value, match.SecondTeam.ID.Value); err != nil {
		t.Fatal(err)
	}
	for _, logo := range []enrichment.TeamLogo{
		{TeamID: match.FirstTeam.ID, Source: "PANDASCORE", Digest: "provider"},
		{TeamID: match.FirstTeam.ID, Source: enrichment.SourceHLTV, Digest: "hltv", IsLight: &light},
		{TeamID: match.SecondTeam.ID, Source: "PANDASCORE", Digest: "other"},
	} {
		logo.SourceURL = "provider"
		if logo.Source == enrichment.SourceHLTV {
			logo.SourceURL = "hltv"
		}
		logo.Bytes = []byte("fixture")
		logo.FetchedAt = time.Now()
		if err := repo.SaveLogo(ctx, logo); err != nil {
			t.Fatal(err)
		}
	}
	found, err := repo.LogoMetadata(ctx, []common.TeamID{match.FirstTeam.ID})
	team := found[match.FirstTeam.ID]
	if err != nil || len(found) != 1 || len(team) != 2 {
		t.Fatalf("logo metadata = %v (error: %v)", found, err)
	}
	if provider, hltv := team["PANDASCORE"], team[enrichment.SourceHLTV]; provider.Digest != "provider" ||
		provider.IsLight != nil || hltv.Digest != "hltv" || hltv.IsLight == nil || !*hltv.IsLight {
		t.Fatalf("unexpected metadata: %v", team)
	}
}

func TestNamedTeamLookupReturnsOneRecordPerName(t *testing.T) {
	pool, ctx, match := normalizationFixture(t)
	catalog := pg.NewCompetitionRepository(pool)
	duplicateID := common.NewTeamID()
	if _, err := pool.Exec(ctx, `
		INSERT INTO team(id,game_id,provider_id,external_id,name)
		SELECT $1,game_id,provider_id,'duplicate-team',lower(name) FROM team WHERE id=$2
	`, duplicateID.Value, match.FirstTeam.ID.Value); err != nil {
		t.Fatal(err)
	}
	found, err := catalog.NamedTeamsForGame(ctx, competition.GameCS2, []string{"a", "b"})
	if err != nil || len(found) != 2 || found[0].ID != match.FirstTeam.ID || found[1].ID != match.SecondTeam.ID {
		t.Fatalf("named team lookup = %+v (error: %v)", found, err)
	}
}

func replayCurrent(ctx context.Context, o *pg.Outbox) (int, error) {
	_, revision, err := o.ReplayPreview(ctx)
	if err != nil {
		return 0, err
	}
	return o.ReplayReviewed(ctx, revision)
}

func TestClusterLock_SessionLoss(t *testing.T) {
	pool, ctx := newTestPool(t)
	cfg := pool.Config()
	cfg.MaxConns = 1
	owner, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer owner.Close()
	var pid int
	if err := owner.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	lock := pg.NewClusterLock(owner)
	const name = "lost-session"
	held, err := lock.Execute(ctx, name, func(work context.Context) error {
		var killed bool
		if err := pool.QueryRow(ctx, "SELECT pg_terminate_backend($1, 2000)", pid).Scan(&killed); err != nil || !killed {
			t.Fatalf("terminate: %v", err)
		}
		<-work.Done()
		if ctx.Err() != nil || context.Cause(work) == nil {
			t.Fatal("session loss did not cancel work independently")
		}
		next, err := pg.NewClusterLock(pool).Execute(ctx, name, func(context.Context) error { return nil })
		if err != nil || !next {
			t.Fatalf("replacement owner: %v", err)
		}
		return nil
	})
	if !held || err == nil {
		t.Fatal("ignored loss of lock")
	}
	held, err = lock.Execute(ctx, name, func(context.Context) error { return nil })
	if !held || err != nil {
		t.Fatalf("pool recovery: %v", err)
	}
}

func TestPrimaryProbe_ReplacesReadOnlySession(t *testing.T) {
	pool, ctx := newTestPool(t)
	cfg := pool.Config()
	cfg.MaxConns = 1
	cfg.AfterConnect = pg.RequirePrimary
	runtime, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer runtime.Close()
	probe := pg.PrimaryProbe{Pool: runtime}
	if err := probe.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := runtime.Exec(ctx, "SET default_transaction_read_only = on"); err != nil {
		t.Fatal(err)
	}
	if err := probe.Ping(ctx); err == nil {
		t.Fatal("read-only session reported ready")
	}
	if err := probe.Ping(ctx); err != nil {
		t.Fatalf("replacement failed: %v", err)
	}
	cfg = runtime.Config()
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	replica, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer replica.Close()
	if err := replica.Ping(ctx); err == nil {
		t.Fatal("accepted read-only runtime connection")
	}
}

func TestOutboxRejectsStaleOwner(t *testing.T) {
	pool, ctx := newTestPool(t)
	store := pg.NewOutbox(pool)
	id, err := store.Enqueue(ctx, "chat", "-1", "telegram.match-result", "{}")
	if err != nil {
		t.Fatal(err)
	}
	var at time.Time
	if err := pool.QueryRow(ctx, "SELECT occurred_at FROM outbox_event WHERE id=$1", id).Scan(&at); err != nil {
		t.Fatal(err)
	}
	cfg := pool.Config()
	cfg.MaxConns = 1
	sessions, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer sessions.Close()
	var pid int
	if err := sessions.QueryRow(ctx, "SELECT pg_backend_pid()").Scan(&pid); err != nil {
		t.Fatal(err)
	}
	const name = "cs2predictor:outbox"
	lock := pg.NewClusterLock(sessions)
	var stale context.Context
	held, err := lock.Execute(ctx, name, func(work context.Context) error {
		stale = context.WithoutCancel(work)
		var killed bool
		if err := pool.QueryRow(ctx, "SELECT pg_terminate_backend($1, 2000)", pid).Scan(&killed); err != nil || !killed {
			t.Fatalf("terminate: %v", err)
		}
		next, err := pg.NewClusterLock(pool).Execute(ctx, name, func(current context.Context) error {
			for _, err := range []error{
				store.Published(stale, id, at), store.Failed(stale, id, at, "failed"),
				store.Defer(stale, id, at, at.Add(time.Hour)), store.Discard(stale, id, at, "discard"),
				store.HoldRecipient(stale, -1, at.Add(time.Hour)),
			} {
				if err == nil {
					t.Fatal("stale worker mutated delivery")
				}
			}
			return store.Published(context.WithoutCancel(current), id, at)
		})
		if !next || err != nil {
			t.Fatalf("replacement owner: %v", err)
		}
		return nil
	})
	if !held || err == nil {
		t.Fatal("lock loss not reported")
	}
	var published bool
	if err := pool.QueryRow(ctx, "SELECT published_at IS NOT NULL AND discarded_at IS NULL AND attempts=0 FROM outbox_event WHERE id=$1", id).Scan(&published); err != nil || !published {
		t.Fatalf("publication: %v", err)
	}
	held, err = lock.Execute(ctx, name, func(work context.Context) error {
		stale = context.WithoutCancel(work)
		return nil
	})
	if !held || err != nil {
		t.Fatal("owner recovery failed")
	}
	held, err = lock.Execute(ctx, name, func(context.Context) error {
		if store.HoldRecipient(stale, -1, at.Add(time.Hour)) == nil {
			t.Fatal("released handle reused")
		}
		return nil
	})
	if !held || err != nil {
		t.Fatal("session reuse failed")
	}
}

func TestLogoRefreshHonorsCurrentURLAndMatchPriority(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	catalog := pg.NewCompetitionRepository(pool)
	first := m.FirstTeam.ID
	run := func(query string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, query, args...); err != nil {
			t.Fatal(err)
		}
	}
	run("UPDATE esport_match SET scheduled_at=now()+interval '1 hour' WHERE id=$1", m.ID.Value)
	run("UPDATE team SET logo_url='',location='' WHERE id=$1", first.Value)
	if err := repo.SetRankingAppearance(ctx, first, enrichment.SourceOpenDota, "wrong", ""); err != nil {
		t.Fatal(err)
	}
	if err := catalog.FillTeamAppearance(ctx, first, "initial", "DK"); err != nil {
		t.Fatal(err)
	}
	old := enrichment.TeamLogo{TeamID: first, Source: "PANDASCORE", SourceURL: "initial", Bytes: []byte("old"), Digest: "old", FetchedAt: time.Now().Add(-40 * 24 * time.Hour)}
	if err := repo.SaveLogo(ctx, old); err != nil {
		t.Fatal(err)
	}
	stale := func(want int) {
		t.Helper()
		rows, err := repo.StaleLogos(ctx, time.Now().Add(-30*24*time.Hour), 48*time.Hour, 5)
		if err != nil || len(rows) != want {
			t.Fatalf("stale=%d want %d err=%v", len(rows), want, err)
		}
	}
	stale(1)
	run("UPDATE team SET logo_url='chosen' WHERE id=$1", first.Value)
	stale(0)
	run(`INSERT INTO team(id,game_id,provider_id,external_id,name,logo_url,updated_at)
 SELECT gen_random_uuid(),game_id,provider_id,'inactive-team','inactive','other',now()+interval '1 minute' FROM team WHERE id=$1`, first.Value)
	needs, err := repo.PendingLogos(ctx, 1)
	if err != nil || len(needs) != 1 || needs[0].TeamID != first || needs[0].SourceURL != "chosen" {
		t.Fatalf("missing active team priority: %v", err)
	}
	current := old
	current.SourceURL = "chosen"
	current.Digest = "new"
	current.FetchedAt = time.Now()
	if err := repo.SaveLogo(ctx, current); err != nil {
		t.Fatal(err)
	}
	old.FetchedAt = current.FetchedAt.Add(time.Minute)
	if err := repo.SaveLogo(ctx, old); err == nil {
		t.Fatal("obsolete response accepted")
	}
	saved, err := repo.FindLogo(ctx, first, current.Source)
	if err != nil || saved == nil || saved.Digest != "new" {
		t.Fatal("replacement lost")
	}
}

func TestDotaAppearanceOnlyFillsMissingCrest(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	id := common.NewTeamID()
	if _, err := pool.Exec(ctx, `INSERT INTO team(id,game_id,provider_id,external_id,name)
 SELECT $1,g.id,t.provider_id,'dota-crest',t.name FROM team t CROSS JOIN game g WHERE t.id=$2 AND g.code='DOTA2'`, id.Value, m.FirstTeam.ID.Value); err != nil {
		t.Fatal(err)
	}
	if err := repo.SetRankingAppearance(ctx, id, enrichment.SourceHLTV, "wrong", "DE"); err != nil {
		t.Fatal(err)
	}
	for _, value := range []string{"initial", "replacement"} {
		if err := repo.SetRankingAppearance(ctx, id, enrichment.SourceOpenDota, value, ""); err != nil {
			t.Fatal(err)
		}
	}
	team, err := pg.NewCompetitionRepository(pool).FindTeam(ctx, id)
	if err != nil || team == nil || team.LogoURL != "initial" || team.HLTVLogoURL != "" || team.HLTVLocation != "" {
		t.Fatal("cross-game or replacement appearance")
	}
}

func TestRetiredCrestHiddenFromLogoAndEmojiReads(t *testing.T) {
	pool, ctx, m := normalizationFixture(t)
	repo := pg.NewEnrichmentRepository(pool)
	id := m.FirstTeam.ID
	if err := repo.SetRankingAppearance(ctx, id, enrichment.SourceHLTV, "initial", ""); err != nil {
		t.Fatal(err)
	}
	logo := enrichment.TeamLogo{TeamID: id, Source: enrichment.SourceHLTV, SourceURL: "initial", Bytes: []byte("crest"), Digest: "initial", FetchedAt: time.Now()}
	if err := repo.SaveLogo(ctx, logo); err != nil {
		t.Fatal(err)
	}
	check := func(visible bool) {
		t.Helper()
		got, err := repo.FindLogo(ctx, id, logo.Source)
		if err != nil || (got != nil) != visible {
			t.Fatalf("logo visibility %t: %v", visible, err)
		}
		meta, err := repo.LogoMetadata(ctx, []common.TeamID{id})
		if err != nil || (len(meta[id]) > 0) != visible {
			t.Fatalf("metadata visibility %t: %v", visible, err)
		}
		ids, err := repo.EmojiIDs(ctx)
		if err != nil || (ids[id] != "") != visible {
			t.Fatalf("emoji visibility %t: %v", visible, err)
		}
	}
	pending, err := repo.PendingEmoji(ctx, 1)
	if err != nil || len(pending) != 1 {
		t.Fatalf("initial emoji: %v", err)
	}
	if err := repo.SaveEmoji(ctx, enrichment.TeamEmoji{TeamID: id, Source: logo.Source, LogoDigest: logo.Digest, CustomEmojiID: "fixture"}); err != nil {
		t.Fatal(err)
	}
	check(true)
	if _, err := pool.Exec(ctx, "UPDATE team SET hltv_logo_url=NULL WHERE id=$1", id.Value); err != nil {
		t.Fatal(err)
	}
	check(false)
	if err := repo.SetRankingAppearance(ctx, id, enrichment.SourceHLTV, "replacement", ""); err != nil {
		t.Fatal(err)
	}
	check(false)
	if _, err := pool.Exec(ctx, "DELETE FROM team_emoji WHERE team_id=$1", id.Value); err != nil {
		t.Fatal(err)
	}
	pending, err = repo.PendingEmoji(ctx, 1)
	if err != nil || len(pending) != 0 {
		t.Fatalf("obsolete emoji queued: %v", err)
	}
}
