package api

import "testing"

func TestValidScreenConnectURL(t *testing.T) {
	for u, ok := range map[string]bool{
		"": true,
		"https://help.knoworries.nl/Host#Access/All%20Machines/{$INVENTORY_NUMBER}": true,
		"http://sc.example.com/Host#Access/All%20Machines/{$INVENTORY_NUMBER}":      true,
		"https://help.knoworries.nl/Host#Access/All%20Machines/":                    false,
		"javascript:alert(1)//{$INVENTORY_NUMBER}":                                  false,
		"/relative/{$INVENTORY_NUMBER}":                                             false,
	} {
		if got := validScreenConnectURL(u) == ""; got != ok {
			t.Errorf("%q: valid=%v, want %v", u, got, ok)
		}
	}
}
