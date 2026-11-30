package discovery

import (
	"context"
	"sync"
)

// Monitor collects telemetry for one kind of discovered software. It is
// run on the stats cadence for every detection whose rule names it,
// while that software is installed and has been seen active.
//
// Collect returns a JSON-serializable snapshot. Returning an error marks
// the snapshot as status "error" server-side (e.g. "Docker daemon not
// reachable"), which policies can alert on — so an error should mean the
// software is unhealthy, not merely that the monitor had a hiccup.
type Monitor interface {
	Name() string
	Collect(ctx context.Context, d Detection) (any, error)
}

var (
	monitorsMu sync.RWMutex
	monitors   = map[string]Monitor{}
)

// RegisterMonitor makes a monitor available to rules naming it.
// Built-in monitors register themselves in init().
func RegisterMonitor(m Monitor) {
	monitorsMu.Lock()
	defer monitorsMu.Unlock()
	monitors[m.Name()] = m
}

func lookupMonitor(name string) Monitor {
	monitorsMu.RLock()
	defer monitorsMu.RUnlock()
	return monitors[name]
}

// MonitorSnapshot is one monitor's result as uploaded to the server.
type MonitorSnapshot struct {
	Status string `json:"status"` // "ok" | "error"
	Error  string `json:"error,omitempty"`
	Data   any    `json:"data,omitempty"`
}
