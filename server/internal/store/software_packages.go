package store

import (
	"context"
	"regexp"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
)

// Software inventory across devices (0044_device_packages): one row per
// installed package per device, replaced on every inventory upload.

// Field limits, so one odd registry entry can't bloat the table.
const (
	maxPkgName    = 300
	maxPkgVersion = 200
	maxPkgShort   = 120
)

// Library / runtime packages, by name. Keep in step with the backfill in
// 0044_device_packages.up.sql.
var (
	linuxSystemNameRe   = regexp.MustCompile(`^(lib|python3?-|perl-|ruby-|golang-|node-|php[0-9.]*-|fonts?-|gir1\.2-|linux-(headers|modules|image|tools|firmware)|xfonts-|language-pack-)|-(dev|devel|doc|docs|common|data|dbg|dbgsym|libs|locale|l10n|firmware)$`)
	windowsSystemNameRe = regexp.MustCompile(`(?i)^(Microsoft Visual C\+\+ .*Redistributable|Microsoft \.NET .*(Runtime|Host|Targeting)|Windows Software Development Kit|Microsoft Windows Desktop Runtime|Microsoft ASP\.NET Core .*(Runtime|Shared))`)
	// dpkg sections (after any "universe/" style prefix) and rpm groups
	// that hold libraries, language modules and data rather than tools.
	systemSections = map[string]bool{
		"libs": true, "oldlibs": true, "libdevel": true, "fonts": true, "doc": true, "localization": true,
		"perl": true, "python": true, "ruby": true, "javascript": true, "java": true, "php": true,
		"golang": true, "rust": true, "ocaml": true, "haskell": true, "lisp": true, "introspection": true,
		"kernel": true, "debug": true, "devel": true, "system": true,
	}
)

// IsSystemPackage reports whether a package is a library, runtime or OS
// component rather than an application, so the Software page can hide it.
func IsSystemPackage(source string, p SoftwarePackage) bool {
	cat := strings.ToLower(p.Category)
	if i := strings.LastIndex(cat, "/"); i >= 0 && source == "dpkg" {
		cat = cat[i+1:]
	}
	switch source {
	case "msix", "app", "snap":
		return cat == "system"
	case "registry", "registry-user":
		return windowsSystemNameRe.MatchString(p.Name)
	case "rpm":
		if strings.Contains(cat, "librar") || strings.HasPrefix(cat, "development/") {
			return true
		}
		return linuxSystemNameRe.MatchString(p.Name)
	case "brew", "flatpak":
		return false
	default: // dpkg, or an older agent that sent no source
		return systemSections[cat] || linuxSystemNameRe.MatchString(p.Name)
	}
}

// packageSource fills in the source for agents that don't send one.
func packageSource(deviceOS string, p SoftwarePackage) string {
	if p.Source != "" {
		return p.Source
	}
	switch deviceOS {
	case "windows":
		return "registry"
	case "linux":
		if strings.Contains(p.Version, ".el") || strings.Contains(p.Version, ".fc") {
			return "rpm"
		}
		return "dpkg"
	}
	return ""
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	// Cut on a rune boundary.
	for n > 0 && !utf8RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func utf8RuneStart(b byte) bool { return b&0xC0 != 0x80 }

// ReplaceDevicePackages swaps a device's rows for the uploaded list.
func ReplaceDevicePackages(ctx context.Context, tx pgx.Tx, tenantID, deviceID uuid.UUID, pkgs []SoftwarePackage) error {
	var deviceOS string
	if err := tx.QueryRow(ctx, `SELECT os FROM devices WHERE id = $1`, deviceID).Scan(&deviceOS); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `DELETE FROM device_packages WHERE device_id = $1`, deviceID); err != nil {
		return err
	}
	n := len(pkgs)
	if n == 0 {
		return nil
	}
	names := make([]string, 0, n)
	versions := make([]string, 0, n)
	arches := make([]string, 0, n)
	vendors := make([]string, 0, n)
	sources := make([]string, 0, n)
	cats := make([]string, 0, n)
	dates := make([]*time.Time, 0, n)
	system := make([]bool, 0, n)
	for _, p := range pkgs {
		name := clip(p.Name, maxPkgName)
		if name == "" {
			continue
		}
		src := clip(packageSource(deviceOS, p), 40)
		names = append(names, name)
		versions = append(versions, clip(p.Version, maxPkgVersion))
		arches = append(arches, clip(p.Arch, 40))
		vendors = append(vendors, clip(p.Vendor, maxPkgShort))
		sources = append(sources, src)
		cats = append(cats, clip(p.Category, maxPkgShort))
		var d *time.Time
		if t, err := time.Parse("2006-01-02", p.InstalledAt); err == nil && t.Year() > 1980 {
			d = &t
		}
		dates = append(dates, d)
		system = append(system, IsSystemPackage(src, p))
	}
	_, err := tx.Exec(ctx, `
		INSERT INTO device_packages (tenant_id, device_id, name, version, arch, vendor, source, category, installed_at, is_system)
		SELECT $1, $2, u.name, u.version, u.arch, u.vendor, u.source, u.category, u.installed_at, u.is_system
		FROM unnest($3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::text[], $9::date[], $10::bool[])
		     AS u(name, version, arch, vendor, source, category, installed_at, is_system)`,
		tenantID, deviceID, names, versions, arches, vendors, sources, cats, dates, system)
	return err
}

// PackageFilter narrows the software inventory. DeviceIDs is required:
// the devices the caller may see, already narrowed by customer, site and
// OS. Q matches part of the name or vendor, Vendor part of the vendor.
type PackageFilter struct {
	DeviceIDs     []uuid.UUID
	Q             string
	Vendor        string
	Source        string
	IncludeSystem bool
}

func likePattern(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	if s == "" {
		return ""
	}
	r := strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`)
	return "%" + r.Replace(s) + "%"
}

const packageFilterSQL = `
	device_id = ANY($1)
	AND ($2 = '' OR lower(name) LIKE $2 OR lower(vendor) LIKE $2)
	AND ($3 = '' OR lower(vendor) LIKE $3)
	AND ($4 = '' OR source = $4)
	AND ($5 OR NOT is_system)`

func (f PackageFilter) args() []any {
	ids := f.DeviceIDs
	if ids == nil {
		ids = []uuid.UUID{}
	}
	return []any{ids, likePattern(f.Q), likePattern(f.Vendor), f.Source, f.IncludeSystem}
}

// PackageGroup is one piece of software across devices: every package
// with the same name (case-insensitive).
type PackageGroup struct {
	Name          string     `json:"name"`
	Vendor        string     `json:"vendor"`
	Vendors       []string   `json:"vendors"`
	Sources       []string   `json:"sources"`
	Devices       int        `json:"devices"`
	VersionCount  int        `json:"version_count"`
	Versions      []string   `json:"versions"`
	IsSystem      bool       `json:"is_system"`
	LastInstalled *time.Time `json:"last_installed"`
}

// Sorts for ListPackageGroups.
var packageSorts = map[string]string{
	"name":      "lower(name), name",
	"vendor":    "lower(vendor), lower(name)",
	"devices":   "devices DESC, lower(name)",
	"versions":  "version_count DESC, lower(name)",
	"installed": "last_installed DESC NULLS LAST, lower(name)",
}

// ListPackageGroups groups the filtered packages by name, one page at a
// time. total counts all groups that match.
func ListPackageGroups(ctx context.Context, tx pgx.Tx, f PackageFilter, sort string, limit, offset int) ([]PackageGroup, int, error) {
	order, ok := packageSorts[sort]
	if !ok {
		order = packageSorts["devices"]
	}
	args := append(f.args(), limit, offset)
	rows, err := tx.Query(ctx, `
		WITH g AS (
			SELECT mode() WITHIN GROUP (ORDER BY name) AS name,
			       coalesce(mode() WITHIN GROUP (ORDER BY nullif(vendor, '')), '') AS vendor,
			       coalesce(array_agg(DISTINCT vendor) FILTER (WHERE vendor <> ''), '{}') AS vendors,
			       coalesce(array_agg(DISTINCT source) FILTER (WHERE source <> ''), '{}') AS sources,
			       count(DISTINCT device_id)::int AS devices,
			       count(DISTINCT version)::int AS version_count,
			       (array_agg(DISTINCT version ORDER BY version DESC))[1:12] AS versions,
			       bool_and(is_system) AS is_system,
			       max(installed_at)::timestamptz AS last_installed
			FROM device_packages
			WHERE `+packageFilterSQL+`
			GROUP BY lower(name)
		)
		SELECT name, vendor, vendors, sources, devices, version_count, versions, is_system, last_installed,
		       count(*) OVER ()::int
		FROM g
		ORDER BY `+order+`
		LIMIT $6 OFFSET $7`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	out := []PackageGroup{}
	total := 0
	for rows.Next() {
		var g PackageGroup
		if err := rows.Scan(&g.Name, &g.Vendor, &g.Vendors, &g.Sources, &g.Devices, &g.VersionCount,
			&g.Versions, &g.IsSystem, &g.LastInstalled, &total); err != nil {
			return nil, 0, err
		}
		out = append(out, g)
	}
	return out, total, rows.Err()
}

// FacetCount is one value of a filter with the number of devices that
// have matching software.
type FacetCount struct {
	Value   string `json:"value"`
	Devices int    `json:"devices"`
}

// PackageFacets returns the vendors (top 200) and sources of the
// filtered packages, each with a device count. The vendor and source
// filters themselves are left out so their lists stay complete.
func PackageFacets(ctx context.Context, tx pgx.Tx, f PackageFilter) (vendors, sources []FacetCount, err error) {
	g := f
	g.Vendor, g.Source = "", ""
	query := func(col, extra string) ([]FacetCount, error) {
		rows, err := tx.Query(ctx, `
			SELECT `+col+`, count(DISTINCT device_id)::int AS n
			FROM device_packages
			WHERE `+packageFilterSQL+` AND `+col+` <> ''
			GROUP BY `+col+`
			ORDER BY n DESC, `+col+extra, g.args()...)
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		out := []FacetCount{}
		for rows.Next() {
			var c FacetCount
			if err := rows.Scan(&c.Value, &c.Devices); err != nil {
				return nil, err
			}
			out = append(out, c)
		}
		return out, rows.Err()
	}
	if vendors, err = query("vendor", " LIMIT 200"); err != nil {
		return nil, nil, err
	}
	sources, err = query("source", "")
	return vendors, sources, err
}

// DevicePackage is one device's copy of a piece of software.
type DevicePackage struct {
	DeviceID    uuid.UUID  `json:"device_id"`
	Name        string     `json:"name"`
	Version     string     `json:"version"`
	Arch        string     `json:"arch"`
	Vendor      string     `json:"vendor"`
	Source      string     `json:"source"`
	InstalledAt *time.Time `json:"installed_at"`
}

// ListPackageDevices returns the devices (within the filter) that have
// software of this name, newest version first.
func ListPackageDevices(ctx context.Context, tx pgx.Tx, f PackageFilter, name string) ([]DevicePackage, error) {
	g := f
	g.Q, g.IncludeSystem = "", true
	args := append(g.args(), strings.ToLower(name))
	rows, err := tx.Query(ctx, `
		SELECT device_id, name, version, arch, vendor, source, installed_at::timestamptz
		FROM device_packages
		WHERE `+packageFilterSQL+` AND lower(name) = $6
		ORDER BY version DESC, device_id
		LIMIT 5000`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DevicePackage{}
	for rows.Next() {
		var d DevicePackage
		if err := rows.Scan(&d.DeviceID, &d.Name, &d.Version, &d.Arch, &d.Vendor, &d.Source, &d.InstalledAt); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// DevicesWithPackages returns which of the devices have reported a
// software inventory.
func DevicesWithPackages(ctx context.Context, tx pgx.Tx, ids []uuid.UUID) (int, error) {
	var n int
	err := tx.QueryRow(ctx, `SELECT count(DISTINCT device_id)::int FROM device_packages WHERE device_id = ANY($1)`, ids).Scan(&n)
	return n, err
}
