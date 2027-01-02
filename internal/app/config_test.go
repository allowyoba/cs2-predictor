package app

import (
	"os"
	"strconv"
	"testing"
	"time"
)

// configEnvVars lists every env var LoadConfig reads. Tests must not rely on
// the ambient process environment being clean of these — a developer's own
// .env, or a Makefile that exports it, can otherwise leak real secrets into
// "is this required var enforced as missing" assertions.
var configEnvVars = []string{
	"OPENROUTER_API_KEY", "PORT", "DATABASE_URL", "DATABASE_USER", "DATABASE_PASSWORD", "DATABASE_POOL_SIZE",
	"TELEGRAM_BOT_TOKEN", "TELEGRAM_WEBHOOK_SECRET", "TELEGRAM_BASE_URL",
	"PANDASCORE_TOKEN", "PANDASCORE_BASE_URL", "PANDASCORE_PAGE_SIZE", "PANDASCORE_EVENT_BATCH_SIZE", "PANDASCORE_MAX_CONCURRENCY",
	"COMPETITION_PROVIDERS_ORDER", "COMPETITION_PROVIDERS_HEALTH_STARTUP_GRACE", "COMPETITION_PROVIDERS_HEALTH_MAX_STALENESS",
	"COMPETITION_PROVIDERS_CIRCUIT_BREAKER_THRESHOLD", "COMPETITION_PROVIDERS_CIRCUIT_BREAKER_BASE_DELAY", "COMPETITION_PROVIDERS_CIRCUIT_BREAKER_MAX_DELAY",
	"HTTP_CONNECT_TIMEOUT", "HTTP_READ_TIMEOUT", "HTTP_RESPONSE_TIMEOUT",
	"SYNC_EVENTS_DELAY_MS", "SYNC_MATCHES_DELAY_MS", "SYNC_POLL_CLOSE_DELAY_MS", "DIGEST_CHECK_DELAY_MS", "EVENT_EVE_LEAD",
	"OUTBOX_DELAY_MS", "OUTBOX_BATCH_SIZE", "APP_SCHEDULING_ENABLED", "APP_JOB_TIMEOUT",
	"WEBHOOK_RATE_LIMIT_RPS", "WEBHOOK_RATE_LIMIT_BURST", "APP_LOG_LEVEL",
	"VALVE_VRS_ENABLED", "VALVE_VRS_SYNC_INTERVAL", "APIFY_TOKEN", "HLTV_ENABLED", "APIFY_RANKING_CHECK_INTERVAL", "APIFY_MAX_TEAMS", "DEPLOY_NOTIFY_CHAT_IDS",
	"PROPLINE_KEY", "MOVIODDS_KEY", "ODDSLINK_KEY", "ODDSPAPI_KEY", "ODDSPAPI_BOOKMAKER", "OPENDOTA_ENABLED", "PANDASCORE_MAP_SCORES_ENABLED",
	"RETENTION_SWEEP_INTERVAL", "RETENTION_PROCESSED_UPDATES_TTL",
	"RETENTION_PUBLISHED_OUTBOX_TTL", "RETENTION_RESOLVED_REQUESTS_TTL",
}

// withEnv clears every var LoadConfig reads (so the test is hermetic
// regardless of the ambient environment) before applying kv.
func withEnv(t *testing.T, kv map[string]string, fn func()) {
	t.Helper()
	for _, k := range configEnvVars {
		t.Setenv(k, "")
	}
	for k, v := range kv {
		t.Setenv(k, v)
	}
	fn()
}

func validEnv() map[string]string {
	return map[string]string{
		"TELEGRAM_BOT_TOKEN":      "test-token",
		"TELEGRAM_WEBHOOK_SECRET": "a-secret-at-least-16-chars",
		"PANDASCORE_TOKEN":        "panda-token",
	}
}

func TestLoadConfig_RequiresTelegramToken(t *testing.T) {
	env := validEnv()
	delete(env, "TELEGRAM_BOT_TOKEN")
	withEnv(t, env, func() {
		if _, err := LoadConfig(); err == nil {
			t.Fatal("expected an error when TELEGRAM_BOT_TOKEN is missing")
		}
	})
}

func TestLoadConfig_RequiresWebhookSecretAtLeast16Chars(t *testing.T) {
	env := validEnv()
	env["TELEGRAM_WEBHOOK_SECRET"] = "short"
	withEnv(t, env, func() {
		if _, err := LoadConfig(); err == nil {
			t.Fatal("expected an error when TELEGRAM_WEBHOOK_SECRET is under 16 characters")
		}
	})
}

func TestLoadConfig_RequiresPandaScoreToken(t *testing.T) {
	env := validEnv()
	delete(env, "PANDASCORE_TOKEN")
	withEnv(t, env, func() {
		if _, err := LoadConfig(); err == nil {
			t.Fatal("expected an error when PANDASCORE_TOKEN is missing")
		}
	})
}

func TestLoadConfig_Defaults(t *testing.T) {
	withEnv(t, validEnv(), func() {
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Port != "8080" {
			t.Errorf("Port = %q, want 8080", cfg.Port)
		}
		if cfg.DatabaseURL != "postgresql://localhost:5432/cs2predictor" {
			t.Errorf("DatabaseURL = %q, want the local default", cfg.DatabaseURL)
		}
		if len(cfg.Providers.Order) != 1 || cfg.Providers.Order[0] != "PANDASCORE" {
			t.Errorf("Providers.Order = %v, want [PANDASCORE]", cfg.Providers.Order)
		}
		if !cfg.SchedulingEnabled {
			t.Error("SchedulingEnabled should default to true")
		}
		if cfg.DigestCheckDelay.String() != "1m0s" {
			t.Errorf("DigestCheckDelay = %s, want 1m0s", cfg.DigestCheckDelay)
		}
	})
}

func TestLoadConfig_DatabaseURLIsTakenVerbatim(t *testing.T) {
	env := validEnv()
	env["DATABASE_URL"] = "postgresql://db:5432/mydb"
	withEnv(t, env, func() {
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.DatabaseURL != "postgresql://db:5432/mydb" {
			t.Errorf("DatabaseURL = %q, want it used exactly as set", cfg.DatabaseURL)
		}
	})
}

func TestLoadConfig_CustomProviderOrderIsCommaSeparatedAndTrimmed(t *testing.T) {
	env := validEnv()
	env["COMPETITION_PROVIDERS_ORDER"] = "PANDASCORE, OTHER"
	withEnv(t, env, func() {
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"PANDASCORE", "OTHER"}
		if len(cfg.Providers.Order) != 2 || cfg.Providers.Order[0] != want[0] || cfg.Providers.Order[1] != want[1] {
			t.Errorf("Providers.Order = %v, want %v", cfg.Providers.Order, want)
		}
	})
}

func TestLoadConfig_RejectsZeroCircuitBreakerDelayWhenThresholdEnabled(t *testing.T) {
	env := validEnv()
	env["COMPETITION_PROVIDERS_CIRCUIT_BREAKER_THRESHOLD"] = "3"
	env["COMPETITION_PROVIDERS_CIRCUIT_BREAKER_MAX_DELAY"] = "0s"
	withEnv(t, env, func() {
		if _, err := LoadConfig(); err == nil {
			t.Fatal("expected an error: a zero max delay would silently defeat the breaker (every open circuit expires immediately)")
		}
	})
}

func TestLoadConfig_AllowsZeroCircuitBreakerDelayWhenThresholdDisabled(t *testing.T) {
	env := validEnv()
	env["COMPETITION_PROVIDERS_CIRCUIT_BREAKER_THRESHOLD"] = "0"
	env["COMPETITION_PROVIDERS_CIRCUIT_BREAKER_MAX_DELAY"] = "0s"
	withEnv(t, env, func() {
		if _, err := LoadConfig(); err != nil {
			t.Fatalf("threshold=0 disables the breaker outright, delays should be irrelevant: %v", err)
		}
	})
}

func TestLoadConfig_InvalidIntegerEnvVarFailsFast(t *testing.T) {
	env := validEnv()
	env["OUTBOX_BATCH_SIZE"] = "not-a-number"
	withEnv(t, env, func() {
		if _, err := LoadConfig(); err == nil {
			t.Fatal("expected an error for a non-numeric OUTBOX_BATCH_SIZE")
		}
	})
}

func TestLoadConfig_ValveVRSDefaultsToEnabled(t *testing.T) {
	withEnv(t, validEnv(), func() {
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		if !cfg.Enrichment.ValveVRSEnabled {
			t.Fatal("expected VALVE_VRS_ENABLED to default to true (no API key required)")
		}
	})
}

// The pool has to be wider than the number of jobs that can hold a
// connection at once: every scheduled job takes a cluster lock for its
// whole run, including the part where it is waiting on somebody's API. A
// pool narrower than that turns one slow provider into a chain of timeouts
// across unrelated jobs — which is how a production deploy behaved before
// this default was raised.
func TestLoadConfig_DatabasePoolIsWiderThanTheJobCount(t *testing.T) {
	withEnv(t, validEnv(), func() {
		cfg, err := LoadConfig()
		if err != nil {
			t.Fatal(err)
		}
		// cmd/bot schedules about a dozen background jobs; the exact
		// number moves, the relationship must not.
		const scheduledJobs = 12
		if cfg.DatabasePoolSize <= scheduledJobs {
			t.Fatalf("DatabasePoolSize = %d, want more than the %d jobs that each pin a connection",
				cfg.DatabasePoolSize, scheduledJobs)
		}
	})
}

func TestOptionalOddsDotaAndMapsAcceptEmptyOrUnset(t *testing.T) {
	vars := []string{"ODDSPAPI_KEY", "ODDSPAPI_BOOKMAKER", "OPENDOTA_ENABLED", "PANDASCORE_MAP_SCORES_ENABLED"}
	for _, unset := range []bool{false, true} {
		withEnv(t, validEnv(), func() {
			for _, key := range vars {
				t.Setenv(key, "")
				if unset {
					if err := os.Unsetenv(key); err != nil {
						t.Fatal(err)
					}
				}
			}
			cfg, err := LoadConfig()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Enrichment.OddsPAPIKey != "" || cfg.Enrichment.OddsBookmaker != "unibet" || cfg.Enrichment.OpenDotaEnabled || cfg.PandaScore.MapScoresEnabled {
				t.Fatal("unsafe defaults")
			}
		})
	}
}

func TestOptionalOpenRouterKey(t *testing.T) {
	for _, value := range []string{"", "  ", "test-key"} {
		t.Run(value, func(t *testing.T) {
			withEnv(t, validEnv(), func() {
				t.Setenv("OPENROUTER_API_KEY", value)
				cfg, err := LoadConfig()
				if err != nil {
					t.Fatal(err)
				}
				if value != "test-key" && cfg.OpenRouterAPIKey != "" {
					t.Fatal("empty key did not default off")
				}
			})
		})
	}
}

func TestMaintenanceConfig(t *testing.T) {
	withEnv(t, map[string]string{"PANDASCORE_PAGE_SIZE": "invalid", "RETENTION_ADMIN_ACTIONS_TTL": "48h"}, func() {
		cfg, err := LoadMaintenanceConfig()
		if err != nil || cfg.DatabasePoolSize != 4 || cfg.Port != "8080" || !cfg.SchedulingEnabled || cfg.Telegram.Token != "" || cfg.PandaScore.Token != "" || cfg.Retention.AdminActionsTTL.String() != "48h0m0s" {
			t.Fatal("maintenance config", err)
		}
		for k, v := range validEnv() {
			t.Setenv(k, v)
		}
		t.Setenv("PANDASCORE_PAGE_SIZE", "")
		all, err := LoadConfig()
		if err != nil || cfg.Retention != all.Retention || cfg.JobTimeout != all.JobTimeout {
			t.Fatal("maintenance defaults diverged", err)
		}
		for _, key := range []string{"DATABASE_POOL_SIZE", "RETENTION_SWEEP_INTERVAL", "APP_JOB_TIMEOUT"} {
			t.Setenv(key, "invalid")
			if _, err := LoadMaintenanceConfig(); err == nil {
				t.Fatal("accepted invalid setting", key)
			}
			t.Setenv(key, "")
		}
		t.Setenv("DATABASE_POOL_SIZE", "2")
		if _, err := LoadMaintenanceConfig(); err == nil {
			t.Fatal("undersized pool")
		}
	})
}

func TestIntelligenceConfig(t *testing.T) {
	withEnv(t, map[string]string{"PANDASCORE_PAGE_SIZE": "invalid", "RETENTION_ADMIN_ACTIONS_TTL": "invalid"}, func() {
		for _, key := range []string{"", "  ", " test-key "} {
			if key != "" {
				t.Setenv("OPENROUTER_API_KEY", key)
			}
			cfg, err := LoadIntelligenceConfig()
			expected := ""
			if key == " test-key " {
				expected = "test-key"
			}
			if err != nil || cfg.OpenRouterAPIKey != expected || cfg.DatabasePoolSize != 4 || cfg.Telegram.Token != "" || cfg.PandaScore.Token != "" || !cfg.SchedulingEnabled {
				t.Fatal("intelligence config", err)
			}
		}
		t.Setenv("HTTP_CONNECT_TIMEOUT", "invalid")
		if _, err := LoadIntelligenceConfig(); err == nil {
			t.Fatal("invalid HTTP config")
		}
	})
}

func TestDataConfig(t *testing.T) {
	withEnv(t, map[string]string{"PANDASCORE_PAGE_SIZE": "invalid", "RETENTION_ADMIN_ACTIONS_TTL": "invalid", "OPENROUTER_API_KEY": "unused", "TELEGRAM_BOT_TOKEN": "unused", "PANDASCORE_TOKEN": " "}, func() {
		cfg, err := LoadDataConfig()
		if err != nil || cfg.DatabasePoolSize != 6 || cfg.Enrichment.OddsPAPIKey != "" || len(cfg.Enrichment.ShadowKeys) != 0 || cfg.Enrichment.OddsBookmaker != "unibet" || cfg.Telegram.Token != "" || cfg.PandaScore.Token != "" || cfg.OpenRouterAPIKey != "" {
			t.Fatal("data defaults", err)
		}
		for _, key := range []string{"ODDSPAPI_KEY", "MOVIODDS_KEY", "PROPLINE_KEY", "ODDSLINK_KEY"} {
			t.Setenv(key, " fixture ")
		}
		t.Setenv("DATABASE_POOL_SIZE", "4")
		if _, err := LoadDataConfig(); err == nil {
			t.Fatal("pool starvation")
		}
		t.Setenv("DATABASE_POOL_SIZE", "6")
		if _, err := LoadDataConfig(); err == nil {
			t.Fatal("missing connection for logo mirror")
		}
		t.Setenv("DATABASE_POOL_SIZE", "7")
		cfg, err = LoadDataConfig()
		if err != nil || len(cfg.Enrichment.ShadowKeys) != 3 || cfg.Enrichment.OddsPAPIKey != "fixture" || cfg.DatabasePoolSize != 7 {
			t.Fatal("data sources", err)
		}
		t.Setenv("PANDASCORE_TOKEN", "fixture")
		t.Setenv("PANDASCORE_PAGE_SIZE", "")
		t.Setenv("SYNC_EVENTS_DELAY_MS", "")
		t.Setenv("WATCHDOG_INTERVAL", "")
		if _, err := LoadDataConfig(); err == nil {
			t.Fatal("missing connection for roster work")
		}
		t.Setenv("DATABASE_POOL_SIZE", "")
		cfg, err = LoadDataConfig()
		if err != nil || cfg.PandaScore.Token == "" || cfg.SyncEventsDelay.String() != "1h0m0s" || cfg.WatchdogInterval.String() != "5m0s" || cfg.PandaScore.PageSize != 100 {
			t.Fatal("roster settings", err)
		}
		t.Setenv("HTTP_RESPONSE_TIMEOUT", "bad")
		if _, err := LoadDataConfig(); err == nil {
			t.Fatal("accepted invalid HTTP timeout")
		}
	})
}

func TestRankingCollectorCredentials(t *testing.T) {
	env := validEnv()
	env["HLTV_ENABLED"] = "true"
	env["OPENDOTA_ENABLED"] = "true"
	withEnv(t, env, func() {
		if _, err := LoadDataConfig(); err == nil {
			t.Fatal("enabled collector needs token")
		}
		cfg, err := LoadConsumerConfig()
		if err != nil || !cfg.Enrichment.HLTVEnabled || !cfg.Enrichment.OpenDotaEnabled || cfg.Enrichment.HLTVAPIToken != "" {
			t.Fatal("metadata reader", err)
		}
		t.Setenv("APIFY_TOKEN", "fixture")
		cfg, err = LoadDataConfig()
		if err != nil || cfg.Enrichment.HLTVAPIToken == "" || cfg.Telegram.Token != "" {
			t.Fatal("data collector", err)
		}
	})
}

func TestGameRoleCredentials(t *testing.T) {
	withEnv(t, map[string]string{"TELEGRAM_BOT_TOKEN": "fixture", "PANDASCORE_TOKEN": "unused", "OPENROUTER_API_KEY": "unused", "TELEGRAM_WEBHOOK_SECRET": "unused", "ODDSPAPI_KEY": "unused", "DATABASE_POOL_SIZE": ""}, func() {
		cfg, err := LoadGameConfig()
		if err != nil || cfg.Telegram.Token != "" || cfg.Telegram.WebhookSecret != "" || cfg.PandaScore.Token != "" || cfg.OpenRouterAPIKey != "" || cfg.Enrichment.OddsPAPIKey != "" || cfg.DatabasePoolSize != 12 {
			t.Fatal("unexpected game role configuration", err)
		}
		t.Setenv("TELEGRAM_BOT_TOKEN", "")
		if _, err := LoadGameConfig(); err != nil {
			t.Fatal(err)
		}
		if _, err := LoadDeliveryConfig(); err == nil {
			t.Fatal("delivery requires bot credentials")
		}
		t.Setenv("DATABASE_POOL_SIZE", "5")
		if _, err := LoadGameConfig(); err == nil {
			t.Fatal("accepted insufficient game pool")
		}
	})
}
func TestSplitMatchWindow(t *testing.T) {
	withEnv(t, validEnv(), func() {
		for _, past := range []string{"", "12h"} {
			t.Setenv("PANDASCORE_MATCH_WINDOW_PAST", past)
			t.Setenv("PANDASCORE_MATCH_WINDOW_FUTURE", "72h")
			compact, err := LoadConfig()
			if err != nil {
				t.Fatal(err)
			}
			data, err := LoadDataConfig()
			if err != nil || data.PandaScore.MatchWindowPast != compact.PandaScore.MatchWindowPast || data.PandaScore.MatchWindowFuture != compact.PandaScore.MatchWindowFuture || data.PandaScore.MatchWindowPast <= 0 {
				t.Fatal("split provider window", err)
			}
		}
	})
}

func TestConsumerOmitsProviderClient(t *testing.T) {
	withEnv(t, validEnv(), func() {
		for _, token := range []string{"", "fixture"} {
			t.Setenv("PANDASCORE_TOKEN", token)
			cfg, err := LoadConsumerConfig()
			if err != nil || cfg.PandaScore.Token != "" || cfg.Telegram.Token == "" {
				t.Fatal("consumer loaded sports client or lost Telegram access", err)
			}
		}
	})
}

func TestDeliveryAndWorkerCredentials(t *testing.T) {
	withEnv(t, map[string]string{"TELEGRAM_BOT_TOKEN": "fixture", "TELEGRAM_WEBHOOK_SECRET": "unused", "PANDASCORE_TOKEN": "unused", "OPENROUTER_API_KEY": "unused", "DATABASE_POOL_SIZE": ""}, func() {
		delivery, err := LoadDeliveryConfig()
		if err != nil || delivery.Telegram.Token == "" || delivery.Telegram.WebhookSecret != "" || delivery.PandaScore.Token != "" || delivery.OpenRouterAPIKey != "" || delivery.DatabasePoolSize != 22 || delivery.OutboxDelay <= 0 {
			t.Fatal("delivery credentials", err)
		}
		worker, err := LoadWorkerConfig()
		if err != nil || worker.Telegram.Token != "" || worker.PandaScore.Token != "" || worker.OpenRouterAPIKey != "" || worker.DatabasePoolSize != 4 || worker.DigestCheckDelay <= 0 {
			t.Fatal("worker credentials", err)
		}
	})
}

func TestSplitPoolDefaults(t *testing.T) {
	withEnv(t, validEnv(), func() {
		for _, size := range []string{"", "31"} {
			t.Setenv("DATABASE_POOL_SIZE", size)
			for expected, load := range map[int]func() (Config, error){10: LoadAPIConfig, 8: LoadSchedulerConfig, 22: LoadDeliveryConfig, 4: LoadWorkerConfig} {
				cfg, err := load()
				if size != "" {
					expected = 31
				}
				if err != nil || cfg.DatabasePoolSize != expected {
					t.Fatal("split database pool", expected, err)
				}
			}
		}
	})
}

func TestCrestJobIntervalsWithoutSportsCredentials(t *testing.T) {
	withEnv(t, validEnv(), func() {
		t.Setenv("PANDASCORE_TOKEN", "")
		for _, load := range []func() (Config, error){LoadDataConfig, LoadDeliveryConfig} {
			for raw, want := range map[string]string{"": "5m0s", "3m": "3m0s"} {
				t.Setenv("WATCHDOG_INTERVAL", raw)
				cfg, err := load()
				if err != nil || cfg.WatchdogInterval.String() != want {
					t.Fatal("crest interval", err)
				}
			}
			t.Setenv("WATCHDOG_INTERVAL", "0s")
			if _, err := load(); err == nil {
				t.Fatal("zero crest interval")
			}
		}
	})
}

func TestGameReminderSettings(t *testing.T) {
	withEnv(t, map[string]string{"POLL_REMINDER_LEAD": "", "POLL_REMINDER_CHECK_DELAY": "", "POLL_REMINDER_PARTICIPANT_WINDOW": ""}, func() {
		cfg, err := LoadGameConfig()
		if err != nil || cfg.PollReminderLead != DefaultReminderLead || cfg.PollReminderCheckDelay != time.Minute || cfg.PollReminderParticipantWindow != DefaultParticipantWindow {
			t.Fatal("missing reminder defaults", err)
		}
		t.Setenv("POLL_REMINDER_PARTICIPANT_WINDOW", "72h")
		t.Setenv("POLL_REMINDER_CHECK_DELAY", "15s")
		t.Setenv("POLL_REMINDER_LEAD", "8m")
		cfg, err = LoadGameConfig()
		if err != nil || cfg.PollReminderParticipantWindow != 72*time.Hour || cfg.PollReminderCheckDelay != 15*time.Second || cfg.PollReminderLead != 8*time.Minute {
			t.Fatal("lost split reminder settings", err)
		}
		t.Setenv("POLL_REMINDER_CHECK_DELAY", "0s")
		if _, err = LoadGameConfig(); err == nil {
			t.Fatal("allowed busy loop")
		}
		t.Setenv("POLL_REMINDER_LEAD", "0s")
		if _, err = LoadGameConfig(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestReportLeadAcrossRoles(t *testing.T) {
	withEnv(t, validEnv(), func() {
		for raw, want := range map[string]time.Duration{"": DefaultEventEveLead, "-1h": -time.Hour, "9h": 9 * time.Hour} {
			t.Setenv("EVENT_EVE_LEAD", raw)
			for _, load := range []func() (Config, error){LoadConfig, LoadWorkerConfig, LoadDeliveryConfig, LoadGameConfig, LoadAPIConfig} {
				cfg, err := load()
				if err != nil || cfg.EventEveLead != want {
					t.Fatalf("inconsistent lead %q: %v %v", raw, cfg.EventEveLead, err)
				}
			}
		}
	})
}

func TestSchedulerUsesOnlyOperationalSettings(t *testing.T) {
	withEnv(t, map[string]string{
		"TELEGRAM_BOT_TOKEN": "fixture", "TELEGRAM_WEBHOOK_SECRET": "unused",
		"PANDASCORE_TOKEN": "unused", "OPENROUTER_API_KEY": "unused", "APIFY_TOKEN": "unused",
		"ODDSPAPI_KEY": "unused", "VALVE_VRS_SYNC_INTERVAL": "invalid", "EVENT_EVE_LEAD": "invalid",
		"CREST_EMOJI_OWNER_ID": "invalid", "POLL_REMINDER_LEAD": "invalid",
		"MINIAPP_URL": "https://example.test/", "WATCHDOG_INTERVAL": "3m", "DIGEST_CHECK_DELAY_MS": "90000",
		"DEPLOY_NOTIFY_CHAT_IDS": "123", "WEBHOOK_BACKLOG_ALERT": "77",
	}, func() {
		cfg, err := LoadSchedulerConfig()
		if err != nil || cfg.Telegram.Token == "" || cfg.Telegram.WebhookSecret != "" || cfg.PandaScore.Token != "" || cfg.OpenRouterAPIKey != "" || cfg.Enrichment.OddsPAPIKey != "" || cfg.Enrichment.HLTVAPIToken != "" || cfg.CrestEmojiOwnerID != 0 {
			t.Fatal("scheduler credential isolation", err)
		}
		if cfg.WatchdogInterval != 3*time.Minute || cfg.DigestCheckDelay != 90*time.Second || cfg.DeliveryBacklogAlert != 77 || len(cfg.TeamMatchOperatorChatIDs) != 1 || cfg.MiniAppURL != "https://example.test/" {
			t.Fatal("missing scheduler settings")
		}
		t.Setenv("TELEGRAM_WEBHOOK_SECRET", "")
		if _, err := LoadSchedulerConfig(); err != nil {
			t.Fatal(err)
		}
		t.Setenv("DIGEST_CHECK_DELAY_MS", "0")
		if _, err := LoadSchedulerConfig(); err == nil {
			t.Fatal("accepted busy loop")
		}
		t.Setenv("DIGEST_CHECK_DELAY_MS", "")
		t.Setenv("TELEGRAM_BOT_TOKEN", "")
		if _, err := LoadSchedulerConfig(); err == nil {
			t.Fatal("scheduler needs Telegram for commands and webhook checks")
		}
	})
}

func TestStandardRoleConfig(t *testing.T) {
	withEnv(t, map[string]string{"TELEGRAM_BOT_TOKEN": "fixture", "TELEGRAM_WEBHOOK_SECRET": "unused", "OPENROUTER_API_KEY": " fixture ", "PANDASCORE_TOKEN": "fixture", "DATABASE_POOL_SIZE": ""}, func() {
		t.Setenv("DIGEST_CHECK_DELAY_MS", "12345")
		game, err := LoadGameSchedulerConfig()
		if err != nil || game.DatabasePoolSize != 20 || game.Telegram.Token == "" || game.Telegram.WebhookSecret != "" || game.OpenRouterAPIKey != "" || game.PandaScore.Token != "" || game.DigestCheckDelay.Milliseconds() != 12345 {
			t.Fatal("game scheduler config", err)
		}
		data, err := LoadDataConfig()
		if err != nil {
			t.Fatal(err)
		}
		both, err := LoadDataIntelligenceConfig()
		if err != nil || both.Telegram.Token != "" || both.OpenRouterAPIKey != "fixture" || both.DatabasePoolSize != data.DatabasePoolSize+1 {
			t.Fatal("combined collector config", err)
		}
		t.Setenv("DATABASE_POOL_SIZE", strconv.Itoa(data.DatabasePoolSize-1))
		if _, err := LoadDataIntelligenceConfig(); err == nil {
			t.Fatal("missing AI lock capacity")
		}
		t.Setenv("OPENROUTER_API_KEY", "")
		if cfg, err := LoadDataIntelligenceConfig(); err != nil || cfg.OpenRouterAPIKey != "" {
			t.Fatal("AI must be optional", err)
		}
		t.Setenv("DATABASE_POOL_SIZE", "19")
		if _, err := LoadGameSchedulerConfig(); err == nil {
			t.Fatal("undersized game scheduler")
		}
	})
}
