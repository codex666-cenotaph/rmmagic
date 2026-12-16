package api

import (
	"net/http"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
	"github.com/codex666-cenotaph/rmmagic/shared/version"
)

// Paged, filtered device search. GET /api/v1/devices returns every
// device (pickers and selectors still need that); this endpoint is for
// lists a person reads, so it returns one page plus per-state counts for
// the filter chips, and nothing ever renders thousands of rows.

const (
	deviceSearchDefaultLimit = 50
	deviceSearchMaxLimit     = 250
	staleAfter               = 24 * time.Hour
)

// deviceStates are the quick filters; "" means no state filter.
var deviceStates = map[string]bool{
	"": true, "online": true, "offline": true, "stale": true, "never": true,
	"critical": true, "warning": true, "outdated": true, "decommissioned": true, "away": true,
}

// compareVersions orders agent versions. Build versions (releases, betas,
// nightlies, dev builds) follow version.Compare; anything else is compared
// as dotted numbers ("1.10.0" > "1.9.2") with non-numeric parts counting
// as 0. Matches the web UI's compareVersions.
func compareVersions(a, b string) int {
	if c, ok := version.Compare(a, b); ok {
		return c
	}
	split := func(s string) []string {
		return strings.FieldsFunc(s, func(r rune) bool { return r == '.' || r == '-' || r == '+' })
	}
	pa, pb := split(a), split(b)
	n := max(len(pa), len(pb))
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(pa) {
			x, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			y, _ = strconv.Atoi(pb[i])
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func knownVersion(v string) bool { return v != "" && v != "unknown" }

type deviceSearchCounts struct {
	All            int `json:"all"`
	Online         int `json:"online"`
	Offline        int `json:"offline"`
	Stale          int `json:"stale"`
	Never          int `json:"never"`
	Critical       int `json:"critical"`
	Warning        int `json:"warning"`
	Outdated       int `json:"outdated"`
	Decommissioned int `json:"decommissioned"`
	// Away: offline and allowed to be (workstations): shown with their
	// last known health, never as unknown (docs/PACKS.md "Offline devices").
	Away int `json:"away"`
}

type deviceSearchResult struct {
	Devices     []deviceJSON       `json:"devices"`
	Total       int                `json:"total"`
	Page        int                `json:"page"`
	Limit       int                `json:"limit"`
	NewestAgent string             `json:"newest_agent"`
	Counts      deviceSearchCounts `json:"counts"`
}

type deviceSearchQuery struct {
	Q          string
	State      string
	CustomerID *uuid.UUID
	OS         string
	Tag        string // exact tag (manual or automatic)
	Sort       string // field, "-" prefix for descending
	Page       int
	Limit      int
}

var healthOrder = map[string]int{"critical": 0, "warning": 1, "unknown": 2, "healthy": 3}

// searchDevices filters, counts, sorts and pages devices. Counts ignore
// the state filter (they label the state chips) but honour the others.
func searchDevices(all []deviceJSON, q deviceSearchQuery, now time.Time) deviceSearchResult {
	newest := ""
	for _, d := range all {
		if d.Status != "decommissioned" && knownVersion(d.AgentVersion) &&
			(newest == "" || compareVersions(d.AgentVersion, newest) > 0) {
			newest = d.AgentVersion
		}
	}
	isOutdated := func(d deviceJSON) bool {
		return newest != "" && d.Status != "decommissioned" && knownVersion(d.AgentVersion) &&
			compareVersions(d.AgentVersion, newest) < 0
	}
	inState := func(d deviceJSON, s string) bool {
		live := d.Status != "decommissioned"
		switch s {
		case "":
			// "All" is every device still in service; decommissioned
			// ones only show under their own filter.
			return live
		case "online":
			return live && d.Online
		case "offline":
			// Workstations that are switched off (away) are allowed to
			// be offline: they have their own filter.
			return live && !d.Online && d.Away == nil
		case "stale":
			return live && !d.Online && d.Away == nil && d.LastSeenAt != nil && now.Sub(*d.LastSeenAt) > staleAfter
		case "never":
			return live && d.LastSeenAt == nil
		case "critical", "warning":
			return live && d.Health == s
		case "outdated":
			return isOutdated(d)
		case "away":
			return live && d.Away != nil
		case "decommissioned":
			return !live
		}
		return false
	}

	needle := strings.ToLower(strings.TrimSpace(q.Q))
	res := deviceSearchResult{Devices: []deviceJSON{}, Page: q.Page, Limit: q.Limit, NewestAgent: newest}
	var hits []deviceJSON
	for _, d := range all {
		if q.CustomerID != nil && d.CustomerID != *q.CustomerID {
			continue
		}
		if q.OS != "" && d.OS != q.OS {
			continue
		}
		if q.Tag != "" && !slices.Contains(d.Tags, q.Tag) {
			continue
		}
		if needle != "" {
			hay := strings.ToLower(strings.Join(append([]string{
				d.Hostname, d.CustomerName, d.SiteName, d.OS, d.AgentVersion,
			}, d.Tags...), " "))
			if !strings.Contains(hay, needle) {
				continue
			}
		}
		c := &res.Counts
		if d.Status != "decommissioned" {
			c.All++
		}
		for s, n := range map[string]*int{
			"online": &c.Online, "offline": &c.Offline, "stale": &c.Stale, "never": &c.Never,
			"critical": &c.Critical, "warning": &c.Warning, "outdated": &c.Outdated,
			"decommissioned": &c.Decommissioned, "away": &c.Away,
		} {
			if inState(d, s) {
				*n++
			}
		}
		if inState(d, q.State) {
			hits = append(hits, d)
		}
	}

	field, desc := strings.TrimPrefix(q.Sort, "-"), strings.HasPrefix(q.Sort, "-")
	less := func(a, b deviceJSON) int {
		switch field {
		case "customer":
			if c := strings.Compare(strings.ToLower(a.CustomerName), strings.ToLower(b.CustomerName)); c != 0 {
				return c
			}
			return strings.Compare(strings.ToLower(a.SiteName), strings.ToLower(b.SiteName))
		case "os":
			return strings.Compare(a.OS, b.OS)
		case "agent":
			return compareVersions(a.AgentVersion, b.AgentVersion)
		case "status":
			rank := func(d deviceJSON) int {
				switch {
				case d.Status == "decommissioned":
					return 2
				case d.Online:
					return 1
				}
				return 0
			}
			return rank(a) - rank(b)
		case "health":
			return healthOrder[a.Health] - healthOrder[b.Health]
		case "last_seen":
			// never-seen sorts as oldest
			ta, tb := time.Time{}, time.Time{}
			if a.LastSeenAt != nil {
				ta = *a.LastSeenAt
			}
			if b.LastSeenAt != nil {
				tb = *b.LastSeenAt
			}
			return ta.Compare(tb)
		}
		return 0
	}
	sort.SliceStable(hits, func(i, j int) bool {
		c := less(hits[i], hits[j])
		if desc {
			c = -c
		}
		if c != 0 {
			return c < 0
		}
		return strings.ToLower(hits[i].Hostname) < strings.ToLower(hits[j].Hostname)
	})

	res.Total = len(hits)
	start := q.Page * q.Limit
	if start < len(hits) {
		res.Devices = hits[start:min(len(hits), start+q.Limit)]
	}
	return res
}

func (s *Server) handleSearchDevices(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)
	v := r.URL.Query()

	q := deviceSearchQuery{
		Q: v.Get("q"), State: v.Get("state"), OS: v.Get("os"), Sort: v.Get("sort"), Tag: v.Get("tag"),
		Limit: deviceSearchDefaultLimit,
	}
	if !deviceStates[q.State] {
		writeError(w, http.StatusBadRequest, "unknown state")
		return
	}
	switch strings.TrimPrefix(q.Sort, "-") {
	case "", "hostname", "customer", "os", "agent", "status", "health", "last_seen":
	default:
		writeError(w, http.StatusBadRequest, "unknown sort")
		return
	}
	if c := v.Get("customer_id"); c != "" {
		id, err := uuid.Parse(c)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid customer_id")
			return
		}
		q.CustomerID = &id
	}
	if n, err := strconv.Atoi(v.Get("page")); err == nil && n > 0 {
		q.Page = n
	}
	if n, err := strconv.Atoi(v.Get("limit")); err == nil && n > 0 {
		q.Limit = min(n, deviceSearchMaxLimit)
	}

	var all []deviceJSON
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		devices, err := store.ListDevices(ctx, tx)
		if err != nil {
			return err
		}
		health, err := store.DeviceHealthMap(ctx, tx)
		if err != nil {
			return err
		}
		sc, err := store.ScreenConnectStates(ctx, tx)
		if err != nil {
			return err
		}
		away, err := store.AwayDevices(ctx, tx)
		if err != nil {
			return err
		}
		for _, d := range visibleDevices(ctx, tx, p, devices) {
			j := toDeviceJSON(d, health[d.ID])
			if st, ok := sc[j.ID]; ok {
				j.ScreenConnect = st
			}
			if a, ok := away[j.ID]; ok && !j.Online && j.Status == "active" {
				a := a
				j.Away = &a
			}
			all = append(all, j)
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, searchDevices(all, q, time.Now()))
}
