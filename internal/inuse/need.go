package inuse

import "fmt"

// Need says why a cluster needs an image. A lower value is more urgent.
type Need int

const (
	Running   Need = iota + 1 // a pod runs it now
	Scheduled                 // a workload starts its next pod from it, such as a CronJob
	Rollback                  // only an older version of a Deployment uses it
)

// Needs lists every need, the most urgent first.
var Needs = []Need{Running, Scheduled, Rollback}

func (n Need) String() string {
	switch n {
	case Running:
		return "running"
	case Scheduled:
		return "scheduled"
	case Rollback:
		return "rollback"
	default:
		return fmt.Sprintf("Need(%d)", int(n))
	}
}
