package api

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// Installed software across devices (Software → Installed software):
// every package, application and Store app the agents report, grouped by
// name, searchable and filterable by customer, site, OS, vendor and
// source.

// packageScope resolves the request's device filters (customer_id,
// site_id, os) against the devices the caller may see.
func packageScope(r *http.Request, devices []store.Device) ([]uuid.UUID, map[uuid.UUID]store.Device, bool) {
	q := r.URL.Query()
	var customerID, siteID uuid.UUID
	if v := q.Get("customer_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			return nil, nil, false
		}
		customerID = id
	}
	if v := q.Get("site_id"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			return nil, nil, false
		}
		siteID = id
	}
	osFilter := q.Get("os")
	ids := []uuid.UUID{}
	byID := map[uuid.UUID]store.Device{}
	for _, d := range devices {
		if d.Status != "active" ||
			(customerID != uuid.Nil && d.CustomerID != customerID) ||
			(siteID != uuid.Nil && d.SiteID != siteID) ||
			(osFilter != "" && d.OS != osFilter) {
			continue
		}
		ids = append(ids, d.ID)
		byID[d.ID] = d
	}
	return ids, byID, true
}

func packageFilter(r *http.Request, ids []uuid.UUID) store.PackageFilter {
	q := r.URL.Query()
	return store.PackageFilter{
		DeviceIDs:     ids,
		Q:             clipParam(q.Get("q"), 100),
		Vendor:        clipParam(q.Get("vendor"), 100),
		Source:        clipParam(q.Get("source"), 40),
		IncludeSystem: q.Get("system") == "1" || q.Get("system") == "true",
	}
}

func clipParam(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		s = s[:n]
	}
	return s
}

func intParam(r *http.Request, key string, def, lo, hi int) int {
	v, err := strconv.Atoi(r.URL.Query().Get(key))
	if err != nil {
		return def
	}
	return max(lo, min(hi, v))
}

type packageListJSON struct {
	Packages []store.PackageGroup `json:"packages"`
	Total    int                  `json:"total"`
	Vendors  []store.FacetCount   `json:"vendors"`
	Sources  []store.FacetCount   `json:"sources"`
	// Devices in scope, and how many of them reported an inventory.
	Devices          int `json:"devices"`
	DevicesReporting int `json:"devices_reporting"`
}

// handleListPackages: GET /api/v1/software/packages?q=&vendor=&source=
// &customer_id=&site_id=&os=&system=1&sort=&limit=&offset=
func (s *Server) handleListPackages(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	limit := intParam(r, "limit", 50, 1, 500)
	offset := intParam(r, "offset", 0, 0, 1_000_000)
	var out packageListJSON
	bad := false
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		devices, err := store.ListDevices(ctx, tx)
		if err != nil {
			return err
		}
		ids, _, ok := packageScope(r, visibleDevices(ctx, tx, p, devices))
		if !ok {
			bad = true
			return nil
		}
		f := packageFilter(r, ids)
		if out.Packages, out.Total, err = store.ListPackageGroups(ctx, tx, f, r.URL.Query().Get("sort"), limit, offset); err != nil {
			return err
		}
		if out.Vendors, out.Sources, err = store.PackageFacets(ctx, tx, f); err != nil {
			return err
		}
		out.Devices = len(ids)
		out.DevicesReporting, err = store.DevicesWithPackages(ctx, tx, ids)
		return err
	})
	if bad {
		writeError(w, http.StatusBadRequest, "invalid customer_id or site_id")
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

type packageDeviceJSON struct {
	store.DevicePackage
	Hostname     string `json:"hostname"`
	OS           string `json:"os"`
	CustomerID   string `json:"customer_id"`
	CustomerName string `json:"customer_name"`
	SiteName     string `json:"site_name"`
	Online       bool   `json:"online"`
}

// handleListPackageDevices: GET /api/v1/software/packages/devices?name=
// (plus the list's filters): which devices have this software, and which
// version.
func (s *Server) handleListPackageDevices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	name := strings.TrimSpace(r.URL.Query().Get("name"))
	if name == "" || len(name) > 300 {
		writeError(w, http.StatusBadRequest, "name is required")
		return
	}
	out := []packageDeviceJSON{}
	bad := false
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		devices, err := store.ListDevices(ctx, tx)
		if err != nil {
			return err
		}
		ids, byID, ok := packageScope(r, visibleDevices(ctx, tx, p, devices))
		if !ok {
			bad = true
			return nil
		}
		rows, err := store.ListPackageDevices(ctx, tx, packageFilter(r, ids), name)
		if err != nil {
			return err
		}
		for _, row := range rows {
			d := byID[row.DeviceID]
			j := toDeviceJSON(d, store.HealthSummary{})
			out = append(out, packageDeviceJSON{
				DevicePackage: row, Hostname: d.Hostname, OS: d.OS,
				CustomerID: d.CustomerID.String(), CustomerName: d.CustomerName, SiteName: d.SiteName,
				Online: j.Online,
			})
		}
		return nil
	})
	if bad {
		writeError(w, http.StatusBadRequest, "invalid customer_id or site_id")
		return
	}
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"devices": out})
}
