package conn

import "testing"

func TestPlainHTTPToPublicHost(t *testing.T) {
	cases := map[string]bool{
		"https://rmm.example.com": false,
		"http://rmm.example.com":  true,
		"http://203.0.113.9:8080": true,
		"http://192.168.1.10":     false,
		"http://10.0.0.5:80":      false,
		"http://localhost:8080":   false,
		"http://127.0.0.1:8080":   false,
		"http://[::1]:8080":       false,
		"http://rmmserver":        false,
		"http://rmm.lan":          false,
		"HTTP://RMM.EXAMPLE.COM/": true,
		"wss://rmm.example.com":   false,
	}
	for in, want := range cases {
		if got := PlainHTTPToPublicHost(in); got != want {
			t.Errorf("PlainHTTPToPublicHost(%q) = %v, want %v", in, got, want)
		}
	}
}
