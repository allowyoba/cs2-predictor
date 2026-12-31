package main

type runtimeRole string

const (
	roleMedia        runtimeRole = "media"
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
	case "recover-odds-votes", "database-state", "player-activity":
		return r.runsAPIJob(name)
	case "outbox", "repair-poll-publications", "close-due-polls":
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
		"odds-lifecycle":
		return r == roleGame || r == roleAll
	case "schedule-result-confirmation", "menu-cleanup", "topic-schedules",
		"digests", "holiday-greetings", "annual-election", "event-eve",
		"poll-reminders", "webhook-watchdog", "dead-letter-watch", "host-monitor", "logo-mirror", "crest-emoji":
		return r.schedules()
	default:
		return false
	}
}

func (r runtimeRole) runsAPIJob(name string) bool {
	// Compact recovers inline before advancing the odds lifecycle.
	return r == roleAPI || (r == roleAll && name != "recover-odds-votes")
}
