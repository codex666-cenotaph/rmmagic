package exec

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

// OutboxCap bounds the results kept while the server is unreachable; the
// oldest go first. Outputs are capped (outputCapBytes), so this bounds disk.
const OutboxCap = 200

// OutboxKeepSent is how long a delivered result is kept: the protocol has
// no ack for results, so a write that "succeeded" on a connection that
// was already dead looks like a delivery. The server redelivers a command
// it has no result for after every reconnect until the command expires
// (at most a week), and the agent then answers from here.
const OutboxKeepSent = 7 * 24 * time.Hour

// Outbox persists finished command results. A result is written here
// before the command is journaled, so a result whose connection dropped
// (server restart, network blip) is sent on the next connection instead
// of being lost while the journal keeps the command from running twice.
//
// Entries are opaque bytes (the marshaled result message) keyed by command ID.
type Outbox struct {
	mu    sync.Mutex
	path  string
	items map[string]outboxItem
}

type outboxItem struct {
	Data []byte    `json:"data"`
	At   time.Time `json:"at"`
	// Sent: written to a connection once; kept for redeliveries only.
	Sent bool `json:"sent,omitempty"`
}

// OutboxEntry is one pending result.
type OutboxEntry struct {
	CommandID string
	Data      []byte
}

// NewOutbox loads the outbox from stateDir. A corrupt file is dropped
// (its results are lost, as before the outbox existed) rather than
// keeping the agent from starting.
func NewOutbox(stateDir string) (*Outbox, error) {
	o := &Outbox{path: filepath.Join(stateDir, "outbox.json"), items: map[string]outboxItem{}}
	data, err := os.ReadFile(o.path)
	if err != nil {
		if os.IsNotExist(err) {
			return o, nil
		}
		return o, err
	}
	if err := json.Unmarshal(data, &o.items); err != nil {
		o.items = map[string]outboxItem{}
		return o, err
	}
	return o, nil
}

// Put stores (or replaces) the result of commandID.
func (o *Outbox) Put(commandID string, data []byte) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	now := time.Now()
	o.items[commandID] = outboxItem{Data: data, At: now}
	for id, it := range o.items {
		if it.Sent && now.Sub(it.At) > OutboxKeepSent {
			delete(o.items, id)
		}
	}
	// Over the cap: delivered results go first, then the oldest.
	for len(o.items) > OutboxCap {
		var oldest string
		var at time.Time
		var sent bool
		for id, it := range o.items {
			better := oldest == "" || (it.Sent && !sent) || (it.Sent == sent && it.At.Before(at))
			if better {
				oldest, at, sent = id, it.At, it.Sent
			}
		}
		delete(o.items, oldest)
	}
	return o.saveLocked()
}

// Get returns the stored result of commandID, if any.
func (o *Outbox) Get(commandID string) ([]byte, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	it, ok := o.items[commandID]
	return it.Data, ok
}

// MarkSent records that commandID's result was written to a connection.
func (o *Outbox) MarkSent(commandID string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	it, ok := o.items[commandID]
	if !ok || it.Sent {
		return nil
	}
	it.Sent = true
	o.items[commandID] = it
	return o.saveLocked()
}

// Pending lists the results not written to any connection yet, oldest
// first.
func (o *Outbox) Pending() []OutboxEntry {
	o.mu.Lock()
	defer o.mu.Unlock()
	ids := make([]string, 0, len(o.items))
	for id, it := range o.items {
		if !it.Sent {
			ids = append(ids, id)
		}
	}
	sort.Slice(ids, func(i, j int) bool { return o.items[ids[i]].At.Before(o.items[ids[j]].At) })
	out := make([]OutboxEntry, len(ids))
	for i, id := range ids {
		out[i] = OutboxEntry{CommandID: id, Data: o.items[id].Data}
	}
	return out
}

func (o *Outbox) saveLocked() error {
	data, err := json.Marshal(o.items)
	if err != nil {
		return err
	}
	tmp := o.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, o.path)
}
