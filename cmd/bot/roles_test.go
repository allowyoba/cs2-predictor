package main

import (
	"os"
	"regexp"
	"testing"
)

func TestRoleOwnership(t *testing.T) {
	for name, owner := range map[string]runtimeRole{
		"database-state": roleAPI, "player-activity": roleAPI,
		"retention": roleMaintenance, "search-key-backfill": roleMaintenance, "outbox": roleWorker, "confirm-results": roleWorker,
		"odds-lifecycle": roleScheduler, "check-poll-deadlines": roleScheduler,
		"ai-predictions": roleIntelligence, "shadow-example": roleScheduler,
	} {
		for _, role := range []runtimeRole{roleAll, roleAPI, roleWorker, roleScheduler, roleMaintenance, roleIntelligence} {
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
	if len(names) == 0 || roleAll.runs("unassigned") {
		t.Fatal("timer registry is not enforced")
	}
	for _, m := range names {
		name := string(m[1])
		owners := 0
		for _, role := range []runtimeRole{roleAPI, roleWorker, roleScheduler, roleMaintenance, roleIntelligence} {
			if role.runs(name) {
				owners++
			}
		}
		if owners != 1 || !roleAll.runs(name) {
			t.Errorf("%s has %d split owners", name, owners)
		}
	}
}
