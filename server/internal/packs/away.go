package packs

import "time"

// Offline devices (docs/PACKS.md "Offline devices"). Offline is normal
// for end-user computers. A device that is offline and does not run the
// Agent pack's "offline" rule keeps its last known health tree instead
// of turning unknown: a laptop that was at disk warning when it was
// closed still shows that warning, marked "offline, as of <time>". Only
// the Agent pack's node is evaluated live (its "not seen" rule is about
// being offline). Alerts are unaffected: stale data never fires or
// resolves anything, so open alerts stay held exactly as before.

// AwayAfter is how long a device must be silent before it counts as
// away. Shorter than the services freshness window minus one stats
// interval, so the tree it keeps was computed on fresh data.
const AwayAfter = 3 * time.Minute

// RuleOffline is the Agent pack's server offline rule; RuleNotSeen its
// long-horizon rule for workstations.
const (
	RuleOffline = "offline"
	RuleNotSeen = "not_seen"
)

// Away reports whether a device counts as away: silent for AwayAfter and
// not running the offline rule (it is allowed to be offline).
func Away(now time.Time, lastSeen *time.Time, eff Effective) bool {
	if lastSeen == nil || now.Sub(*lastSeen) < AwayAfter {
		return false
	}
	return !eff.Configured(CoreAgent, RuleOffline)
}

// KeepTree builds the tree of an away device: the packs of the last
// known tree prev that are still effective, with the Agent pack's node
// taken from the current result. It returns the tree and its rule
// results (what Result.Rules would hold for it). Packs assigned while
// the device was away have no node (no data yet).
func KeepTree(prev Node, cur Result, eff Effective) (Node, []RuleResult) {
	var live *Node
	for _, c := range cur.Tree.Children {
		if c.PackID == CoreAgent {
			live = c
		}
	}
	keep := func(n *Node) bool { return n.PackID != CoreAgent && eff.Pack(n.PackID) != nil }
	root := Node{ID: "device", Kind: NodeDevice, Name: cur.Tree.Name}
	if live != nil {
		root.Children = append(root.Children, live)
	}
	for _, c := range prev.Children {
		switch {
		case c.PackID == CoreOS && eff.Pack(CoreOS) == nil:
			// The implicit OS node: keep it while an application under
			// it is kept.
			n := *c
			n.Children = nil
			for _, a := range c.Children {
				if keep(a) {
					n.Children = append(n.Children, a)
				}
			}
			if len(n.Children) > 0 {
				n.State = rollup(&n)
				root.Children = append(root.Children, &n)
			}
		case c.PackID == CoreOS:
			n := *c
			n.Children = nil
			for _, a := range c.Children {
				if a.Kind == NodeInstance || keep(a) {
					n.Children = append(n.Children, a)
				}
			}
			n.State = rollup(&n)
			root.Children = append(root.Children, &n)
		case keep(c):
			root.Children = append(root.Children, c)
		}
	}
	root.State = rollup(&root)
	return root, flattenRules(&root)
}

// flattenRules collects the rule results of a tree: every pack node's
// rules and its instance nodes' rules.
func flattenRules(n *Node) []RuleResult {
	var out []RuleResult
	out = append(out, n.Rules...)
	for _, c := range n.Children {
		out = append(out, flattenRules(c)...)
	}
	return out
}
