package packs

import (
	"embed"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"sync"
)

// Built-in pack ids. They replace the eight policy rule types.
const (
	CoreAgent      = "core.agent"      // offline
	CoreOS         = "core.os"         // service_down
	CoreCPU        = "core.cpu"        // cpu_pct
	CoreMemory     = "core.memory"     // mem_pct
	CoreDisk       = "core.disk"       // disk_pct
	CoreHardware   = "core.hardware"   // hardware
	CoreDocker     = "core.docker"     // docker
	CoreKubernetes = "core.kubernetes" // kubernetes
)

// builtinFS holds the built-in manifests. They are ordinary pack files,
// so they double as examples of the export format.
//
//go:embed builtin/*.json
var builtinFS embed.FS

// Registry is a set of packs known to the server: the built-in ones
// plus, per tenant, imported ones. It is immutable once built.
type Registry struct {
	packs map[string]*Pack
}

var (
	builtinOnce sync.Once
	builtinReg  *Registry
	builtinErr  error
)

// Builtin returns the registry of embedded packs. The manifests are
// validated by the tests, so a failure here is a build defect; it
// panics rather than running without monitoring.
func Builtin() *Registry {
	builtinOnce.Do(func() { builtinReg, builtinErr = loadBuiltin(builtinFS) })
	if builtinErr != nil {
		panic("packs: invalid built-in pack: " + builtinErr.Error())
	}
	return builtinReg
}

func loadBuiltin(fsys fs.FS) (*Registry, error) {
	files, err := fs.Glob(fsys, "builtin/*.json")
	if err != nil {
		return nil, err
	}
	r := &Registry{packs: map[string]*Pack{}}
	for _, f := range files {
		data, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		p, err := decode(data)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path.Base(f), err)
		}
		p.builtin = true
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", path.Base(f), err)
		}
		if _, dup := r.packs[p.ID]; dup {
			return nil, fmt.Errorf("%s: duplicate pack id %s", path.Base(f), p.ID)
		}
		r.packs[p.ID] = p
	}
	return r, nil
}

// With returns a registry with the given imported packs added (e.g. a
// tenant's approved packs on top of Builtin()). Imported packs must be
// valid (Parse) and may not reuse an id.
func (r *Registry) With(imported ...*Pack) (*Registry, error) {
	out := &Registry{packs: make(map[string]*Pack, len(r.packs)+len(imported))}
	for id, p := range r.packs {
		out.packs[id] = p
	}
	for _, p := range imported {
		if p.builtin {
			return nil, fmt.Errorf("pack %s is built in", p.ID)
		}
		if err := p.Validate(); err != nil {
			return nil, fmt.Errorf("pack %s: %w", p.ID, err)
		}
		if _, dup := out.packs[p.ID]; dup {
			return nil, fmt.Errorf("duplicate pack id %s", p.ID)
		}
		out.packs[p.ID] = p
	}
	return out, nil
}

// Get returns a pack by id.
func (r *Registry) Get(id string) (*Pack, bool) {
	p, ok := r.packs[id]
	return p, ok
}

// List returns all packs in tree order (see treeOrder), then by id.
func (r *Registry) List() []*Pack {
	out := make([]*Pack, 0, len(r.packs))
	for _, p := range r.packs {
		out = append(out, p)
	}
	sortPacks(out)
	return out
}

// treeOrder fixes the order of the device's direct children; other
// packs follow by name.
var treeOrder = map[string]int{
	CoreAgent: 0, CoreOS: 1, CoreCPU: 2, CoreMemory: 3, CoreDisk: 4, CoreHardware: 5,
}

func packLess(a, b *Pack) bool {
	ra, oka := treeOrder[a.ID]
	rb, okb := treeOrder[b.ID]
	switch {
	case oka && okb:
		return ra < rb
	case oka != okb:
		return oka
	case a.Name != b.Name:
		return a.Name < b.Name
	}
	return a.ID < b.ID
}

func sortPacks(ps []*Pack) {
	sort.SliceStable(ps, func(i, j int) bool { return packLess(ps[i], ps[j]) })
}
