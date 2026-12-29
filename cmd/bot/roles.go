package main

type runtimeRole string

const (
	roleAll       runtimeRole = "all"
	roleAPI       runtimeRole = "api"
	roleWorker    runtimeRole = "worker"
	roleScheduler runtimeRole = "scheduler"
)

func (r runtimeRole) servesAPI() bool { return r == roleAll || r == roleAPI }
func (r runtimeRole) schedules() bool { return r == roleAll || r == roleScheduler }

func (r runtimeRole) runs(name string) bool {
	switch name {
	case "database-state", "player-activity":
		return r.servesAPI()
	case "outbox", "confirm-results":
		return r == roleAll || r == roleWorker
	default:
		return r.schedules()
	}
}
