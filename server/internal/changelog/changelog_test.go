package changelog

import (
	"testing"
	"testing/fstest"
)

func TestParse(t *testing.T) {
	l, err := parse(fstest.MapFS{"data/changes.json": {Data: []byte(`{"head":"abc","generated_at":"2026-12-13T00:00:00Z","commits":[
		{"hash":"abc","short":"abc","date":"2026-12-13T10:00:00+01:00","author":"A","subject":"New","body":"","releases":[]},
		{"hash":"def","short":"def","date":"2026-12-12T10:00:00+01:00","author":"B","subject":"Old","body":"Why\nit changed","releases":["v0.1.1-nightly.20261212"]}]}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if l.Head != "abc" || len(l.Commits) != 2 || l.Commits[1].Releases[0] != "v0.1.1-nightly.20261212" || l.Commits[1].Body != "Why\nit changed" {
		t.Fatalf("unexpected log: %+v", l)
	}
}

func TestParseMissing(t *testing.T) {
	l, err := parse(fstest.MapFS{"data/.gitkeep": {}})
	if err != nil || l != nil {
		t.Fatalf("want no log and no error, got %v, %v", l, err)
	}
}

func TestParseNullReleases(t *testing.T) {
	l, err := parse(fstest.MapFS{"data/changes.json": {Data: []byte(`{"commits":[{"hash":"a"}]}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if l.Commits[0].Releases == nil {
		t.Fatal("releases should be an empty list, not null")
	}
}
