package store

import "testing"

func TestFilterMediaDisks(t *testing.T) {
	in := []byte(`[{"mount":"C:","used":50,"total":100},{"mount":"D:","used":10,"total":10,"fstype":"CDFS"},{"mount":"E:","used":5,"total":5}]`)
	got := string(filterMediaDisks(in, map[string]bool{"E:": true}))
	want := `[{"mount":"C:","total":100,"used":50}]`
	if got != want {
		t.Fatalf("got %s want %s", got, want)
	}
	clean := []byte(`[{"mount":"/","used":1,"total":2}]`)
	if string(filterMediaDisks(clean, nil)) != string(clean) {
		t.Fatal("clean input should be returned unchanged")
	}
	if string(filterMediaDisks([]byte(`{}`), nil)) != `{}` {
		t.Fatal("non-array input should be returned unchanged")
	}
	for _, fs := range []string{"CDFS", "udf", " iso9660 ", "squashfs"} {
		if !IsMediaFS(fs) {
			t.Errorf("%q should be media", fs)
		}
	}
	for _, fs := range []string{"NTFS", "ext4", "", "apfs"} {
		if IsMediaFS(fs) {
			t.Errorf("%q should not be media", fs)
		}
	}
}
