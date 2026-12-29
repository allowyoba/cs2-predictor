package main

import "testing"

func TestRoleOwnership(t *testing.T) {
	for name, owner := range map[string]runtimeRole{
		"database-state": roleAPI, "player-activity": roleAPI,
		"outbox": roleWorker, "confirm-results": roleWorker,
		"odds-lifecycle": roleScheduler, "check-poll-deadlines": roleScheduler,
		"ai-predictions": roleScheduler, "shadow-example": roleScheduler,
	} {
		for _, role := range []runtimeRole{roleAll, roleAPI, roleWorker, roleScheduler} {
			if role.runs(name) != (role == roleAll || role == owner) {
				t.Errorf("unexpected ownership %s %s", role, name)
			}
		}
	}
}
