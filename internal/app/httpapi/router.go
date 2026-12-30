package httpapi

import (
	"log/slog"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/competition"
	"cybersport-predictor/internal/domain/enrichment"
	"cybersport-predictor/internal/miniapp"
	"cybersport-predictor/internal/platform/common"
)

// Package httpapi is the bot's HTTP surface: the Telegram webhook route
// and the health, metrics and version endpoints the container, compose
// healthcheck and reverse proxy expect. It is separate from the app
// package — which orchestrates the background jobs — so that neither
// concern has to be read to change the other; the dependency only runs
// one way, from here into app.

// RouterDeps are the dependencies NewRouter wires into the HTTP mux.
type RouterDeps struct {
	InternalOnly bool
	Webhook      http.Handler
	Gateway      *app.CompetitionProviderGateway
	Registry     *prometheus.Registry
	Pool         DBPinger // nil is allowed; readiness then skips the DB check

	// EnrichmentState/EnrichmentSources report enabled enrichment providers'
	// sync status on /healthz/ready for observability only — nil/empty
	// skips that section entirely (used by tests and when no enrichment
	// provider is configured).
	EnrichmentState   enrichment.SyncStateRepository
	EnrichmentSources []enrichment.Source

	// Metrics/Log, when both set, wrap the webhook route with panic
	// recovery and request metrics (see withObservability). Either left
	// nil skips that wrapping — used by tests that don't wire a full
	// Metrics/logger.
	Metrics *app.Metrics
	Log     *slog.Logger
	// WebhookRateLimit bounds accepted webhook requests; its zero value
	// disables the limiter (see withRateLimit).
	WebhookRateLimit app.WebhookRateLimitConfig

	// MiniApp wires the authenticated half of the Mini App API — the
	// endpoints about one person. Left zero, those routes answer 503
	// rather than disappearing: a client that can't tell "not deployed"
	// from "wrong URL" retries the wrong thing.
	MiniApp MiniAppDeps

	// MiniAppHistory backs the history screen. Separate from MiniApp
	// because it is a different repository in the composition root, and
	// bundling them would make one nil turn both off.
	MiniAppHistory MiniAppHistory
	// MiniAppActive backs the two screens that aren't about the past:
	// predictions still running, and medals per chat.
	MiniAppActive MiniAppActive

	// Teams backs the Mini App's team/crest endpoint. Nil leaves the route
	// registered but answering 503, which is a clearer signal to a client
	// than a 404 on a path that does exist in other deployments.
	MatchCards competition.Catalog
	Menu       common.MenuSurface
	Teams      TeamCatalog
	// Logos serves the mirrored crests; nil leaves the app drawing
	// initials, which is its fallback for a team with no picture anyway.
	Logos MiniAppLogos
	// MiniAppSettings, Switches and MiniAppAuthz back the settings screens:
	// the same settings the bot offers in a private chat, offered in the
	// app as well. Any of them missing turns those endpoints off.
	// MiniAppFacts backs the segment screens: format and stage, mistakes,
	// the fingerprint and opponent strength, all from one read.
	MiniAppFacts    MiniAppFacts
	MiniAppSettings MiniAppSettings
	Switches        common.NotifySwitchboard
	MiniAppAuthz    MiniAppAuthorizer

	// Version/Commit/BuildTime are reported by GET /version — set via
	// -ldflags at build time (see Makefile and docker/Dockerfile),
	// "dev"/"unknown" for
	// a plain `go build`/`go run`.
	Version   string
	Commit    string
	BuildTime string
}

// NewRouter builds the HTTP mux: the Telegram webhook plus health, metrics,
// and version endpoints, matched to what the image HEALTHCHECK, the
// Compose healthchecks and the Caddy path allow-list in docker/ expect.
func NewRouter(deps RouterDeps) http.Handler {
	instrument := func(route string, handler http.Handler) http.Handler {
		if deps.Metrics == nil || deps.Log == nil {
			return handler
		}
		return withObservability(route, handler, deps.Metrics, deps.Log)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /healthz/live", instrument("health_live", livenessHandler()))
	mux.Handle("GET /healthz/ready", instrument("health_ready", readinessHandler(deps.Gateway, deps.Pool, deps.EnrichmentState, deps.EnrichmentSources)))
	mux.Handle("GET /metrics", promhttp.HandlerFor(deps.Registry, promhttp.HandlerOpts{}))
	mux.Handle("GET /version", instrument("version", versionHandler(deps.Version, deps.Commit, deps.BuildTime)))
	if deps.InternalOnly {
		return mux
	}
	webhook := deps.Webhook
	webhook = withRateLimit(webhook, deps.WebhookRateLimit)
	if deps.Metrics != nil && deps.Log != nil {
		webhook = withObservability("telegram_webhook", webhook, deps.Metrics, deps.Log)
	}

	mux.Handle("POST /telegram/webhook", webhook)
	// The Mini App's own surface. Versioned in the path from its first
	// endpoint: a Mini App is a shipped client that keeps running against
	// whatever it was built for, so breaking changes need somewhere to go.
	miniappTeams := instrument("miniapp_teams", teamsHandler(deps.Teams, deps.Logos))
	mux.Handle("GET /api/miniapp/v1/teams", miniappTeams)
	mux.Handle("GET /api/miniapp/v1/matches/{id}/card", matchCardHandler(deps.MatchCards, deps.Logos))
	mux.Handle("GET /api/miniapp/v1/me/year-election", instrument("miniapp_election", electionViewHandler(deps.MiniApp, deps.MiniAppActive, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/year-awards", instrument("miniapp_awards", yearAwardsHandler(deps.MiniApp, deps.MiniAppAuthz)))
	mux.Handle("POST /api/miniapp/v1/me/menu", instrument("miniapp_menu", menuHandler(deps.MiniApp, deps.Menu)))
	mux.Handle("GET /api/miniapp/v1/me/admin", instrument("miniapp_admin", adminMenuHandler(deps.MiniApp, deps.Menu)))
	mux.Handle("GET /api/miniapp/v1/games/{code}/logo", instrument("miniapp_game_logo", gameLogoHandler(deps.Logos)))
	mux.Handle("GET /api/miniapp/v1/teams/{id}/logo", instrument("miniapp_logo", logoHandler(deps.Logos)))
	mux.Handle("GET /api/miniapp/v1/me/dashboard", instrument("miniapp_dashboard", dashboardHandler(deps.MiniApp, deps.MiniAppActive)))
	mux.Handle("GET /api/miniapp/v1/me/active", instrument("miniapp_active", activeHandler(deps.MiniApp, deps.MiniAppActive, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/schedule", instrument("miniapp_schedule", scheduleHandler(deps.MiniApp, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/schedule/{format}", instrument("miniapp_schedule", scheduleHandler(deps.MiniApp, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/comparison", instrument("miniapp_comparison", comparisonHandler(deps.MiniApp, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/progress", instrument("miniapp_progress", progressHandler(deps.MiniApp, deps.MiniAppActive, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/records", instrument("miniapp_records", menuLanding(deps.MiniApp, deps.Menu, "cup:records")))
	mux.Handle("GET /api/miniapp/v1/me/favorites", instrument("miniapp_favorites", menuLanding(deps.MiniApp, deps.Menu, "fav:list:m")))
	mux.Handle("GET /api/miniapp/v1/me/league", instrument("miniapp_league", menuLanding(deps.MiniApp, deps.Menu, "cup:month")))
	mux.Handle("GET /api/miniapp/v1/me/weekly", instrument("miniapp_weekly", menuLanding(deps.MiniApp, deps.Menu, "cup:week")))
	mux.Handle("GET /api/miniapp/v1/me/duels", instrument("miniapp_duels", menuLanding(deps.MiniApp, deps.Menu, "vs:home")))
	mux.Handle("POST /api/miniapp/v1/me/playoffs/pick", playoffPickHandler(deps.MiniApp, deps.MiniAppAuthz))
	mux.Handle("GET /api/miniapp/v1/me/playoffs", instrument("miniapp_playoffs", playoffsHandler(deps.MiniApp, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/chats", instrument("miniapp_chats", chatsHandler(deps.MiniApp, deps.MiniAppActive)))
	mux.Handle("GET /api/miniapp/v1/me/history", instrument("miniapp_history", historyHandler(deps.MiniApp, deps.MiniAppHistory, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/results", instrument("miniapp_results", resultsHandler(deps.MiniApp)))
	mux.Handle("GET /api/miniapp/v1/me/segments", instrument("miniapp_segments", segmentsHandler(deps.MiniApp, deps.MiniAppFacts)))
	mux.Handle("POST /api/miniapp/v1/me/support/invoice", instrument("miniapp_donation_invoice", donationInvoiceHandler(deps.MiniApp)))
	mux.Handle("GET /api/miniapp/v1/me/settings", instrument("miniapp_settings", settingsHandler(deps.MiniApp, deps.MiniAppSettings, deps.Switches, deps.MiniAppAuthz)))
	mux.Handle("PATCH /api/miniapp/v1/me/settings", instrument("miniapp_settings_patch", patchSettingsHandler(deps.MiniApp, deps.MiniAppSettings, deps.Switches, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/chats/{id}/settings", instrument("miniapp_chat_settings", getChatSettingsHandler(deps.MiniApp, deps.MiniAppSettings, deps.Switches, deps.MiniAppAuthz)))
	mux.Handle("PATCH /api/miniapp/v1/chats/{id}/settings", instrument("miniapp_chat_settings_patch", patchChatSettingsHandler(deps.MiniApp, deps.MiniAppSettings, deps.Switches, deps.MiniAppAuthz)))
	mux.Handle("GET /api/miniapp/v1/me/access", instrument("miniapp_access", accessHandler(deps.MiniApp)))
	mux.Handle("POST /api/miniapp/v1/me/access", instrument("miniapp_access_request", accessHandler(deps.MiniApp)))
	// The Mini App's own page, served from the binary. See
	// internal/miniapp for why it is embedded rather than deployed as
	// files next to the reverse proxy.
	if page, err := miniapp.Handler("/app/"); err == nil {
		mux.Handle("GET /app/", instrument("miniapp_page", page))
	} else if deps.Log != nil {
		deps.Log.Error("mini app assets unavailable, its page will 404", "error", err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler, pattern := mux.Handler(r)
		if pattern == "" {
			instrument("unmatched", handler).ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
}
