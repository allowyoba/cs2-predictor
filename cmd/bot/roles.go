package main

type runtimeRole string

const (
	roleGameScheduler    runtimeRole = "game-scheduler"
	roleDataIntelligence runtimeRole = "data-intelligence"
	roleMedia            runtimeRole = "media"
	roleDelivery         runtimeRole = "delivery"
	roleGame             runtimeRole = "game"
	roleData             runtimeRole = "data"
	roleAll              runtimeRole = "all"
	roleAPI              runtimeRole = "api"
	roleWorker           runtimeRole = "worker"
	roleScheduler        runtimeRole = "scheduler"
	roleMaintenance      runtimeRole = "maintenance"
	roleIntelligence     runtimeRole = "intelligence"
)

func (r runtimeRole) servesAPI() bool { return r.owns(roleAPI) }
func (r runtimeRole) schedules() bool { return r.owns(roleScheduler) }

func (r runtimeRole) owns(owner runtimeRole) bool {
	return r == roleAll || r == owner ||
		r == roleGameScheduler && (owner == roleGame || owner == roleScheduler) ||
		r == roleDataIntelligence && (owner == roleData || owner == roleIntelligence)
}

func (r runtimeRole) splitGame() bool { return r == roleGame || r == roleGameScheduler }

func (r runtimeRole) runs(name string) bool {
	switch name {
	case "database-state", "player-activity":
		return r.owns(roleAPI)
	case "recover-odds-votes":
		return r.splitGame()
	case "crest-cache":
		return r == roleAPI
	case "topic-schedules", "annual-election", "menu-cleanup", "crest-emoji", "outbox", "repair-poll-publications", "close-due-polls":
		return r.owns(roleDelivery)
	case "prepare-digests":
		return r == roleWorker
	case "confirm-results", "event-eve", "holiday-greetings":
		return r.owns(roleWorker)
	case "cs2-map-refresh", "logo-mirror", "enrichment-cache-hltv", "enrichment-cache-valve-apify",
		"enrichment-hltv-rankings", "enrichment-valve-vrs", "enrichment-valve-vrs-apify", "enrichment-opendota-rankings",
		"check-poll-deadlines", "synchronize-matches", "discover-events", "roster-sync", "market-previews", "shadow-PROPLINE", "shadow-MOVIODDS", "shadow-ODDSLINK":
		return r.owns(roleData)
	case "ai-predictions":
		return r.owns(roleIntelligence)
	case "retention", "search-key-backfill":
		return r.owns(roleMaintenance)
	case "recover-poll-votes", "apply-poll-deadlines", "event-reactions", "apply-match-snapshots", "repair-match-settlements",
		"retry-match-settlements", "reconcile-event-completions", "reconcile-event-offers",
		"poll-reminders", "odds-lifecycle":
		return r.owns(roleGame)
	case "schedule-result-confirmation", "digests",
		"webhook-watchdog", "dead-letter-watch", "host-monitor":
		return r.schedules()
	default:
		return false
	}
}
