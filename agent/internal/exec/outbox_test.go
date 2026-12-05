package exec

import (
	"fmt"
	"testing"
)

func TestOutbox(t *testing.T) {
	dir := t.TempDir()
	o, err := NewOutbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := o.Put("a", []byte("A")); err != nil {
		t.Fatal(err)
	}
	o.Put("b", []byte("B"))
	if p := o.Pending(); len(p) != 2 || p[0].CommandID != "a" || string(p[1].Data) != "B" {
		t.Fatalf("pending %+v", p)
	}
	o.MarkSent("a")
	if p := o.Pending(); len(p) != 1 || p[0].CommandID != "b" {
		t.Fatalf("sent result still pending: %+v", p)
	}
	// A sent result stays for a redelivery.
	if d, ok := o.Get("a"); !ok || string(d) != "A" {
		t.Fatal("sent result dropped")
	}

	// Survives a restart.
	o2, err := NewOutbox(dir)
	if err != nil {
		t.Fatal(err)
	}
	if p := o2.Pending(); len(p) != 1 || p[0].CommandID != "b" {
		t.Fatalf("after reload: %+v", p)
	}
	if _, ok := o2.Get("a"); !ok {
		t.Fatal("sent result lost on reload")
	}

	// Over the cap, delivered results go before undelivered ones.
	for i := 0; i < OutboxCap-1; i++ { // one over the cap
		o2.Put(fmt.Sprintf("c%d", i), []byte("x"))
	}
	if _, ok := o2.Get("a"); ok {
		t.Error("the delivered result outlived the cap")
	}
	if _, ok := o2.Get("b"); !ok {
		t.Error("an undelivered result was evicted while a delivered one could go")
	}
}
