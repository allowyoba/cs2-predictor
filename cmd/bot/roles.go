package main

type runtimeRole string

const (
	roleDelivery     runtimeRole = "delivery"
	roleGame         runtimeRole = "game"
	roleData         runtimeRole = "data"
	roleAll          runtimeRole = "all"
	roleAPI          runtimeRole = "api"
	roleWorker       runtimeRole = "worker"
	roleScheduler    runtimeRole = "scheduler"
	roleMaintenance  runtimeRole = "maintenance"
	roleIntelligence runtimeRole = "intelligence"
)

func (r runtimeRole) servesAPI() bool { return r == roleAll || r == roleAPI }
func (r runtimeRole) schedules() bool { return r == roleAll || r == roleScheduler }

func (r runtimeRole) runs(name string) bool {
	switch name {
	case "database-state", "player-activity":
		return r.servesAPI()
	case "outbox", "repair-poll-publications":
		return r == roleAll || r == roleDelivery
	case "confirm-results":
		return r == roleAll || r == roleWorker
	case "enrichment-cache-hltv", "enrichment-cache-valve-apify",
		"enrichment-hltv-rankings", "enrichment-valve-vrs", "enrichment-valve-vrs-apify", "enrichment-opendota-rankings",
		"check-poll-deadlines", "synchronize-matches", "discover-events", "roster-sync", "market-previews", "shadow-PROPLINE", "shadow-MOVIODDS", "shadow-ODDSLINK":
		return r == roleAll || r == roleData
	case "ai-predictions":
		return r == roleAll || r == roleIntelligence
	case "retention", "search-key-backfill":
		return r == roleAll || r == roleMaintenance
	case "apply-poll-deadlines", "event-reactions", "apply-match-snapshots", "repair-match-settlements",
		"retry-match-settlements", "reconcile-event-completions", "reconcile-event-offers",
		"odds-lifecycle", "close-due-polls":
		return r == roleGame || r == roleAll
	case "schedule-result-confirmation", "menu-cleanup", "topic-schedules",
		"digests", "holiday-greetings", "annual-election", "event-eve",
		"poll-reminders", "webhook-watchdog", "dead-letter-watch", "host-monitor", "logo-mirror", "crest-emoji":
		return r.schedules()
	default:
		return false
	}
}
