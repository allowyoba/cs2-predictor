package main

import (
	"os"
	"regexp"
	"testing"

	"cybersport-predictor/internal/app"
)

func TestRoleOwnership(t *testing.T) {
	for name, owner := range map[string]runtimeRole{
		"topic-schedules": roleDelivery, "annual-election": roleDelivery, "menu-cleanup": roleDelivery, "crest-emoji": roleDelivery, "logo-mirror": roleData, "cs2-map-refresh": roleData,
		"database-state": roleAPI, "player-activity": roleAPI,
		"retention": roleMaintenance, "search-key-backfill": roleMaintenance, "close-due-polls": roleDelivery, "outbox": roleDelivery, "repair-poll-publications": roleDelivery, "confirm-results": roleWorker, "event-eve": roleWorker, "holiday-greetings": roleWorker,
		"synchronize-matches": roleData, "apply-match-snapshots": roleGame, "discover-events": roleData, "recover-poll-votes": roleGame, "event-reactions": roleGame, "poll-reminders": roleGame, "odds-lifecycle": roleGame, "check-poll-deadlines": roleData, "apply-poll-deadlines": roleGame,
		"ai-predictions": roleIntelligence, "market-previews": roleData, "shadow-PROPLINE": roleData, "shadow-MOVIODDS": roleData, "shadow-ODDSLINK": roleData,
	} {
		for _, role := range []runtimeRole{roleAll, roleAPI, roleWorker, roleDelivery, roleGame, roleScheduler, roleMaintenance, roleIntelligence, roleData, roleMedia} {
			if role.runs(name) != (role == roleAll || role == owner) {
				t.Errorf("unexpected ownership %s %s", role, name)
			}
		}
	}
}

func TestEveryTimerHasOneSplitOwner(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	names := regexp.MustCompile(`runBackground(?:After)?\("([^"]+)"`).FindAllSubmatch(src, -1)
	if len(names) == 0 || roleAll.runs("unassigned") || roleAll.runs("shadow-new") || roleAll.runs("enrichment-new") {
		t.Fatal("timer registry is not enforced")
	}
	for _, m := range names {
		name := string(m[1])
		if name == "shadow-" || name == "enrichment-" {
			continue
		}
		owners := 0
		for _, role := range []runtimeRole{roleAPI, roleWorker, roleDelivery, roleGame, roleScheduler, roleMaintenance, roleIntelligence, roleData, roleMedia} {
			if role.runs(name) {
				owners++
			}
		}
		if name == "crest-cache" {
			if owners != 1 || !roleAPI.runs(name) || roleAll.runs(name) {
				t.Fatal("only split API refreshes its local crest cache separately")
			}
			continue
		}
		if name == "prepare-digests" {
			if owners != 1 || !roleWorker.runs(name) || roleAll.runs(name) {
				t.Fatal("only split worker prepares digests separately")
			}
			continue
		}
		if name == "recover-odds-votes" {
			if owners != 1 || !roleGame.runs(name) || roleAll.runs(name) {
				t.Fatal("only split game may schedule odds vote recovery")
			}
			continue
		}
		if owners != 1 || !roleAll.runs(name) {
			t.Errorf("%s has %d split owners", name, owners)
		}
	}
}

func TestDeclaredProviderJobs(t *testing.T) {
	for _, source := range app.ShadowSources() {
		name := "shadow-" + source
		if !roleData.runs(name) || !roleAll.runs(name) || roleScheduler.runs(name) {
			t.Error("wrong market owner", name)
		}
	}
	src, err := os.ReadFile("enrichment.go")
	if err != nil {
		t.Fatal(err)
	}
	names := regexp.MustCompile(`backgroundJob\{"([^"]+)"`).FindAllSubmatch(src, -1)
	if len(names) == 0 {
		t.Fatal("no registered enrichment jobs")
	}
	for _, match := range names {
		name := "enrichment-" + string(match[1])
		if !roleData.runs(name) || roleScheduler.runs(name) || !roleAll.runs(name) {
			t.Error("missing provider owner", name)
		}
	}
}

func TestStandardRoleOwnership(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	names := []string{"enrichment-valve-vrs", "enrichment-cache-hltv", "shadow-PROPLINE"}
	for _, m := range regexp.MustCompile(`runBackground(?:After)?\("([^"]+)"`).FindAllSubmatch(src, -1) {
		names = append(names, string(m[1]))
	}
	for _, name := range names {
		if roleGameScheduler.runs(name) != (roleGame.runs(name) || roleScheduler.runs(name)) ||
			roleDataIntelligence.runs(name) != (roleData.runs(name) || roleIntelligence.runs(name)) {
			t.Errorf("wrong standard owner for %s", name)
		}
	}
}
