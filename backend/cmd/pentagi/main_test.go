package main

import (
	"strings"
	"testing"
)

func TestMain_SandboxReachesBrowser_WarnsForNetworksThatReachTheBrowser(t *testing.T) {
	for _, tc := range []struct {
		network string
		warn    bool
	}{
		{"", false},
		{"pentagi-network", false},
		{"host", true},
		{"browser-network", true},
	} {
		t.Run("network "+tc.network, func(t *testing.T) {
			got := sandboxReachesBrowser(tc.network)
			if warned := strings.Contains(got, "DevTools port"); warned != tc.warn {
				t.Errorf("sandboxReachesBrowser(%q) = %q, want a warning: %v", tc.network, got, tc.warn)
			}
		})
	}
}
