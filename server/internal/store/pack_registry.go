package store

import (
	"context"
	"sort"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/packs"
)

// PackSet is a tenant's monitoring packs: the built-in ones plus its
// imported rows.
type PackSet struct {
	// All holds every pack that parses, whatever its approval state: for
	// display (names, knowledge) and for validating assignments.
	All *packs.Registry
	// Usable holds the packs the worker evaluates: built-in packs and
	// imported packs without scripts or tags, or approved at their
	// current digest.
	Usable *packs.Registry
	// Imported holds the tenant's rows by pack id.
	Imported map[string]ImportedPack
	// Invalid lists imported packs whose stored manifest no longer
	// parses (e.g. after a format change), with the error. They are in
	// neither registry.
	Invalid map[string]string
}

// registryCache shares parsed packs and registries across ticks and
// requests: packs are immutable, and a registry is determined by the set
// of digests it holds (docs/PACKS.md, open point 12).
var registryCache = struct {
	sync.Mutex
	parsed map[string]*packs.Pack     // digest -> pack
	regs   map[string]*packs.Registry // sorted digests -> registry
}{parsed: map[string]*packs.Pack{}, regs: map[string]*packs.Registry{}}

const registryCacheMax = 1000

func cachedParse(p ImportedPack) (*packs.Pack, error) {
	registryCache.Lock()
	pk, ok := registryCache.parsed[p.Digest]
	registryCache.Unlock()
	if ok {
		return pk, nil
	}
	pk, err := packs.ParseStored(p.Manifest)
	if err != nil {
		return nil, err
	}
	// A stored digest that does not match the manifest is not trusted
	// as a cache key.
	if pk.Digest() != p.Digest {
		return pk, nil
	}
	registryCache.Lock()
	if len(registryCache.parsed) >= registryCacheMax {
		registryCache.parsed = map[string]*packs.Pack{}
	}
	registryCache.parsed[p.Digest] = pk
	registryCache.Unlock()
	return pk, nil
}

func cachedRegistry(ps []*packs.Pack) *packs.Registry {
	if len(ps) == 0 {
		return packs.Builtin()
	}
	keys := make([]string, len(ps))
	for i, p := range ps {
		keys[i] = p.ID + "@" + p.Digest()
	}
	sort.Strings(keys)
	key := strings.Join(keys, ",")
	registryCache.Lock()
	reg, ok := registryCache.regs[key]
	registryCache.Unlock()
	if ok {
		return reg
	}
	reg = packs.Builtin()
	for _, p := range ps {
		// One at a time so one bad pack does not drop the others.
		if r, err := reg.With(p); err == nil {
			reg = r
		}
	}
	registryCache.Lock()
	if len(registryCache.regs) >= registryCacheMax {
		registryCache.regs = map[string]*packs.Registry{}
	}
	registryCache.regs[key] = reg
	registryCache.Unlock()
	return reg
}

// LoadPackSet reads the tenant's imported packs and builds its registries.
func LoadPackSet(ctx context.Context, tx pgx.Tx) (PackSet, error) {
	rows, err := ListImportedPacks(ctx, tx)
	if err != nil {
		return PackSet{}, err
	}
	set := PackSet{Imported: map[string]ImportedPack{}, Invalid: map[string]string{}}
	var all, usable []*packs.Pack
	for _, row := range rows {
		set.Imported[row.PackID] = row
		p, err := cachedParse(row)
		if err != nil {
			set.Invalid[row.PackID] = err.Error()
			continue
		}
		all = append(all, p)
		// Judge scripts and the approved digest on the manifest itself,
		// not only on the row's columns.
		approvedHere := row.Approval == PackApprovalApproved && row.ApprovedDigest != nil &&
			*row.ApprovedDigest == p.Digest()
		if row.Usable() && (!p.NeedsApproval() || approvedHere) {
			usable = append(usable, p)
		}
	}
	set.All = cachedRegistry(all)
	set.Usable = cachedRegistry(usable)
	return set, nil
}

// NameAlert fills an alert's pack and rule names from the registry
// (nil names when the pack or rule is gone, or for system alerts).
func NameAlert(reg *packs.Registry, a *Alert) {
	if reg == nil || a.PackID == nil {
		return
	}
	p, ok := reg.Get(*a.PackID)
	if !ok {
		return
	}
	name := p.Name
	a.PackName = &name
	if a.RuleID != nil {
		if r := p.Rule(*a.RuleID); r != nil {
			rn := r.Name
			a.RuleName = &rn
		}
	}
}
