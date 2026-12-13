// Package changelog serves the change list built into this server: the
// commits behind the running version, which the portal shows when the
// version in the user menu is clicked. scripts/changelog.sh writes
// data/changes.json before the server image is built (the image's build
// context has no git history); a build without it has no change list.
package changelog

import (
	"embed"
	"encoding/json"
	"errors"
	"io/fs"
	"sync"
)

//go:embed all:data
var data embed.FS

// Commit is one change: a commit on the branch the server was built from.
type Commit struct {
	Hash    string `json:"hash"`
	Short   string `json:"short"`
	Date    string `json:"date"`
	Author  string `json:"author"`
	Subject string `json:"subject"`
	Body    string `json:"body"`
	// Releases are the release tags of the first release with this
	// commit; empty when no release has it yet.
	Releases []string `json:"releases"`
}

// Log is the change list of one build, newest commit first.
type Log struct {
	Head        string   `json:"head"`
	GeneratedAt string   `json:"generated_at"`
	Commits     []Commit `json:"commits"`
}

var load = sync.OnceValues(func() (*Log, error) { return parse(data) })

// Get returns the build's change list, or nil when the build has none.
func Get() (*Log, error) { return load() }

func parse(fsys fs.FS) (*Log, error) {
	b, err := fs.ReadFile(fsys, "data/changes.json")
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l Log
	if err := json.Unmarshal(b, &l); err != nil {
		return nil, err
	}
	for i := range l.Commits {
		if l.Commits[i].Releases == nil {
			l.Commits[i].Releases = []string{}
		}
	}
	return &l, nil
}
