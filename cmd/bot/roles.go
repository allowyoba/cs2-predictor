package main

import "strings"

type runtimeRole string

const (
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
	case "outbox", "confirm-results":
		return r == roleAll || r == roleWorker
	case "ai-predictions":
		return r == roleAll || r == roleIntelligence
	case "retention", "search-key-backfill":
		return r == roleAll || r == roleMaintenance
	case "schedule-result-confirmation", "menu-cleanup", "discover-events", "synchronize-matches", "repair-match-settlements",
		"retry-match-settlements", "reconcile-event-completions", "reconcile-event-offers", "roster-sync",
		"odds-lifecycle", "market-previews", "topic-schedules", "repair-poll-publications", "check-poll-deadlines",
		"close-due-polls", "digests", "holiday-greetings", "annual-election", "event-eve",
		"poll-reminders", "webhook-watchdog", "dead-letter-watch", "host-monitor", "logo-mirror", "crest-emoji":
		return r.schedules()
	default:
		return r.schedules() && (strings.HasPrefix(name, "shadow-") || strings.HasPrefix(name, "enrichment-"))
	}
}
