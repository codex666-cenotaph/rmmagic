// Package winget searches the public winget catalog and writes the
// PowerShell scripts that install, update and uninstall a winget package
// on Windows devices.
//
// The catalog is the community repository's pre-indexed source
// (source2.msix: an MSIX/zip holding a SQLite index of every package's id,
// name, moniker, latest version and tags), the same index the winget client
// downloads. It is fetched on first use, kept in memory (about 17k
// packages) and refreshed daily in the background.
package winget

import (
	"archive/zip"
	"bytes"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite" // SQLite driver for the catalog index
)

// DefaultSourceURL is the community repository's index.
const DefaultSourceURL = "https://cdn.winget.microsoft.com/cache/source2.msix"

const (
	// RefreshAfter is how old the in-memory catalog may get before a search
	// triggers a background refresh.
	RefreshAfter = 24 * time.Hour
	// retryAfter keeps a failed download from being retried on every
	// keystroke of a search.
	retryAfter = 5 * time.Minute
	// maxSourceBytes bounds the download (the index is about 4 MB).
	maxSourceBytes = 128 << 20
)

// Package is one catalog entry.
type Package struct {
	ID        string   `json:"id"`
	Name      string   `json:"name"`
	Publisher string   `json:"publisher"`
	Moniker   string   `json:"moniker,omitempty"`
	Version   string   `json:"version"`
	Tags      []string `json:"tags,omitempty"`

	// lower-cased copies for matching
	lid, lname, lmoniker string
	ltags                []string
}

// Catalog is the searchable winget catalog. The zero value is not usable;
// use NewCatalog.
type Catalog struct {
	sourceURL string
	client    *http.Client

	mu       sync.Mutex
	pkgs     []Package
	byID     map[string]int
	loadedAt time.Time
	failedAt time.Time
	lastErr  error
	loading  chan struct{} // non-nil while a download runs
}

// NewCatalog returns a catalog that downloads from sourceURL (empty means
// DefaultSourceURL). Nothing is fetched until the first search.
func NewCatalog(sourceURL string) *Catalog {
	if sourceURL == "" {
		sourceURL = DefaultSourceURL
	}
	return &Catalog{sourceURL: sourceURL, client: &http.Client{Timeout: 2 * time.Minute}}
}

// Status describes the loaded catalog.
type Status struct {
	Packages int        `json:"packages"`
	LoadedAt *time.Time `json:"loaded_at"`
}

// ErrUnavailable means the catalog could not be downloaded.
var ErrUnavailable = errors.New("the winget catalog is unavailable")

// ensure makes sure a catalog is loaded, downloading it (and waiting) when
// there is none yet, and starting a background refresh when it is stale.
func (c *Catalog) ensure(ctx context.Context) error {
	c.mu.Lock()
	have := c.pkgs != nil
	stale := have && time.Since(c.loadedAt) > RefreshAfter
	recentlyFailed := !c.failedAt.IsZero() && time.Since(c.failedAt) < retryAfter
	if have && (!stale || recentlyFailed || c.loading != nil) {
		c.mu.Unlock()
		return nil
	}
	if !have && recentlyFailed {
		err := c.lastErr
		c.mu.Unlock()
		return fmt.Errorf("%w: %v", ErrUnavailable, err)
	}
	wait := c.loading
	if wait == nil {
		wait = make(chan struct{})
		c.loading = wait
		go c.load(wait)
	}
	c.mu.Unlock()

	if have {
		return nil // stale but usable; the refresh runs in the background
	}
	select {
	case <-wait:
	case <-ctx.Done():
		return ctx.Err()
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pkgs == nil {
		return fmt.Errorf("%w: %v", ErrUnavailable, c.lastErr)
	}
	return nil
}

// load downloads and indexes the catalog, then closes done.
func (c *Catalog) load(done chan struct{}) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	pkgs, err := c.fetch(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.failedAt, c.lastErr = time.Now(), err
	} else {
		c.setLocked(pkgs)
	}
	c.loading = nil
	close(done)
}

func (c *Catalog) setLocked(pkgs []Package) {
	c.pkgs = pkgs
	c.byID = make(map[string]int, len(pkgs))
	for i := range pkgs {
		c.byID[pkgs[i].lid] = i
	}
	c.loadedAt, c.failedAt, c.lastErr = time.Now(), time.Time{}, nil
}

func (c *Catalog) fetch(ctx context.Context) ([]Package, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.sourceURL, nil)
	if err != nil {
		return nil, err
	}
	resp, err := c.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download %s: HTTP %d", c.sourceURL, resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxSourceBytes+1))
	if err != nil {
		return nil, err
	}
	if len(body) > maxSourceBytes {
		return nil, errors.New("catalog download is too large")
	}
	return ParseSource(body)
}

// ParseSource reads the packages out of a source2.msix file.
func ParseSource(msix []byte) ([]Package, error) {
	zr, err := zip.NewReader(bytes.NewReader(msix), int64(len(msix)))
	if err != nil {
		return nil, fmt.Errorf("catalog is not an msix package: %w", err)
	}
	var index *zip.File
	for _, f := range zr.File {
		if f.Name == "Public/index.db" {
			index = f
			break
		}
	}
	if index == nil {
		return nil, errors.New("catalog has no Public/index.db")
	}
	// SQLite reads from a file: unpack the index to a temporary one.
	tmp, err := os.CreateTemp("", "winget-index-*.db")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	rc, err := index.Open()
	if err != nil {
		tmp.Close()
		return nil, err
	}
	_, err = io.Copy(tmp, io.LimitReader(rc, maxSourceBytes))
	rc.Close()
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return nil, err
	}
	return readIndex(tmp.Name())
}

func readIndex(path string) ([]Package, error) {
	db, err := sql.Open("sqlite", "file:"+path+"?mode=ro")
	if err != nil {
		return nil, err
	}
	defer db.Close()

	rows, err := db.Query(`SELECT rowid, id, name, COALESCE(moniker, ''), latest_version FROM packages`)
	if err != nil {
		return nil, fmt.Errorf("read catalog index: %w", err)
	}
	var pkgs []Package
	byRow := map[int64]int{}
	for rows.Next() {
		var rowid int64
		var p Package
		if err := rows.Scan(&rowid, &p.ID, &p.Name, &p.Moniker, &p.Version); err != nil {
			rows.Close()
			return nil, err
		}
		byRow[rowid] = len(pkgs)
		pkgs = append(pkgs, p)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}

	// Tags are optional: an index without them still searches by name.
	if trows, err := db.Query(`SELECT m.package, t.tag FROM tags2_map m JOIN tags2 t ON t.rowid = m.tag`); err == nil {
		for trows.Next() {
			var pkg int64
			var tag string
			if trows.Scan(&pkg, &tag) == nil {
				if i, ok := byRow[pkg]; ok && len(pkgs[i].Tags) < 12 {
					pkgs[i].Tags = append(pkgs[i].Tags, tag)
				}
			}
		}
		trows.Close()
	}

	for i := range pkgs {
		p := &pkgs[i]
		p.Publisher = publisherOf(p.ID)
		p.lid, p.lname, p.lmoniker = strings.ToLower(p.ID), strings.ToLower(p.Name), strings.ToLower(p.Moniker)
		for _, t := range p.Tags {
			p.ltags = append(p.ltags, strings.ToLower(t))
		}
	}
	if len(pkgs) == 0 {
		return nil, errors.New("catalog index is empty")
	}
	return pkgs, nil
}

// publisherOf is the publisher part of a package id: "Google" for
// "Google.Chrome". The index only stores a normalized publisher.
func publisherOf(id string) string {
	if i := strings.IndexByte(id, '.'); i > 0 {
		return id[:i]
	}
	return ""
}

// Search returns up to limit packages matching query, best match first.
// Every word of the query must match the package's id, name, moniker or a
// tag.
func (c *Catalog) Search(ctx context.Context, query string, limit int) ([]Package, Status, error) {
	if err := c.ensure(ctx); err != nil {
		return nil, Status{}, err
	}
	c.mu.Lock()
	pkgs, st := c.pkgs, c.statusLocked()
	c.mu.Unlock()
	return search(pkgs, query, limit), st, nil
}

// Get returns the package with this id (case-insensitive).
func (c *Catalog) Get(ctx context.Context, id string) (Package, bool, error) {
	if err := c.ensure(ctx); err != nil {
		return Package{}, false, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	i, ok := c.byID[strings.ToLower(id)]
	if !ok {
		return Package{}, false, nil
	}
	return c.pkgs[i], true, nil
}

func (c *Catalog) statusLocked() Status {
	st := Status{Packages: len(c.pkgs)}
	if !c.loadedAt.IsZero() {
		t := c.loadedAt
		st.LoadedAt = &t
	}
	return st
}

// SetPackages replaces the catalog (tests, or a server with no internet
// access that loads an index another way).
func (c *Catalog) SetPackages(pkgs []Package) {
	for i := range pkgs {
		p := &pkgs[i]
		if p.Publisher == "" {
			p.Publisher = publisherOf(p.ID)
		}
		p.lid, p.lname, p.lmoniker = strings.ToLower(p.ID), strings.ToLower(p.Name), strings.ToLower(p.Moniker)
		p.ltags = nil
		for _, t := range p.Tags {
			p.ltags = append(p.ltags, strings.ToLower(t))
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.setLocked(pkgs)
}

func search(pkgs []Package, query string, limit int) []Package {
	words := strings.Fields(strings.ToLower(query))
	if len(words) == 0 {
		return []Package{}
	}
	if limit <= 0 || limit > 100 {
		limit = 25
	}
	type hit struct {
		i     int
		score int
	}
	var hits []hit
	whole := strings.Join(words, " ")
	for i := range pkgs {
		p := &pkgs[i]
		total := 0
		for _, w := range words {
			s := wordScore(p, w)
			if s == 0 {
				total = -1
				break
			}
			total += s
		}
		if total < 0 {
			continue
		}
		// The whole query matching exactly beats piecewise matches.
		switch whole {
		case p.lid, p.lmoniker:
			total += 1000
		case p.lname:
			total += 800
		}
		hits = append(hits, hit{i, total})
	}
	sort.Slice(hits, func(a, b int) bool {
		if hits[a].score != hits[b].score {
			return hits[a].score > hits[b].score
		}
		// On a tie the shorter id wins: a base package ("Mozilla.Firefox")
		// before its variants ("Mozilla.Firefox.af", ".ESR").
		pa, pb := &pkgs[hits[a].i], &pkgs[hits[b].i]
		if len(pa.ID) != len(pb.ID) {
			return len(pa.ID) < len(pb.ID)
		}
		if len(pa.Name) != len(pb.Name) {
			return len(pa.Name) < len(pb.Name)
		}
		return pa.lid < pb.lid
	})
	if len(hits) > limit {
		hits = hits[:limit]
	}
	out := make([]Package, len(hits))
	for k, h := range hits {
		out[k] = pkgs[h.i]
	}
	return out
}

// wordScore rates how well one query word matches a package (0 = no match).
func wordScore(p *Package, w string) int {
	switch {
	case p.lid == w || p.lmoniker == w:
		return 100
	case p.lname == w:
		return 90
	case strings.HasPrefix(p.lname, w):
		return 70
	case strings.HasPrefix(p.lid, w) || hasWordPrefix(p.lname, w):
		return 60
	case strings.Contains(p.lname, w):
		return 45
	case strings.Contains(p.lid, w) || strings.Contains(p.lmoniker, w):
		return 40
	}
	for _, t := range p.ltags {
		if t == w {
			return 30
		}
	}
	for _, t := range p.ltags {
		if strings.Contains(t, w) {
			return 15
		}
	}
	return 0
}

// hasWordPrefix reports whether some word of s starts with w.
func hasWordPrefix(s, w string) bool {
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ' ' || r == '-' || r == '.' || r == '(' }) {
		if strings.HasPrefix(f, w) {
			return true
		}
	}
	return false
}
