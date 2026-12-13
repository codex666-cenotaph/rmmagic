package api

import (
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/codex666-cenotaph/rmmagic/server/internal/auth"
	"github.com/codex666-cenotaph/rmmagic/server/internal/store"
)

// The fleet dashboard used to derive everything in the browser from a
// sample: the latest 200 jobs and per-device stats for 25 endpoints.
// That is fine for a lab but wrong at 1000+ endpoints, so the numbers
// that need every device or every job are computed here instead.

type fleetRange struct {
	span    time.Duration
	buckets int
}

var fleetRanges = map[string]fleetRange{
	"1h":  {time.Hour, 60},
	"6h":  {6 * time.Hour, 72},
	"24h": {24 * time.Hour, 96},
}

const (
	// metricsLookback bounds how stale a device's "latest" sample may
	// be; older devices are shown without metrics.
	metricsLookback = 24 * time.Hour
	// jobWindow is the window job aggregates cover.
	jobWindow = 24 * time.Hour
	// maxSummaryJobs caps the rows the job aggregate reads. Exceeding it
	// sets truncated so the UI can say the totals are a lower bound.
	maxSummaryJobs   = 200_000
	maxFleetScripts  = 100
	maxFleetFailures = 30
)

// fleetSeriesTTL bounds how long a computed trend series is reused. The
// series comes from the per-site, per-minute summary (milliseconds); only
// before the worker's first run does it scan every raw sample (≈1s for 24h
// at 1500 devices). Metrics and job rollups are cheap and always fresh.
const fleetSeriesTTL = 45 * time.Second

type seriesCacheEntry struct {
	at     time.Time
	series []fleetBucketJSON
}

var fleetSeriesCache = struct {
	sync.Mutex
	m map[string]seriesCacheEntry
}{m: map[string]seriesCacheEntry{}}

// fleetCacheReset empties the series cache (tests).
func fleetCacheReset() {
	fleetSeriesCache.Lock()
	fleetSeriesCache.m = map[string]seriesCacheEntry{}
	fleetSeriesCache.Unlock()
}

// cachedFleetSeries returns the series for key, computing it with fn on
// a miss. Keys include the principal, so scope filtering is preserved.
func cachedFleetSeries(key string, now time.Time, fn func() ([]fleetBucketJSON, error)) ([]fleetBucketJSON, error) {
	fleetSeriesCache.Lock()
	e, ok := fleetSeriesCache.m[key]
	fleetSeriesCache.Unlock()
	if ok && now.Sub(e.at) < fleetSeriesTTL {
		return e.series, nil
	}
	series, err := fn()
	if err != nil {
		return nil, err
	}
	fleetSeriesCache.Lock()
	defer fleetSeriesCache.Unlock()
	if len(fleetSeriesCache.m) > 1000 {
		for k, v := range fleetSeriesCache.m {
			if now.Sub(v.at) >= fleetSeriesTTL {
				delete(fleetSeriesCache.m, k)
			}
		}
	}
	fleetSeriesCache.m[key] = seriesCacheEntry{at: now, series: series}
	return series, nil
}

type fleetMetricJSON struct {
	DeviceID uuid.UUID `json:"device_id"`
	TS       time.Time `json:"ts"`
	CPU      float64   `json:"cpu"`
	Mem      *float64  `json:"mem"`
	Disk     *float64  `json:"disk"`
}

type fleetBucketJSON struct {
	I         int      `json:"i"`
	CPU       float64  `json:"cpu"`
	Mem       *float64 `json:"mem"`
	Reporting int      `json:"reporting"`
}

type fleetScriptJSON struct {
	Name          string     `json:"name"`
	Kind          string     `json:"kind"`
	Runs          int        `json:"runs"`
	Succeeded     int        `json:"succeeded"`
	Failed        int        `json:"failed"`
	Devices       int        `json:"devices"`
	FailedDevices int        `json:"failed_devices"`
	LastRunAt     time.Time  `json:"last_run_at"`
	LastFailedAt  *time.Time `json:"last_failed_at"`
}

type fleetDeviceJobsJSON struct {
	DeviceID uuid.UUID `json:"device_id"`
	Runs     int       `json:"runs"`
	Failed   int       `json:"failed"`
}

type fleetFailureJSON struct {
	ID        uuid.UUID `json:"id"`
	Name      string    `json:"name"`
	Kind      string    `json:"kind"`
	DeviceID  uuid.UUID `json:"device_id"`
	Hostname  string    `json:"hostname"`
	Status    string    `json:"status"`
	CreatedAt time.Time `json:"created_at"`
}

type fleetJobsJSON struct {
	Since       time.Time             `json:"since"`
	Total       int                   `json:"total"`
	Truncated   bool                  `json:"truncated"`
	ByStatus    map[string]int        `json:"by_status"`
	Hourly      []int                 `json:"hourly"`       // 24 hourly counts, oldest first
	RangeCounts []int                 `json:"range_counts"` // per chart bucket
	Scripts     []fleetScriptJSON     `json:"scripts"`
	Devices     []fleetDeviceJobsJSON `json:"devices"` // devices with ≥1 job
	Failures    []fleetFailureJSON    `json:"failures"`
}

type fleetJSON struct {
	GeneratedAt   time.Time         `json:"generated_at"`
	Range         string            `json:"range"`
	Since         time.Time         `json:"since"`
	BucketSeconds int               `json:"bucket_seconds"`
	Buckets       int               `json:"buckets"`
	Metrics       []fleetMetricJSON `json:"metrics"`
	Series        []fleetBucketJSON `json:"series"`
	Jobs          *fleetJobsJSON    `json:"jobs"`
}

func isFailedJobStatus(s string) bool {
	return s == "failed" || s == "timed_out" || s == "expired"
}

func jobDisplayName(kind, script string) string {
	if script != "" {
		return script
	}
	switch kind {
	case "package_install":
		return "Install package"
	case "package_remove":
		return "Remove package"
	case "agent_upgrade":
		return "Upgrade agent"
	case "cloud_task":
		return "CloudManager task"
	case "os_update":
		return "OS update"
	}
	return "Script run"
}

// summarizeJobs aggregates jobs (newest first) that ran on visible
// devices. hostnames doubles as the visibility set: jobs on devices not
// in it are skipped. rangeSince/bucket place jobs on the chart's
// buckets.
func summarizeJobs(jobs []store.JobLite, hostnames map[uuid.UUID]string, now, rangeSince time.Time, bucket time.Duration, buckets int) *fleetJobsJSON {
	out := &fleetJobsJSON{
		Since:       now.Add(-jobWindow),
		ByStatus:    map[string]int{},
		Hourly:      make([]int, 24),
		RangeCounts: make([]int, buckets),
		Scripts:     []fleetScriptJSON{},
		Devices:     []fleetDeviceJobsJSON{},
		Failures:    []fleetFailureJSON{},
	}
	type scriptAgg struct {
		fleetScriptJSON
		devices, failedDevices map[uuid.UUID]bool
	}
	scripts := map[string]*scriptAgg{}
	devices := map[uuid.UUID]*fleetDeviceJobsJSON{}

	for _, j := range jobs {
		host, ok := hostnames[j.DeviceID]
		if !ok || j.CreatedAt.Before(out.Since) {
			continue
		}
		failed := isFailedJobStatus(j.Status)
		out.Total++
		out.ByStatus[j.Status]++

		if h := int(now.Sub(j.CreatedAt) / time.Hour); h >= 0 && h < 24 {
			out.Hourly[23-h]++
		}
		if !j.CreatedAt.Before(rangeSince) {
			if i := int(j.CreatedAt.Sub(rangeSince) / bucket); i >= 0 && i < buckets {
				out.RangeCounts[i]++
			}
		}

		name := jobDisplayName(j.Kind, j.ScriptName)
		key := j.Kind + "\x00" + name
		s := scripts[key]
		if s == nil {
			s = &scriptAgg{
				fleetScriptJSON: fleetScriptJSON{Name: name, Kind: j.Kind, LastRunAt: j.CreatedAt},
				devices:         map[uuid.UUID]bool{},
				failedDevices:   map[uuid.UUID]bool{},
			}
			scripts[key] = s
		}
		s.Runs++
		s.devices[j.DeviceID] = true
		if j.CreatedAt.After(s.LastRunAt) {
			s.LastRunAt = j.CreatedAt
		}
		if j.Status == "succeeded" {
			s.Succeeded++
		}

		d := devices[j.DeviceID]
		if d == nil {
			d = &fleetDeviceJobsJSON{DeviceID: j.DeviceID}
			devices[j.DeviceID] = d
		}
		d.Runs++

		if failed {
			s.Failed++
			s.failedDevices[j.DeviceID] = true
			if s.LastFailedAt == nil || j.CreatedAt.After(*s.LastFailedAt) {
				t := j.CreatedAt
				s.LastFailedAt = &t
			}
			d.Failed++
			// jobs arrive newest first, so the first N failures are the latest.
			if len(out.Failures) < maxFleetFailures {
				out.Failures = append(out.Failures, fleetFailureJSON{
					ID: j.ID, Name: name, Kind: j.Kind, DeviceID: j.DeviceID,
					Hostname: host, Status: j.Status, CreatedAt: j.CreatedAt,
				})
			}
		}
	}

	for _, s := range scripts {
		s.Devices = len(s.devices)
		s.FailedDevices = len(s.failedDevices)
		out.Scripts = append(out.Scripts, s.fleetScriptJSON)
	}
	sort.Slice(out.Scripts, func(a, b int) bool {
		x, y := out.Scripts[a], out.Scripts[b]
		if x.Failed != y.Failed {
			return x.Failed > y.Failed
		}
		if x.Runs != y.Runs {
			return x.Runs > y.Runs
		}
		return x.Name < y.Name
	})
	if len(out.Scripts) > maxFleetScripts {
		out.Scripts = out.Scripts[:maxFleetScripts]
	}
	for _, d := range devices {
		out.Devices = append(out.Devices, *d)
	}
	sort.Slice(out.Devices, func(a, b int) bool {
		x, y := out.Devices[a], out.Devices[b]
		if x.Failed != y.Failed {
			return x.Failed > y.Failed
		}
		return x.DeviceID.String() < y.DeviceID.String()
	})
	return out
}

func (s *Server) handleFleetDashboard(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	p, _ := auth.PrincipalFrom(ctx)

	rangeKey := r.URL.Query().Get("range")
	if rangeKey == "" {
		rangeKey = "24h"
	}
	rg, ok := fleetRanges[rangeKey]
	if !ok {
		writeError(w, http.StatusBadRequest, "range must be 1h, 6h or 24h")
		return
	}
	var customerFilter *uuid.UUID
	if v := r.URL.Query().Get("customer"); v != "" {
		id, err := uuid.Parse(v)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid customer")
			return
		}
		customerFilter = &id
	}
	now := time.Now().UTC()
	bucket := rg.span / time.Duration(rg.buckets)
	// Align buckets to the clock so consecutive requests share bucket
	// edges (and a cached series stays valid); the last bucket is the
	// one in progress.
	since := now.Truncate(bucket).Add(bucket - rg.span)

	out := fleetJSON{
		GeneratedAt: now, Range: rangeKey, Since: since,
		BucketSeconds: int(bucket / time.Second), Buckets: rg.buckets,
		Metrics: []fleetMetricJSON{}, Series: []fleetBucketJSON{},
	}
	err := s.Store.WithTenant(ctx, p.TenantID, func(tx pgx.Tx) error {
		all, err := store.ListDevices(ctx, tx)
		if err != nil {
			return err
		}
		visible := visibleDevices(ctx, tx, p, all)
		if customerFilter != nil {
			scoped := visible[:0:0]
			for _, d := range visible {
				if d.CustomerID == *customerFilter {
					scoped = append(scoped, d)
				}
			}
			visible = scoped
		}
		hostnames := make(map[uuid.UUID]string, len(visible))
		for _, d := range visible {
			hostnames[d.ID] = d.Hostname
		}
		// nil = no filter (tenant-wide); otherwise the visible IDs, which
		// may be empty, and an empty ANY() correctly matches nothing.
		var ids []uuid.UUID
		if len(visible) != len(all) {
			ids = make([]uuid.UUID, 0, len(visible))
			for _, d := range visible {
				ids = append(ids, d.ID)
			}
		}

		metrics, err := store.LatestDeviceMetrics(ctx, tx, ids, now.Add(-metricsLookback))
		if err != nil {
			return err
		}
		for _, m := range metrics {
			out.Metrics = append(out.Metrics, fleetMetricJSON{
				DeviceID: m.DeviceID, TS: m.TS, CPU: m.CPU, Mem: m.Mem, Disk: m.Disk,
			})
		}

		tok := ""
		if p.APITokenID != nil {
			tok = p.APITokenID.String()
		}
		cust := ""
		if customerFilter != nil {
			cust = customerFilter.String()
		}
		key := fmt.Sprintf("%s|%s|%s|%s|%s|%d", p.TenantID, p.UserID, tok, cust, rangeKey, since.Unix())
		series, err := cachedFleetSeries(key, now, func() ([]fleetBucketJSON, error) {
			// From the per-site, per-minute summary (the worker keeps it);
			// scope is always whole sites, so their sums are exact. Until
			// the worker's first run, every raw sample.
			var sites []uuid.UUID
			if ids != nil {
				seen := map[uuid.UUID]bool{}
				sites = []uuid.UUID{}
				for _, d := range visible {
					if !seen[d.SiteID] {
						seen[d.SiteID] = true
						sites = append(sites, d.SiteID)
					}
				}
			}
			mins, ok, err := store.FleetMinutes(ctx, tx, sites, ids, since)
			if err != nil {
				return nil, err
			}
			var rows []store.FleetBucket
			if ok {
				rows = store.BucketFleetMinutes(mins, since, bucket)
			} else if rows, err = store.FleetSeries(ctx, tx, ids, since, bucket); err != nil {
				return nil, err
			}
			out := []fleetBucketJSON{}
			for _, b := range rows {
				if b.Index >= 0 && b.Index < rg.buckets {
					out = append(out, fleetBucketJSON{I: b.Index, CPU: b.CPU, Mem: b.Mem, Reporting: b.Reporting})
				}
			}
			return out, nil
		})
		if err != nil {
			return err
		}
		out.Series = series

		if p.Has(auth.PermScriptsRead) {
			jobs, err := store.ListJobsSince(ctx, tx, now.Add(-jobWindow), maxSummaryJobs)
			if err != nil {
				return err
			}
			out.Jobs = summarizeJobs(jobs, hostnames, now, since, bucket, rg.buckets)
			out.Jobs.Truncated = len(jobs) >= maxSummaryJobs
		}
		return nil
	})
	if err != nil {
		writeStoreError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}
