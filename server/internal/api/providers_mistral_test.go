package api

import (
	"encoding/json"
	"testing"
)

func TestMistralContentUnmarshal(t *testing.T) {
	cases := map[string]struct {
		in   string
		want string
	}{
		"string": {`{"role":"assistant","content":"hello"}`, "hello"},
		"null":   {`{"role":"assistant","content":null,"tool_calls":[]}`, ""},
		"chunks": {`{"role":"assistant","content":[
			{"type":"thinking","thinking":[{"type":"text","text":"hmm"}]},
			{"type":"text","text":"Hello "},
			{"type":"text","text":"world"}]}`, "Hello world"},
	}
	for name, tc := range cases {
		var m mistralMessage
		if err := json.Unmarshal([]byte(tc.in), &m); err != nil {
			t.Fatalf("%s: unmarshal: %v", name, err)
		}
		if string(m.Content) != tc.want {
			t.Errorf("%s: got %q, want %q", name, m.Content, tc.want)
		}
	}
}

func TestMistralContentMarshalsAsString(t *testing.T) {
	b, err := json.Marshal(mistralMessage{Role: "user", Content: "hi"})
	if err != nil {
		t.Fatal(err)
	}
	if string(b) != `{"role":"user","content":"hi"}` {
		t.Errorf("got %s", b)
	}
}
