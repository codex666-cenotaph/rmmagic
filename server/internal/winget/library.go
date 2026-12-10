package winget

import (
	"context"
	"encoding/json"
	"slices"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// ScriptCategory is the script library category of the generic scripts.
const ScriptCategory = "App deployment"

// Library holds the ids of a tenant's generic winget scripts, by action
// (in Actions order).
type Library [3]uuid.UUID

func (l Library) Install() uuid.UUID   { return l[0] }
func (l Library) Update() uuid.UUID    { return l[1] }
func (l Library) Uninstall() uuid.UUID { return l[2] }

// EnsureScripts makes sure the tenant's script library holds the three
// generic winget scripts, current with this server version, and returns
// their ids. A script is found by its marker tag, so renaming it in the
// library is harmless; a changed or archived one is restored. by is the
// acting user (uuid.Nil for the system).
func EnsureScripts(ctx context.Context, tx pgx.Tx, tenantID, by uuid.UUID) (Library, error) {
	var lib Library
	scripts, err := store.ListScripts(ctx, tx, false)
	if err != nil {
		return lib, err
	}
	for i, action := range Actions {
		body, err := Script(action)
		if err != nil {
			return lib, err
		}
		marker := MarkerTag(action)
		tags := []string{"winget", marker}
		slices.Sort(tags)
		params := ScriptParameters(action)
		name, desc := ScriptName(action), ScriptDescription(action)

		var found *store.Script
		for j := range scripts {
			if slices.Contains(scripts[j].Tags, marker) {
				found = &scripts[j]
				break
			}
		}
		if found != nil {
			lib[i] = found.ID
			if found.Body == body && found.Language == "powershell" && jsonEqual(found.Parameters, params) {
				continue
			}
			// Keep a rename, restore everything that runs.
			category := ScriptCategory
			if err := store.UpdateScript(ctx, tx, found.ID, by, found.Name, desc, &category, tags,
				"powershell", body, params); err != nil {
				return lib, err
			}
			if err := audit(ctx, tx, tenantID, by, "script.update", found.ID, found.Name); err != nil {
				return lib, err
			}
			continue
		}
		id, err := store.CreateScript(ctx, tx, tenantID, by, name, desc, ScriptCategory, tags, "powershell", body, params)
		if err != nil {
			return lib, err
		}
		lib[i] = id
		if err := audit(ctx, tx, tenantID, by, "script.create", id, name); err != nil {
			return lib, err
		}
	}
	return lib, nil
}

// InstallSpec is the app package install spec of a winget package: the
// generic scripts with the package's parameters.
func (l Library) InstallSpec(s Spec) store.AppInstall {
	install, update, uninstall := l.Install(), l.Update(), l.Uninstall()
	return store.AppInstall{
		Method: store.InstallWinget, ScriptID: &install, Parameters: s.Params(),
		Winget:         &store.WingetInstall{ID: s.ID, Name: s.Name, Version: s.Version, Scope: s.Scope},
		UpdateScriptID: &update, UninstallScriptID: &uninstall,
	}
}

// IsGeneric reports whether id is one of the library's scripts.
func (l Library) IsGeneric(id *uuid.UUID) bool {
	return id != nil && slices.Contains(l[:], *id)
}

// ArchiveOwnScripts archives the per-package scripts an older winget
// package carried (one install, update and uninstall script each), now
// that the generic ones replace them. Only scripts tagged winget that are
// not generic are touched.
func ArchiveOwnScripts(ctx context.Context, tx pgx.Tx, tenantID, by uuid.UUID, lib Library, in store.AppInstall) error {
	for _, id := range []*uuid.UUID{in.ScriptID, in.UpdateScriptID, in.UninstallScriptID} {
		if id == nil || lib.IsGeneric(id) {
			continue
		}
		sc, err := store.GetScript(ctx, tx, *id)
		if err != nil || sc.ArchivedAt != nil || !slices.Contains(sc.Tags, "winget") {
			continue
		}
		if err := store.ArchiveScript(ctx, tx, sc.ID); err != nil {
			return err
		}
		if err := audit(ctx, tx, tenantID, by, "script.archive", sc.ID, sc.Name); err != nil {
			return err
		}
	}
	return nil
}

// MigratePackages moves winget app packages that still run their own
// generated scripts onto the generic ones and archives the old scripts.
// It does nothing (and creates no scripts) when no package needs it.
func MigratePackages(ctx context.Context, tx pgx.Tx, tenantID uuid.UUID) (int, error) {
	pkgs, err := store.ListAppPackages(ctx, tx, false)
	if err != nil {
		return 0, err
	}
	var lib *Library
	n := 0
	for _, p := range pkgs {
		in, err := store.ParseAppInstall(p.Install)
		if err != nil || in.Method != store.InstallWinget || in.Winget == nil {
			continue
		}
		// Packages on the generic scripts carry their parameters.
		if in.Parameters[ParamPackageID] != "" {
			continue
		}
		if lib == nil {
			l, err := EnsureScripts(ctx, tx, tenantID, uuid.Nil)
			if err != nil {
				return n, err
			}
			lib = &l
		}
		spec := Spec{ID: in.Winget.ID, Name: in.Winget.Name, Version: in.Winget.Version, Scope: in.Winget.Scope}
		if err := spec.Validate(); err != nil {
			continue
		}
		raw, _ := json.Marshal(lib.InstallSpec(spec))
		p.Install = raw
		if err := store.UpdateAppPackage(ctx, tx, p); err != nil {
			return n, err
		}
		if err := ArchiveOwnScripts(ctx, tx, tenantID, uuid.Nil, *lib, in); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

func audit(ctx context.Context, tx pgx.Tx, tenantID, by uuid.UUID, action string, scriptID uuid.UUID, name string) error {
	e := store.AuditEntry{ActorType: "system", Action: action, TargetType: ptr("script"), TargetID: &scriptID,
		Details: mustJSON(map[string]any{"name": name, "generated_by": "winget"})}
	if by != uuid.Nil {
		e.ActorType, e.ActorID = "user", &by
	}
	return store.InsertAudit(ctx, tx, tenantID, e)
}

func jsonEqual(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	ja, _ := json.Marshal(x)
	jb, _ := json.Marshal(y)
	return string(ja) == string(jb)
}

func ptr[T any](v T) *T { return &v }

func mustJSON(v any) json.RawMessage {
	raw, _ := json.Marshal(v)
	return raw
}
