package httpapi

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"time"

	"cybersport-predictor/internal/app"
	"cybersport-predictor/internal/domain/enrichment"
)

// DBPinger is satisfied by *pgxpool.Pool — kept as a narrow interface here
// so this package doesn't need to import the postgres adapter just for a
// health check.
type DBPinger interface {
	Ping(ctx context.Context) error
}

type EnrichmentStates interface {
	States(context.Context, []enrichment.Source) (map[enrichment.Source]*enrichment.SyncState, error)
}

// livenessHandler always reports healthy once the process is up: process
// alive, no external dependency checked. That is what the image's own
// HEALTHCHECK and the development stack poll. A deploy waits on
// readinessHandler instead, since it needs to know migrations ran.
func livenessHandler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"status": "UP"})
	}
}

// readinessHandler reports DOWN if the database is unreachable, and
// additionally reports the competition-providers health indicator so
// orchestrators can tell a healthy-but-stale-data instance apart from one
// that's still starting. A nil pool skips the DB check (used only
// by tests that don't wire one).
//
// enrichmentState/enrichmentSources report each enabled enrichment
// provider's (Valve VRS, ...) sync status for observability only: an
// optional enrichment source being down must never make the whole
// instance report unready, so nothing here touches overall/dbStatus.
func readinessHandler(gateway *app.CompetitionProviderGateway, pool DBPinger, enrichmentState EnrichmentStates, enrichmentSources []enrichment.Source) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
		defer cancel()
		components := map[string]any{}
		overall := "UP"
		if gateway != nil {
			status, details := gateway.Readiness(ctx)
			components["competitionProviders"] = map[string]any{"status": string(status), "details": map[string]any{
				"configured": details["configured"], "lastSuccess": details["lastSuccess"], "openCircuits": details["openCircuits"],
			}}
			if status == app.HealthDown {
				overall = "DOWN"
			}
		} else if pool == nil {
			overall = "DOWN"
		}

		if pool != nil {
			dbStatus := "UP"
			dbDetails := map[string]any{}
			if err := pool.Ping(ctx); err != nil {
				dbStatus = "DOWN"
				overall = "DOWN"
			}
			components["database"] = map[string]any{"status": dbStatus, "details": dbDetails}
		}

		if enrichmentState != nil && len(enrichmentSources) > 0 && ctx.Err() == nil {
			components["enrichment"] = enrichmentHealth(ctx, enrichmentState, enrichmentSources)
		}

		w.Header().Set("Content-Type", "application/json")
		if overall == "DOWN" {
			w.WriteHeader(http.StatusServiceUnavailable)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"status": overall, "components": components})
	}
}

// versionHandler reports build metadata — useful for confirming which
// image/commit is running in a given environment.
func versionHandler(version, commit, buildTime string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"version": version, "commit": commit, "buildTime": buildTime,
		})
	}
}

func enrichmentHealth(ctx context.Context, enrichmentState EnrichmentStates, enrichmentSources []enrichment.Source) map[string]any {
	states, err := enrichmentState.States(ctx, enrichmentSources)
	enrichmentComponents := map[string]any{}
	for _, source := range enrichmentSources {
		if ctx.Err() != nil {
			break
		}
		st := states[source]
		if err != nil || st == nil {
			enrichmentComponents[string(source)] = map[string]any{"status": "UNKNOWN", "details": map[string]any{}}
			continue
		}
		sourceStatus := "UP"
		if st.LastSuccessAt == nil {
			sourceStatus = "UNKNOWN"
		}
		if st.ConsecutiveFailures > 0 {
			sourceStatus = "DOWN"
		}
		channels := slices.Clone(st.Channels)
		for i := range channels {
			channels[i].LastError = ""
		}
		enrichmentComponents[string(source)] = map[string]any{"status": sourceStatus, "details": map[string]any{
			"lastSuccessAt":      st.LastSuccessAt,
			"appliedPublishedAt": st.AppliedPublishedAt,
			"channels":           channels, "activeChannel": st.ActiveChannel,
			"lastErrorAt":         st.LastErrorAt,
			"consecutiveFailures": st.ConsecutiveFailures,
		}}
	}
	return enrichmentComponents
}
