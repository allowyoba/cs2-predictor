// Command bot is the Cybersport Predictor Telegram bot — composition root.
package main

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	stdlog "log"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/prometheus/client_golang/prometheus"

	"cybersport-predictor/internal/adapter/oddspapi"
	"cybersport-predictor/internal/adapter/openrouter"
	"cybersport-predictor/internal/adapter/pandascore"
	pg "cybersport-predictor/internal/adapter/postgres"
	"cybersport-predictor/internal/adapter/shadow"
	"cybersport-predictor/internal/adapter/telegram"
	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/app/httpapi"
	"cybersport-predictor/internal/domain/chat"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/donation"
	"cybersport-predictor/internal/domain/prediction"
	"cybersport-predictor/internal/domain/scoring"
	"cybersport-predictor/internal/platform/common"
	"cybersport-predictor/internal/platform/matchcard"
)

// version/commit/buildTime are set via -ldflags at build time (see
// Makefile's LDFLAGS and docker/Dockerfile's build args); "dev" means the
// binary was built without them, e.g. a plain `go build`/`go run`.
var (
	version   = "dev"
	commit    = "unknown"
	buildTime = "unknown"
)

func main() {
	installLogger(os.Stdout, slog.LevelInfo)
	if err := run(); err != nil {
		slog.Error("fatal startup error", "error", err)
		os.Exit(1)
	}
}

//nolint:gocyclo // pre-existing complexity, predates gocyclo being enabled; tracked for a future dedicated refactor rather than fixed as a side effect of adding this linter
func run() error {
	role := roleAll
	args := os.Args[1:]
	remoteMedia := false
	if len(args) > 0 {
		switch runtimeRole(args[0]) {
		case roleMedia, roleAll, roleAPI, roleDelivery, roleGame, roleWorker, roleScheduler, roleMaintenance, roleIntelligence, roleData, roleGameScheduler, roleDataIntelligence:
			role = runtimeRole(args[0])
			remoteMedia = len(args) == 2 && args[1] == "--media" && (role == roleAPI || role == roleDelivery || role == roleScheduler)
			if len(args) != 1 && !remoteMedia {
				return errors.New("invalid runtime role arguments")
			}
			args = nil
		}
	}
	if len(os.Args) > 1 && os.Args[1] == "migrate" {
		if len(os.Args) != 2 {
			return errors.New("migrate takes no arguments")
		}
		ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
		defer stop()
		dsn, err := databaseDSN(app.DatabaseCredentials())
		if err != nil {
			return err
		}
		if err := pg.Migrate(ctx, dsn); err != nil {
			return fmt.Errorf("schema migration failed (%T)", err)
		}
		return nil
	}
	if role == roleMedia {
		return serveMedia()
	}
	load := app.LoadConfig
	switch role {
	case roleDelivery:
		load = app.LoadDeliveryConfig
	case roleWorker:
		load = app.LoadWorkerConfig
	case roleAPI:
		load = app.LoadAPIConfig
	case roleScheduler:
		load = app.LoadSchedulerConfig
	case roleGameScheduler:
		load = app.LoadGameSchedulerConfig
	case roleDataIntelligence:
		load = app.LoadDataIntelligenceConfig
	case roleGame:
		load = app.LoadGameConfig
	case roleData:
		load = app.LoadDataConfig
	case roleIntelligence:
		load = app.LoadIntelligenceConfig
	case roleMaintenance:
		load = app.LoadMaintenanceConfig
	}
	cfg, err := load()
	if err != nil {
		return fmt.Errorf("load config: %w", err)
	}

	log := installLogger(os.Stdout, parseLogLevel(cfg.LogLevel))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	dsn, err := databaseDSN(cfg.DatabaseURL, cfg.DatabaseUser, cfg.DatabasePassword)
	if err != nil {
		return fmt.Errorf("database configuration: %w", err)
	}

	if len(os.Args) > 1 && os.Args[1] == "backfill-playoffs" {
		return runPlayoffArchive(ctx, dsn, cfg, os.Args[2:])
	}
	if len(os.Args) > 1 && isOddsResearchCommand(os.Args[1]) {
		return runOddsResearchCommand(ctx, dsn, cfg.DatabasePoolSize, os.Args[1:])
	}

	if role == roleAll {
		if err := pg.Migrate(ctx, dsn); err != nil {
			return fmt.Errorf("migrate database: %w", err)
		}
	}

	registry := prometheus.NewRegistry()
	metrics := app.NewMetrics(registry)
	pool, err := connectDatabase(ctx, dsn, cfg.DatabasePoolSize, pgx.ReadWrite, app.NewDatabaseTracer(registry))
	if err != nil {
		return fmt.Errorf("connect database: %w", err)
	}
	defer pool.Close()
	if role != roleAll {
		if err := pg.CheckSchema(ctx, pool); err != nil {
			return err
		}
	}

	clock := common.SystemUTCClock()
	app.RegisterRuntimeMetrics(registry, pool)
	// backgroundJobs tracks every scheduler goroutine so shutdown can wait
	// for them to stop (they each respect ctx via RunFixedDelay's
	// select) before the deferred pool.Close() runs — otherwise a job still
	// mid-query when the process exits could hit a closed pool.
	var backgroundJobs sync.WaitGroup
	// name is what the job's heartbeat gauge is labelled with: a job that
	// silently stops being scheduled produces no error and no missing
	// counter — only a timestamp that stops moving.
	runBackgroundAfter := func(name string, delay, initialDelay time.Duration, job func(ctx context.Context)) {
		if !role.runs(name) {
			return
		}
		metrics.RegisterJob(name)
		initialDelay = startupDelay(name, delay, initialDelay)
		backgroundJobs.Add(1)
		go func() {
			defer backgroundJobs.Done()
			// Each run gets its own bounded deadline (cfg.JobTimeout)
			// derived from the long-lived process ctx, rather than ctx
			// itself: without it, a single stuck run (a hung query, an
			// unresponsive provider) could hold its goroutine — and
			// whatever pool connection it's using — indefinitely, since
			// RunFixedDelay would otherwise just wait for it to return.
			app.RunFixedDelay(ctx, delay, initialDelay, func(ctx context.Context) {
				jobCtx, cancel := context.WithTimeout(ctx, cfg.JobTimeout)
				defer cancel()
				metrics.ObserveJob(jobCtx, name, job)
			})
		}()
	}
	defer func() {
		stop()
		backgroundJobs.Wait()
	}()

	clusterLock := pg.NewClusterLock(pool)
	scheduledLock := pg.NewScheduledLock(pool)
	outbox := pg.NewOutbox(pool)
	chats := pg.NewChatRepository(pool)
	runTx := app.TxRunner(func(ctx context.Context, fn func(context.Context) error) error {
		return pg.RunInTx(ctx, pool, fn)
	})
	reportStore := pg.NewScheduledReportRepository(pool)
	runBackground := func(name string, delay time.Duration, job func(context.Context)) {
		runBackgroundAfter(name, delay, 0, job)
	}
	confirmation := pg.NewRecurringJob(pool, "confirm-results", 1)
	newClient := func() *http.Client {
		client := newHTTPClient(cfg.HTTP, false)
		client.Transport = metrics.InstrumentTransport(client.Transport)
		return client
	}
	enrichmentRepo := pg.NewEnrichmentRepository(pool)
	adminAlerter := &app.AdminAlerter{
		Outbox: outbox, Releases: enrichmentRepo, RunTx: runTx, ChatIDs: cfg.TeamMatchOperatorChatIDs,
		Switches: chats, Locales: chats, Log: log,
	}

	telegramConfig := telegram.Config{
		BaseURL: cfg.Telegram.BaseURL, Token: cfg.Telegram.Token, WebhookSecret: cfg.Telegram.WebhookSecret,
		GlobalMessagesPerSecond:  telegram.DefaultGlobalMessagesPerSecond,
		PerChatMessagesPerSecond: telegram.DefaultPerChatMessagesPerSecond,
	}
	if role != roleAll {
		telegramConfig.SharedPacing = pg.TelegramPacing{Pool: pool}
	}

	digests := &app.DigestScheduler{Store: reportStore, Lock: clusterLock, Clock: clock, Log: log}
	startScheduler := func(telegramClient *telegram.Client) {
		if cfg.SchedulingEnabled {
			// The two watchdogs. Neither can be satisfied by the readiness probe:
			// a bot whose webhook Telegram can't reach, and a message the outbox
			// has given up on, both leave a perfectly healthy process behind.
			webhookWatchdog := &app.WebhookWatchdog{
				Inspector: telegramClient, Alerter: adminAlerter, Metrics: metrics, Clock: clock, Log: log,
				PendingThreshold: cfg.DeliveryBacklogAlert,
			}
			// The machine itself: the only failure that takes every job down at
			// once, and the only one nothing else here would notice.
			hostMonitor := &app.HostMonitor{
				Metrics: metrics, Alerter: adminAlerter, Limits: cfg.HostLimits, Log: log, Root: "/",
			}

			deadLetters := &app.DeadLetterWatch{Store: outbox, Alerter: adminAlerter, Metrics: metrics, Log: log}

			digestJob := digests.Schedule
			if role == roleAll {
				digestJob = digests.Dispatch
			}
			runBackground("digests", cfg.DigestCheckDelay, digestJob)

			runBackgroundAfter("schedule-result-confirmation", time.Minute, 21*time.Second, func(ctx context.Context) {
				if err := confirmation.Schedule(ctx); err != nil {
					log.Warn("result confirmation scheduling failed")
				}
			})

			runBackground("webhook-watchdog", cfg.WatchdogInterval, webhookWatchdog.Check)
			runBackground("dead-letter-watch", cfg.WatchdogInterval, deadLetters.Check)
			runBackground("host-monitor", cfg.WatchdogInterval, hostMonitor.Check)

		}
		backgroundJobs.Go(func() {
			telegramClient.SyncMenu(ctx, pg.NewTelegramMedia(pool), cfg.MiniAppURL, cfg.JobTimeout, log)
		})
		backgroundJobs.Go(func() {
			adminAlerter.RunReleaseAnnouncement(app.WithStartupTask(ctx, "release-announcement"), version, commit, cfg.JobTimeout)
		})
	}
	if role == roleScheduler {
		mux := httpapi.NewRouter(httpapi.RouterDeps{InternalOnly: true, Registry: registry, Pool: pg.PrimaryProbe{Pool: pool}, Metrics: metrics, Log: log, Version: version, Commit: commit, BuildTime: buildTime})
		return serveRole(ctx, role, cfg.Port, mux, log, func() { startScheduler(telegram.NewClient(telegramConfig, newClient())) })
	}
	scoringRepo := pg.NewScoringRepository(pool)
	oddsRepo := pg.NewOddsRepository(pool)
	oddsRepo.Bookmaker = app.InternalOddsSource
	catalog := pg.NewCompetitionRepository(pool)
	subscriptions := pg.NewSubscriptionRepository(pool)
	eve := &app.EventEveScheduler{
		Chats: reportStore.Audience(common.ChatNotifyEventEve), ChatSettings: chats, Subscriptions: subscriptions, Catalog: catalog,
		Scoring: scoringRepo, Store: reportStore, Outbox: outbox, Switches: chats, Lock: clusterLock,
		Clock: clock, Log: log, Lead: cfg.EventEveLead, RunTx: runTx,
	}
	holidays := &app.HolidayScheduler{
		Chats: reportStore.Audience(common.ChatHolidayNewYear, common.ChatHolidayChristmas, common.ChatHolidayVictoryDay), Store: reportStore, Outbox: outbox, Switches: chats,
		Lock: clusterLock, Clock: clock, RunTx: runTx, Log: log,
	}
	digests.Odds, digests.Scoring, digests.Insights = oddsRepo, scoringRepo, scoringRepo
	digests.Outbox, digests.Switches, digests.RunTx = outbox, chats, runTx
	startWorker := func() {
		if !cfg.SchedulingEnabled {
			return
		}
		reports := make(reportSlot, 1)
		runBackground("prepare-digests", cfg.DigestCheckDelay, reports.wrap(role, digests.PreparePending))
		runBackground("holiday-greetings", cfg.DigestCheckDelay, reports.wrap(role, holidays.Dispatch))
		if cfg.EventEveLead >= 0 {
			runBackground("event-eve", cfg.DigestCheckDelay, reports.wrap(role, eve.Dispatch))
		}
		runBackgroundAfter("confirm-results", 10*time.Second, 22*time.Second, func(ctx context.Context) {
			start := time.Now()
			claimed, n, err := confirmation.Run(ctx, func(tx context.Context) (int, error) {
				return outbox.AcknowledgeResults(tx, 32)
			})
			if !claimed && err == nil {
				return
			}
			result := "success"
			if err != nil {
				result = "error"
				if errors.Is(err, pg.ErrJobExhausted) {
					result = "aged"
				}
				if errors.Is(err, pg.ErrJobSuperseded) {
					result = "stale_update"
				}
				log.Warn("result acknowledgement failed", "category", result)
			}
			metrics.RecordBusiness("result_acknowledgement", result, time.Since(start), n)
		})

	}
	if role == roleWorker {
		mux := httpapi.NewRouter(httpapi.RouterDeps{InternalOnly: true, Registry: registry, Pool: pg.PrimaryProbe{Pool: pool}, Metrics: metrics, Log: log, Version: version, Commit: commit, BuildTime: buildTime})
		return serveRole(ctx, role, cfg.Port, mux, log, startWorker)
	}
	if role.runs("retention") && cfg.SchedulingEnabled && cfg.Retention.Interval > 0 {
		retentionStore := pg.NewRetentionRepository(pool)
		retention := &app.RetentionSweep{
			Store: retentionStore, Lock: clusterLock, Clock: clock, Log: log,
			ProcessedUpdatesTTL:     cfg.Retention.ProcessedUpdatesTTL,
			PublishedOutboxTTL:      cfg.Retention.PublishedOutboxTTL,
			ResolvedRequestsTTL:     cfg.Retention.ResolvedRequestsTTL,
			AdminActionsTTL:         cfg.Retention.AdminActionsTTL,
			ProcessedUpdatesMaxRows: cfg.Retention.ProcessedUpdatesMaxRows,
			PublishedOutboxMaxRows:  cfg.Retention.PublishedOutboxMaxRows,
		}

		runBackgroundAfter("retention", cfg.Retention.Interval, min(cfg.Retention.Interval, 150*time.Second), retention.Dispatch)
	}
	startMaintenance := func() {
		if !role.runs("search-key-backfill") {
			return
		}
		backgroundJobs.Go(func() {
			taskCtx, cancel := context.WithTimeout(ctx, cfg.JobTimeout)
			defer cancel()
			(&app.SearchKeyBackfill{Store: pg.NewRosterRepository(pool), Lock: clusterLock, Log: log}).Run(app.WithStartupTask(taskCtx, "search-key-backfill"))
		})
	}
	startIntelligence := func(client *http.Client) {
		if !role.runs("ai-predictions") || !cfg.SchedulingEnabled || cfg.OpenRouterAPIKey == "" {
			return
		}
		ai := &app.AIPredictor{
			Store: pg.NewAIPredictionRepository(pool), Catalog: pg.NewCompetitionRepository(pool),
			Provider: &openrouter.Client{Budget: pg.NewOddsRepository(pool), HTTP: &http.Client{Transport: client.Transport, Timeout: app.AIForecastTimeout}, Key: cfg.OpenRouterAPIKey},
			Lock:     scheduledLock, Clock: clock, Log: log,
		}
		runBackgroundAfter("ai-predictions", time.Minute, 0, ai.Dispatch)
	}
	market := pg.NewMarketPreviews(pool, cfg.Enrichment.OddsBookmaker)
	var pandaProvider *pandascore.Provider
	if cfg.PandaScore.Token != "" {
		pandaConfig := pandascore.Config{
			MapScoresEnabled: cfg.PandaScore.MapScoresEnabled,
			BaseURL:          cfg.PandaScore.BaseURL, Token: cfg.PandaScore.Token,
			PageSize: cfg.PandaScore.PageSize, EventBatchSize: cfg.PandaScore.EventBatchSize,
			MaxConcurrency:  cfg.PandaScore.MaxConcurrency,
			MatchWindowPast: cfg.PandaScore.MatchWindowPast, MatchWindowFuture: cfg.PandaScore.MatchWindowFuture,
		}
		// A fresh connection prevents net/http from silently replaying a GET.
		pandaHTTP := newHTTPClient(cfg.HTTP, true)
		pandaHTTP.Transport = metrics.InstrumentTransport(pandaHTTP.Transport)
		pandaProvider = pandascore.NewProvider(pandaConfig, pandaHTTP)
		pandaProvider.Budget = pg.NewPandaScoreBudget(pool)
	}
	targetSubscriptions := pg.NewTargetSubscriptionRepository(pool)

	var gateway *app.CompetitionProviderGateway
	if pandaProvider != nil {
		gateway, err = app.NewCompetitionProviderGateway([]competition.DataProvider{pandaProvider}, cfg.Providers, metrics, clock)
		if err != nil {
			return fmt.Errorf("build competition provider gateway: %w", err)
		}
		gateway.ObserveHealth(adminAlerter)
	}
	var readinessGateway *app.CompetitionProviderGateway
	if role.runs("discover-events") && cfg.SchedulingEnabled {
		readinessGateway = gateway
		if gateway != nil {
			gateway.TrackFreshness(catalog)
		}
	}
	startData := func(httpClient *http.Client, ready func(context.Context)) {
		if !role.runs("market-previews") || !cfg.SchedulingEnabled {
			return
		}
		logoMirror := &app.LogoMirror{
			Cache: enrichmentRepo, Games: enrichmentRepo, Client: httpClient, Clock: clock, Lock: clusterLock, Log: log,
		}

		runBackgroundAfter("logo-mirror", cfg.WatchdogInterval, min(cfg.WatchdogInterval, 100*time.Second), logoMirror.Dispatch)
		state := &app.ObservedSyncState{SyncStateRepository: enrichmentRepo, Observer: adminAlerter}
		built := buildEnrichment(cfg.Enrichment, enrichmentRepo, state, catalog, subscriptions, targetSubscriptions, httpClient, clock, clusterLock, log, metrics)
		for i, job := range built.Jobs {
			initial := min(job.interval, 3*time.Minute+time.Duration(i)*15*time.Second)
			runBackgroundAfter("enrichment-"+job.name, min(job.interval, 5*time.Minute), initial, func(ctx context.Context) {
				runRankingTask(ctx, enrichmentRepo, job.name, job.interval, job.dispatch, log)
			})
		}
		for i, task := range built.StartupTasks {
			if !role.runs("enrichment-" + task.name) {
				continue
			}
			backgroundJobs.Go(func() {
				if !waitForRankingCache(ctx, i) {
					return
				}
				work, cancel := context.WithTimeout(app.WithStartupTask(ctx, task.name), cfg.JobTimeout)
				defer cancel()
				runRankingTask(work, enrichmentRepo, task.name, task.interval, task.dispatch, log)
			})
		}
		if pandaProvider != nil {
			discovery := &app.CompetitionSynchronization{DeadlineChecks: catalog, DeadlineResponses: catalog, DeadlineProvider: pandaProvider, DeadlineReady: ready, Snapshots: catalog, Subscriptions: subscriptions, FollowFeed: targetSubscriptions,
				MatchSyncColdInterval: cfg.SyncMatchesColdInterval, MatchSyncInterval: cfg.SyncMatchesDelay,
				Gateway: gateway, Catalog: catalog, RunTx: runTx, Reactions: catalog, Clock: clock, Lock: clusterLock, Metrics: metrics, Log: log}
			runBackgroundAfter("check-poll-deadlines", 5*time.Second, 0, discovery.CheckPollDeadlines)
			runBackgroundAfter("synchronize-matches", discovery.MatchSyncTick(), 0, discovery.SynchronizeMatches)
			runBackgroundAfter("discover-events", cfg.SyncEventsDelay, 0, discovery.DiscoverEvents)
			if cfg.PandaScore.MapScoresEnabled {
				maps := &app.MapRefresh{Store: catalog, Provider: pandaProvider, Window: cfg.PandaScore.MatchWindowPast, Lock: clusterLock, Metrics: metrics, Log: log}
				runBackgroundAfter("cs2-map-refresh", time.Minute, time.Minute, maps.Dispatch)
			}
			players := pg.NewRosterRepository(pool)
			rosters := &app.RosterSync{Metrics: metrics, Interval: cfg.WatchdogInterval,
				Catalog: players, Subscriptions: subscriptions, Provider: pandaProvider, Players: players,
				Rankings: enrichmentRepo, Appearance: catalog, FollowFeed: targetSubscriptions, Lock: clusterLock, Log: log}
			runBackgroundAfter("roster-sync", cfg.WatchdogInterval, min(cfg.WatchdogInterval, 75*time.Second), rosters.Dispatch)
		}
		for source, key := range cfg.Enrichment.ShadowKeys {
			sampler := shadow.Observer{Store: market, Lock: scheduledLock, Log: log, Catalog: shadow.Catalog{Source: source, Key: key, Client: shadow.Client{Budget: market, Transport: httpClient.Transport}}}
			runBackgroundAfter("shadow-"+source, sampler.Interval(), 90*time.Second, sampler.Dispatch)
		}
		if cfg.Enrichment.OddsPAPIKey != "" {
			client := newHTTPClient(cfg.HTTP, false)
			client.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
			provider := &oddspapi.Provider{Metrics: metrics, BaseURL: "https://api.oddspapi.io/v4", Key: cfg.Enrichment.OddsPAPIKey, Bookmaker: cfg.Enrichment.OddsBookmaker, Client: client, Cache: market, Clock: clock}
			previews := &app.OddsLifecycle{Store: market, Catalog: catalog, Provider: provider, Lock: scheduledLock, Clock: clock, Log: log}
			runBackgroundAfter("market-previews", time.Minute, 0, previews.RefreshPreviews)
		}
	}
	if role == roleMaintenance || role == roleIntelligence || role == roleData || role == roleDataIntelligence {
		mux := httpapi.NewRouter(httpapi.RouterDeps{InternalOnly: true, Gateway: readinessGateway, Registry: registry, Pool: pg.PrimaryProbe{Pool: pool}, Metrics: metrics, Log: log, Version: version, Commit: commit, BuildTime: buildTime})
		return serveRole(ctx, role, cfg.Port, mux, log, func() {
			switch role {
			case roleData, roleDataIntelligence:
				startData(newClient(), nil)
				if role.owns(roleIntelligence) {
					startIntelligence(newClient())
				}
			case roleIntelligence:
				startIntelligence(newClient())
			default:
				startMaintenance()
			}
		})
	}
	httpClient := newClient()

	// --- persistence adapters ---
	crossSellOffers := pg.NewTargetCrossSellRepository(pool)
	pollMessages := pg.NewPollMessageRepository(pool)
	predictionsRepo := pg.NewPredictionRepository(pool)
	predictionsRepo.ReminderLead = cfg.PollReminderLead
	predictionsRepo.OnSaved = pollMessages.PollSaved
	settlementRepo := pg.NewSettlementRepository(pool)
	if remoteMedia {
		config, err := mediaTLS(os.Getenv("MEDIA_TLS_DIR"), role)
		if err != nil {
			return err
		}
		endpoint := "http://media:8080"
		if config != nil {
			endpoint = "https://media:8080"
		}
		matchcard.DefaultRenderer = matchcard.NewRemoteRenderer(endpoint, commit, config)
	}
	matchcard.DefaultRenderer.Store = pg.NewRenderedCards(pool)
	dedup := pg.NewUpdateDeduplicator(pool)
	pendingApprovals := pg.NewPendingApprovalRepository(pool)
	adminActions := pg.NewAdminActionRepository(pool)
	invitations := pg.NewInvitationRepository(pool)
	internalOdds := app.NewInternalOdds(oddsRepo, clock)
	completion := app.NewEventCompletionService(catalog, subscriptions, chats, scoringRepo, scoringRepo, outbox, clock, runTx, log).
		WithPersonalRecaps(chats).WithSwitches(chats)
	completion.Odds = oddsRepo
	completion.MajorFinal = chats
	completion.PollAudience = predictionsRepo
	if len(args) > 0 {
		return replayEventRecap(ctx, completion, args)
	}

	enrichmentBuilt := enrichmentMetadata(cfg.Enrichment)
	enrichmentSources := enrichmentBuilt.Sources
	teamMatchSources := enrichmentBuilt.TeamMatchSources

	// --- telegram adapter ---
	var telegramClient *telegram.Client
	var botUser telegram.User
	var texts *telegram.Texts
	var pollGateway *telegram.PollGateway
	var crests *telegram.CrestEmojis
	var deliveryGateway prediction.Gateway = queuedOnlyGateway{}
	if !role.splitGame() {
		texts, err = telegram.LoadTexts()
		if err != nil {
			return fmt.Errorf("load i18n texts: %w", err)
		}
		telegramClient = telegram.NewClient(telegramConfig, httpClient)
		// Deep links need a verified identity before we serve requests.
		botUser, err = telegramClient.GetMe(ctx)
		if err != nil {
			return fmt.Errorf("get bot identity: %w", err)
		}
		if botUser.Username == nil || *botUser.Username == "" {
			return fmt.Errorf("bot account has no username set")
		}
		if role == roleAPI {
			if err := oddsRepo.BindGameBot(ctx, botUser.ID); err != nil {
				return fmt.Errorf("bind game bot: %w", err)
			}
		}
		var pollEnrichment telegram.PollEnrichmentSources
		if cfg.Enrichment.ValveVRSEnabled || cfg.Enrichment.HLTVEnabled || cfg.Enrichment.OpenDotaEnabled {
			pollEnrichment.Rankings = enrichmentRepo
		}
		pollGateway = telegram.NewPollGateway(telegramClient, catalog, chats, texts, log, pollEnrichment)
		pollGateway.InternalOdds = internalOdds
		if role != roleAll || cfg.Enrichment.OddsPAPIKey != "" {
			pollGateway.Market = market
		}
		pollGateway.MediaBaseURL = cfg.MiniAppURL
		pollGateway.StreamRecorder = predictionsRepo
		pollGateway.Attempts = predictionsRepo
		pollGateway.SerialReads = pg.InTransaction
		pollGateway.StreamsQueued = true
		pollGateway.PinsQueued = true
		// Team crests as custom emoji; stays empty, and names keep their
		// flags, unless CREST_EMOJI_OWNER_ID is set.
		crests = telegram.NewCrestEmojis()
		pollGateway.Crests = crests
		deliveryGateway = pollGateway
	}

	// --- domain services ---
	predictionService := prediction.NewService(predictionsRepo, deliveryGateway, clock)
	predictionService.Metrics = metrics
	predictionService.Odds = &app.OddsPreparation{Clock: clock, Metrics: metrics, Settings: oddsRepo, Local: internalOdds, Catalog: catalog}
	scoringService := scoring.NewService(predictionsRepo, scoringRepo, clock)

	// chatTitle names a chat in a message that lands outside it — a private
	// recap or reminder, where the tournament name alone doesn't say which
	// of the reader's groups it came from. Best effort: an unnamed chat
	// just omits the line.
	chatTitle := func(ctx context.Context, chatID common.ChatID) string {
		settings, err := chats.Find(ctx, chatID)
		if err != nil || settings == nil {
			return ""
		}
		return settings.Title
	}
	milestoneRepo := pg.NewMilestoneRepository(pool)
	settlement := app.NewResultSettlementService(predictionsRepo, scoringRepo, settlementRepo, scoringService, outbox, clock, runTx).
		WithRecaps(chats, chatTitle, log).
		WithMilestones(&app.MilestoneService{
			Milestones: milestoneRepo, Outbox: outbox,
			Gate: app.NotifyGate{Switches: chats}, Clock: clock, Log: log,
		})
	settlement.Metrics = metrics
	settlement.MajorFinal = chats
	completion.Metrics = metrics
	completion.Milestones = &app.MilestoneService{Milestones: milestoneRepo, Outbox: outbox, Gate: app.NotifyGate{Switches: chats}, Clock: clock, Log: log}
	rosterRepo := pg.NewRosterRepository(pool)
	targetCrossSell := app.NewTargetCrossSellService(catalog, subscriptions, targetSubscriptions, crossSellOffers, rosterRepo, outbox, chats, clock, log)
	targetCrossSell.RunTx = runTx
	// eventOffers owns "has this chat been told about this tournament yet?"
	// for both the discovery-time announcement and the scheduled sweep that
	// catches whatever discovery missed.
	eventOffers := &app.EventOfferReconciler{
		RunTx: runTx,
		Chats: chats, Catalog: catalog, Subscriptions: subscriptions, Offers: pg.NewEventOfferRepository(pool),
		Outbox: outbox, Switches: chats, Lock: clusterLock, Clock: clock, Log: log,
	}

	// teamMatch resolves a team with no cached ranking against whichever
	// ranking feeds (teamMatchSources) are enabled — pointless
	// with none of them on, so it shares that gate rather than adding a
	// separate on/off flag of its own.
	var teamMatch *app.TeamMatchService
	if len(teamMatchSources) > 0 {
		teamMatch = &app.TeamMatchService{
			Requests: enrichmentRepo, Helpers: enrichmentRepo, Snapshots: enrichmentRepo,
			Rankings: enrichmentRepo, Identity: enrichmentRepo, Sources: teamMatchSources,
			Predictions: predictionsRepo, Chats: chats,
			Outbox: outbox, Clock: clock, Log: log, OperatorChatIDs: cfg.TeamMatchOperatorChatIDs,
		}
	}

	publication := &app.MatchPublication{Eve: eve, Predictions: predictionService, Metrics: metrics}
	predictionService.PublicationAllowed = publication.Allowed
	predictionService.DeliveryLock = clusterLock

	if role.splitGame() || role == roleAPI {
		predictionService.RequestPublication = outbox.RequestMatchPoll
	}
	synchronizer := &app.CompetitionSynchronization{
		Snapshots: catalog, Reactions: catalog, Gateway: gateway, Catalog: catalog, Subscriptions: subscriptions, Chats: chats, ActiveChats: chats,
		RunTx: runTx, DeadlineChecks: catalog, DeadlineResponses: catalog, PollSchedules: pollMessages,
		Predictions: predictionService, Settlement: settlement, EventCompletion: completion, TeamMatch: teamMatch,
		FollowFeed: targetSubscriptions, TargetCrossSell: targetCrossSell, EventOffers: eventOffers,
		Outbox: outbox, Switches: chats, Lock: scheduledLock, Clock: clock, Metrics: metrics, Log: log,
		MatchSyncColdInterval: cfg.SyncMatchesColdInterval, MatchSyncInterval: cfg.SyncMatchesDelay,
	}
	if role.splitGame() || role == roleDelivery {
		synchronizer.PollClosures = catalog
	}

	reminders := &app.PollReminderScheduler{
		Predictions: predictionsRepo, Catalog: catalog, Audience: chats, ChatTitles: chatTitle,
		Outbox: outbox, Lock: scheduledLock, Clock: clock, RunTx: runTx, Log: log,
		Lead: cfg.PollReminderLead, ParticipantWindow: cfg.PollReminderParticipantWindow,
	}
	startGame := func() {
		if !cfg.SchedulingEnabled || !role.runs("apply-match-snapshots") {
			return
		}
		runBackground("recover-odds-votes", time.Minute, func(ctx context.Context) {
			if err := oddsRepo.RecoverGameOddsVotes(ctx); err != nil {
				log.Warn("odds vote recovery failed", "reason", common.OperationalFailure(err))
			}
		})
		runBackground("recover-poll-votes", cfg.SyncPollCloseDelay, synchronizer.RecoverPollVotes)
		runBackground("event-reactions", 5*time.Second, synchronizer.ProcessEventReactions)
		runBackground("apply-poll-deadlines", time.Second, synchronizer.ApplyDeadlineResponses)
		runBackground("apply-match-snapshots", 2*time.Second, synchronizer.ApplyPendingMatches)
		runBackgroundAfter("repair-match-settlements", time.Minute, 7*time.Second, synchronizer.RecoverMissingSettlements)
		// Offset retries from the five-second deadline checks and minute boundaries.
		runBackground("retry-match-settlements", 13*time.Second, synchronizer.RetryPendingSettlements)
		// Reuses the event-discovery cadence: this is a cheap DB-only sweep,
		// not another provider call, so it needs no config of its own.
		runBackgroundAfter("reconcile-event-completions", cfg.SyncEventsDelay, min(cfg.SyncEventsDelay, 20*time.Second), synchronizer.ReconcileEventCompletions)
		// Same reasoning, same cadence: a DB-only sweep that re-asks the
		// tournament offer for whatever the discovery-time path missed.
		runBackgroundAfter("reconcile-event-offers", cfg.SyncEventsDelay, min(cfg.SyncEventsDelay, 35*time.Second), eventOffers.Dispatch)
		oddsLifecycle := &app.OddsLifecycle{BotID: botUser.ID, Store: oddsRepo, Catalog: catalog, Provider: internalOdds, Lock: clusterLock, Clock: clock, Log: log}
		runBackground("odds-lifecycle", time.Minute, oddsLifecycle.Dispatch)
		if cfg.PollReminderLead > 0 {
			runBackground("poll-reminders", cfg.PollReminderCheckDelay, reminders.Dispatch)
		}

	}
	if role.splitGame() {
		mux := httpapi.NewRouter(httpapi.RouterDeps{InternalOnly: true, Registry: registry, Pool: pg.PrimaryProbe{Pool: pool}, Metrics: metrics, Log: log, Version: version, Commit: commit, BuildTime: buildTime})
		return serveRole(ctx, role, cfg.Port, mux, log, func() {
			startGame()
			if role.schedules() {
				startScheduler(telegram.NewClient(telegramConfig, newClient()))
			}
		})
	}
	membership := telegram.NewMembershipAdapter(telegramClient)
	authorization := chat.NewAuthorizationService(chats, membership)
	// The Ideas channel. Its limits live in feedback.Policy; a deployment
	// can loosen or tighten them, but never to nothing — see LoadConfig.
	feedbackService := &app.FeedbackService{
		Repo: pg.NewFeedbackRepository(pool), Outbox: outbox, Policy: cfg.Feedback,
		Clock: clock, Metrics: metrics, Log: log, AdminChatIDs: cfg.TeamMatchOperatorChatIDs,
	}

	donations := &donation.Service{Store: pg.NewDonationRepository(pool), Gateway: telegramClient, Clock: clock}
	mediaFiles := pg.NewTelegramMedia(pool)
	cards := &telegram.CardManager{Files: mediaFiles, Client: telegramClient, Switches: chats, Logos: enrichmentRepo, Log: log}
	pollGateway.Cards = cards
	crestCache := &app.EmojiSync{Store: enrichmentRepo, Log: log, OwnerUserID: cfg.CrestEmojiOwnerID, Publish: crests.Set}
	crestCache.Refresh(ctx)
	if cfg.SchedulingEnabled && cfg.CrestEmojiOwnerID != 0 {
		runBackgroundAfter("crest-cache", cfg.WatchdogInterval, cfg.WatchdogInterval, crestCache.Refresh)
	}

	widgets := &telegram.WidgetManager{Client: telegramClient, Store: pg.NewWidgetRepository(pool), Chats: chats, Switches: chats, Authorization: authorization, Scoring: scoringRepo, Clock: clock, Log: log}
	electionRepo := pg.NewElectionRepository(pool)
	electionGateway := &telegram.ElectionGateway{Cards: cards, Widgets: widgets, Client: telegramClient, Chats: chats, Texts: texts}
	elections := &app.ElectionService{Chats: chats, Active: chats, Scoring: scoringRepo, Store: electionRepo, Switches: chats, Gateway: electionGateway, Clock: clock, Lock: clusterLock, Outbox: outbox, RunTx: runTx, Log: log}

	resultPublisher := telegram.NewMatchResultPublisher(telegramClient, chats, texts, *botUser.Username)
	resultPublisher.Crests = crests
	resultPublisher.Widgets = widgets
	resultPublisher.Cards = cards
	resultPublisher.PinQueue = pollMessages
	resultPublisher.Receipts = mediaFiles
	monthly := telegram.NewMonthlyDigestPublisher(telegramClient, chats, texts)
	annual := telegram.NewAnnualDigestPublisher(telegramClient, chats, texts)
	eventFinished := telegram.NewEventFinishedPublisher(telegramClient, chats, texts)
	eventFinished.Cards, eventFinished.Receipts = cards, mediaFiles
	milestonePublisher := telegram.NewMilestonePublisher(telegramClient, chats, texts)
	milestonePublisher.Cards = cards
	monthly.Receipts = mediaFiles
	annual.Receipts = mediaFiles
	monthly.Cards, annual.Cards = cards, cards

	dispatcher := &app.OutboxDispatcher{
		Outbox: outbox, Lock: scheduledLock, BatchSize: cfg.OutboxBatchSize, Metrics: metrics, Log: log,
		Publishers: []common.OutboxPublisher{publication,
			telegram.WithQuietHours(&telegram.HolidayPublisher{Client: telegramClient, Chats: chats, Switches: chats, Texts: texts, Clock: clock}, chats, clock),
			&telegram.OddsNoticePublisher{Market: market, Catalog: catalog, Client: telegramClient, Chats: chats, Polls: predictionsRepo, Store: oddsRepo, Texts: texts, Clock: clock},
			telegram.WithQuietHours(&telegram.PollMessagePublisher{Client: telegramClient, Chats: chats, Store: pollMessages, Texts: texts, Clock: clock}, chats, clock),
			telegram.WithQuietHours(resultPublisher, chats, clock),
			// Quiet hours apply to the proactive, non-urgent messages a
			// chat receives; see telegram/quiet_hours.go for what is
			// deliberately left out of that list.
			telegram.WithQuietHours(eventFinished, chats, clock),
			telegram.WithQuietHours(&telegram.SetupSurveyPublisher{Client: telegramClient, Store: outbox, Clock: clock, Chats: chats, Authorization: authorization}, chats, clock),
			&telegram.SurveyCheckPublisher{Client: telegramClient, Store: outbox, Chats: chats, Texts: texts, Elections: electionRepo},
			telegram.WithQuietHours(&telegram.SettingsSurveyPublisher{Store: outbox, Client: telegramClient, Chats: chats, Texts: texts}, chats, clock),
			// The personal half of that recap is a DM, and quiet hours are
			// a chat's setting — somebody's own inbox isn't the room.
			telegram.NewEventRecapPublisher(telegramClient, chats, texts, metrics),
			telegram.WithQuietHours(monthly, chats, clock),
			telegram.WithQuietHours(annual, chats, clock),
			telegram.WithQuietHours(electionGateway, chats, clock),
			telegram.WithQuietHours(telegram.NewBigEventPublisher(telegramClient, chats, texts), chats, clock),
			telegram.WithQuietHours(telegram.NewTargetCrossSellPublisher(telegramClient, chats, texts), chats, clock),
			&telegram.UnsubscribeConfirmationPublisher{Client: telegramClient, Chats: chats, Texts: texts, Metrics: metrics,
				Approvals: pendingApprovals, Subscriptions: subscriptions, Authorization: authorization, Clock: clock},
			telegram.NewResultRecapPublisher(telegramClient, chats, texts, metrics),
			telegram.NewPollReminderPublisher(telegramClient, chats, texts, metrics, predictionsRepo, clock, cfg.PollReminderLead),
			telegram.NewTeamMatchAskPublisher(telegramClient, chats, texts, metrics),
			telegram.NewTeamMatchOperatorPingPublisher(telegramClient, chats, texts, metrics),
			telegram.NewAdminAlertPublisher(telegramClient, chats, texts, metrics),
			telegram.WithQuietHours(&app.EventEveDelivery{Publisher: telegram.NewEventEvePublisher(telegramClient, chats, texts), Publication: publication}, chats, clock),
			telegram.WithQuietHours(milestonePublisher, chats, clock),
			telegram.NewSuggestionPublisher(telegramClient, chats, texts, metrics),
			telegram.NewMiniAppAccessPublisher(telegramClient, chats, texts, metrics),
		},
	}

	startDelivery := func(refreshSchedules func(context.Context)) {
		if !cfg.SchedulingEnabled {
			return
		}
		runBackgroundAfter("topic-schedules", 30*time.Second, 10*time.Second, refreshSchedules)
		runBackground("annual-election", cfg.DigestCheckDelay, elections.Dispatch)
		menuCleanup := &telegram.MenuCleanup{Store: chats, Client: telegramClient, Texts: texts, Clock: clock, Lock: clusterLock, Log: log}
		runBackgroundAfter("menu-cleanup", 10*time.Minute, 50*time.Second, menuCleanup.Dispatch)
		emojiSync := *crestCache
		emojiSync.Sets = telegram.EmojiSetAPI{Client: telegramClient, OwnerUserID: cfg.CrestEmojiOwnerID}
		emojiSync.BotUsername = *botUser.Username
		runBackgroundAfter("crest-emoji", cfg.WatchdogInterval, min(cfg.WatchdogInterval, 125*time.Second), func(ctx context.Context) { emojiSync.Dispatch(ctx, clusterLock) })
		runBackground("close-due-polls", cfg.SyncPollCloseDelay, synchronizer.CloseDuePolls)
		runBackgroundAfter("repair-poll-publications", time.Minute, 15*time.Second, publication.Reconcile)
		runBackground("outbox", cfg.OutboxDelay, dispatcher.Dispatch)
	}
	if role == roleDelivery {
		mux := httpapi.NewRouter(httpapi.RouterDeps{InternalOnly: true, Registry: registry, Pool: pg.PrimaryProbe{Pool: pool}, Metrics: metrics, Log: log, Version: version, Commit: commit, BuildTime: buildTime})
		boards := &telegram.UpdateHandler{
			Schedules: mediaFiles, ScheduleLock: clusterLock, Cards: cards, Chats: chats, Scoring: scoringRepo,
			Client: telegramClient, Clock: clock, Log: log, BotUsername: *botUser.Username, Texts: texts,
		}
		return serveRole(ctx, role, cfg.Port, mux, log, func() { startDelivery(boards.RefreshSchedules) })
	}
	activity := pg.NewActivitySampler(registry, pool, clock)
	stateSampler := pg.NewStateSampler(registry, pool)
	var interactions telegram.InteractionLimiter
	if role == roleAPI {
		interactions = pg.TelegramInteraction{Pool: pool, Step: time.Second / telegram.DefaultInboundPerSecond, Burst: telegram.DefaultInboundBurst}
	} else {
		interactions = telegram.NewInboundLimiter(telegram.DefaultInboundPerSecond, telegram.DefaultInboundBurst)
	}
	updateHandler := &telegram.UpdateHandler{
		Activity:       activity,
		DeliveryHealth: stateSampler,
		Schedules:      mediaFiles, ScheduleLock: clusterLock, PollMessages: pollMessages,
		Cards:              cards,
		Widgets:            widgets,
		Elections:          electionRepo,
		Donations:          donations,
		Crests:             crests,
		MembershipObserver: adminAlerter,
		MenuMessages:       chats, Dedup: dedup, VoteInbox: predictionService, Predictions: predictionService, Chats: chats, Authorization: authorization,
		Catalog: catalog, Subscriptions: subscriptions, Scoring: scoringRepo, Odds: oddsRepo, Texts: texts,
		Client: telegramClient, Clock: clock, Log: log, BotUsername: *botUser.Username, BotID: botUser.ID,
		PendingApprovals: pendingApprovals, Outbox: outbox, RunTx: runTx, Metrics: metrics,
		AdminActions: adminActions, Invitations: invitations, CrossSell: crossSellOffers, Targets: targetSubscriptions,
		Rosters:            rosterRepo,
		Milestones:         milestoneRepo,
		InboundLimiter:     interactions,
		TeamMatches:        enrichmentRepo,
		TeamMatchHelpers:   enrichmentRepo,
		TeamMatchOperators: enrichmentRepo,
		TeamRankings:       enrichmentRepo,
		TeamSnapshots:      enrichmentRepo,

		TeamMatchOperatorChatIDs: cfg.TeamMatchOperatorChatIDs,
		ProviderHealth:           app.OperatorHealth(gateway, catalog, cfg.Providers, clock),
		EnrichmentState:          enrichmentRepo,
		EnrichmentSources:        enrichmentSources,
		EnrichmentIntervals:      enrichmentBuilt.Intervals,
		DeadLetters:              outbox,
		HostRoot:                 "/",
		HostLimits:               cfg.HostLimits,
		Feedback:                 feedbackService,
		MiniAppURL:               cfg.MiniAppURL,
	}
	webhookHandler := telegram.NewWebhookHandler(telegramConfig, updateHandler)

	sampleState, sampleActivity := stateSampler.Sample, activity.Sample
	if role == roleAPI {
		sampleState, sampleActivity = stateSampler.SampleShared, activity.SampleShared
	}
	runBackground("database-state", time.Minute, sampleState)
	runBackground("player-activity", 15*time.Minute, sampleActivity)

	if cfg.SchedulingEnabled {
		startIntelligence(httpClient)
	}
	mux := httpapi.NewRouter(httpapi.RouterDeps{
		InternalOnly: !role.servesAPI(),
		Webhook:      webhookHandler, Gateway: readinessGateway, Registry: registry, Pool: pg.PrimaryProbe{Pool: pool},
		Metrics: metrics, Log: log, WebhookRateLimit: cfg.WebhookRateLimit, Teams: catalog,
		Logos:          enrichmentRepo,
		MiniAppHistory: scoringRepo,
		MiniAppActive:  scoringRepo,
		MiniApp: httpapi.MiniAppDeps{AdminActions: adminActions, RunTx: runTx, BotSettings: chats, Elections: electionRepo, YearRanking: scoringRepo,
			Locales: chats, Donations: donations, BotToken: cfg.Telegram.Token, Stats: scoringRepo, Access: chats, Names: chats, Prefs: chats,
			Logos:     enrichmentRepo,
			Operators: cfg.TeamMatchOperatorChatIDs, Clock: clock, Log: log,
		},
		MiniAppFacts: scoringRepo,
		Menu:         updateHandler, MatchCards: catalog,
		MiniAppSettings: chats, Switches: chats, MiniAppAuthz: authorization,
		Version: version, Commit: commit, BuildTime: buildTime,
		EnrichmentState: enrichmentRepo, EnrichmentSources: enrichmentSources,
	})
	return serveRole(ctx, role, cfg.Port, mux, log, func() {
		startMaintenance()
		startData(httpClient, synchronizer.ApplyDeadlineResponses)
		startGame()
		startWorker()
		startDelivery(updateHandler.RefreshSchedules)
		if role.schedules() {
			startScheduler(telegramClient)
		}
	})
}

func serveRole(ctx context.Context, role runtimeRole, port string, mux http.Handler, log *slog.Logger, start func()) error {
	server := &http.Server{
		Addr:              ":" + port,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second, // guards against a slow/malicious client trickling headers (Slowloris)
	}
	if role == roleMedia {
		config, err := mediaTLS(os.Getenv("MEDIA_TLS_DIR"), role)
		if err != nil {
			return err
		}
		if config != nil {
			server.TLSConfig = config
			server.ErrorLog = stdlog.New(io.Discard, "", 0)
			server.Handler = authorizeMedia(mux)
		}
		server.ReadTimeout = 8 * time.Second
		server.WriteTimeout = 10 * time.Second
		server.IdleTimeout = 30 * time.Second
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "tcp", server.Addr)
	if err != nil {
		if ctx.Err() != nil {
			return nil
		}
		return fmt.Errorf("http server: %w", err)
	}

	if server.TLSConfig != nil {
		listener = tls.NewListener(listener, server.TLSConfig)
	}
	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 20*time.Second)
		defer cancel()
		if err := server.Shutdown(shutdownCtx); err != nil {
			log.Error("graceful shutdown failed", "error", err)
			_ = server.Close()
		}
	}()

	start()
	log.Info("starting cybersport-predictor bot", "role", role, "port", port, "version", version, "commit", commit)
	if err := server.Serve(listener); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return fmt.Errorf("http server: %w", err)
	}
	<-shutdownDone
	return nil
}

func databaseDSN(base, user, password string) (string, error) {
	u, err := url.Parse(base)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		return "", errors.New("DATABASE_URL must be a valid postgres:// or postgresql:// URL")
	}
	u.User = url.UserPassword(user, password)
	return u.String(), nil
}

// connectDatabase opens the pool used for all runtime traffic. maxConns is
// set on the parsed pgxpool.Config struct directly rather than via a
// "pool_max_conns" DSN parameter — the DSN itself (dsn) must stay a plain
// connection string, since it's shared with Migrate's stdlib/goose
// connection and Postgres rejects pool_max_conns as an unrecognized
// startup parameter.
func connectDatabase(ctx context.Context, dsn string, maxConns int, access pgx.TxAccessMode, tracer pgx.QueryTracer) (*pgxpool.Pool, error) {
	poolConfig, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, err
	}
	// Clamped rather than a bare int32(maxConns): DATABASE_POOL_SIZE is
	// operator-controlled config, but a bare conversion would silently wrap
	// around for a pathological value instead of failing loudly.
	switch {
	case maxConns < 1:
		maxConns = 1
	case maxConns > 1000:
		maxConns = 1000
	}
	poolConfig.ConnConfig.Tracer = tracer
	poolConfig.MaxConns = int32(maxConns)
	if access == pgx.ReadWrite {
		pg.ConfigurePrimaryRecovery(poolConfig)
	}
	if poolConfig.ConnConfig.ConnectTimeout == 0 {
		poolConfig.ConnConfig.ConnectTimeout = 5 * time.Second
	}
	return pgxpool.NewWithConfig(ctx, poolConfig)
}

func newHTTPClient(cfg app.HTTPClientConfig, disableKeepAlives bool) *http.Client {
	transport := &http.Transport{
		DialContext:       (&net.Dialer{Timeout: cfg.ConnectTimeout}).DialContext,
		DisableKeepAlives: disableKeepAlives,
	}
	return &http.Client{Transport: transport, Timeout: cfg.ReadTimeout + cfg.ResponseTimeout}
}

func parseLogLevel(level string) slog.Level {
	switch level {
	case "DEBUG":
		return slog.LevelDebug
	case "WARN":
		return slog.LevelWarn
	case "ERROR":
		return slog.LevelError
	default:
		return slog.LevelInfo
	}
}

// Game must route every poll operation through delivery.
type queuedOnlyGateway struct{}

var errDirectDelivery = errors.New("direct poll delivery disabled")

func (queuedOnlyGateway) Send(context.Context, prediction.Poll) (prediction.SentPoll, error) {
	return prediction.SentPoll{}, errDirectDelivery
}
func (queuedOnlyGateway) Close(context.Context, prediction.Poll) error  { return errDirectDelivery }
func (queuedOnlyGateway) Cancel(context.Context, prediction.Poll) error { return errDirectDelivery }
