package browser

import (
	"strings"
	"testing"
)

func TestURL_ValidateURL_AcceptsOnlyWebSchemes(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name    string
		raw     string
		allowed bool
	}{
		{"an http url", "http://target.example/login", true},
		{"an https url", "https://target.example/", true},
		{"an upper-case scheme", "HTTPS://target.example/", true},
		{"a local file", "file:///etc/passwd", false},
		{"a browser settings page", "chrome://settings", false},
		{"a script", "javascript:alert(1)", false},
		{"inline data", "data:text/html,x", false},
		{"a blank page", "about:blank", false},
		{"an empty string", "", false},
		{"a url that does not parse", "http://[::1", false},
		{"a scheme without a host", "http:///path", false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			err := ValidateURL(tt.raw)
			if tt.allowed {
				if err != nil {
					t.Fatalf("ValidateURL(%q) = %v, want nil", tt.raw, err)
				}
				return
			}
			if err == nil {
				t.Fatalf("ValidateURL(%q) = nil, want a refusal", tt.raw)
			}
			if !strings.Contains(err.Error(), "only http and https URLs") {
				t.Errorf("ValidateURL(%q) = %q, want it to say only http and https URLs are allowed", tt.raw, err)
			}
		})
	}
}

func TestURL_ValidateURL_RefusesTheBrowsersOwnHost(t *testing.T) {
	t.Parallel()

	for _, raw := range []string{
		"http://127.0.0.1:9222/json/list",
		"http://127.1:9222/json/list",
		"http://2130706433:9222/json/list",
		"http://0x7f000001/",
		"http://0177.0.0.1/",
		"http://localhost:9222/json",
		"http://LOCALHOST./",
		"http://devtools.localhost/",
		"http://[::1]:9222/json",
		"http://[::ffff:127.0.0.1]/",
		"http://0.0.0.0:9222/",
		"http://[::]/",
	} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()

			err := ValidateURL(raw)
			if err == nil {
				t.Fatalf("ValidateURL(%q) = nil, want a refusal", raw)
			}
			if !strings.Contains(err.Error(), "the browser's own host") {
				t.Errorf("ValidateURL(%q) = %q, want it to name the browser's own host", raw, err)
			}
		})
	}

	for _, raw := range []string{"http://10.0.0.5:8080/", "http://127.example.com/", "http://172.17.0.1/"} {
		if err := ValidateURL(raw); err != nil {
			t.Errorf("ValidateURL(%q) = %v, want a target host allowed", raw, err)
		}
	}
}
