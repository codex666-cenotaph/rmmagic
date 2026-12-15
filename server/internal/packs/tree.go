package packs

import (
	"github.com/google/uuid"
)

// Node kinds of the health tree.
const (
	NodeDevice   = "device"
	NodePack     = "pack"
	NodeInstance = "instance"
)

// Node is one node of a device's health tree. The shape is fixed (no
// class/relationship model): the device at the top; under it the
// packs with parent "device" (Agent, OS, CPU, Memory, Disks, Hardware,
// imported hardware packs); application packs (parent "os") under the
// OS node; and at most one instance level under a pack node (mounts,
// containers, cluster nodes, services, components).
//
// A node's state is the worst of its own rule results and its children
// (critical > warning > unknown > healthy).
type Node struct {
	// ID is unique within the tree: "device", the pack id, or
	// "<pack id>:<instance>".
	ID       string `json:"id"`
	Kind     string `json:"kind"`
	PackID   string `json:"pack_id,omitempty"`
	Instance string `json:"instance,omitempty"`
	Name     string `json:"name"`
	// Label names what an instance is (Mount, Container, Service, ...).
	Label string `json:"label,omitempty"`
	State State  `json:"state"`
	// AssignmentID is the nearest assignment of a pack node; nil for
	// the device, instance nodes and an implicit OS node.
	AssignmentID *uuid.UUID   `json:"assignment_id,omitempty"`
	Rules        []RuleResult `json:"rules,omitempty"`
	Children     []*Node      `json:"children,omitempty"`
}

// rollup is the worst of a node's rule results and children.
func rollup(n *Node) State {
	s := StateNone
	for _, r := range n.Rules {
		s = Worst(s, r.State)
	}
	for _, c := range n.Children {
		s = Worst(s, c.State)
	}
	return s
}

// osNodeName names the OS node when the OS pack itself is not assigned
// but applications under it are.
const osNodeName = "Operating system"

// buildTree places evaluated pack nodes under the device. nodes are in
// tree order (Effective is sorted).
func buildTree(st DeviceState, eff Effective, nodes []*Node) Node {
	root := Node{ID: "device", Kind: NodeDevice, Name: st.Hostname}
	var osNode *Node
	var apps []*Node
	for _, n := range nodes {
		parent := ParentDevice
		if ep := eff.Pack(n.PackID); ep != nil {
			parent = ep.Pack.Parent
		}
		if parent == ParentOS {
			apps = append(apps, n)
			continue
		}
		if n.PackID == CoreOS {
			osNode = n
		}
		root.Children = append(root.Children, n)
	}
	if len(apps) > 0 {
		if osNode == nil {
			osNode = &Node{ID: CoreOS, Kind: NodePack, PackID: CoreOS, Name: osNodeName}
			// Keep the fixed order: the OS right after the agent.
			at := 0
			if len(root.Children) > 0 && root.Children[0].PackID == CoreAgent {
				at = 1
			}
			root.Children = append(root.Children[:at], append([]*Node{osNode}, root.Children[at:]...)...)
		}
		osNode.Children = append(osNode.Children, apps...)
		osNode.State = rollup(osNode)
	}
	root.State = rollup(&root)
	return root
}
