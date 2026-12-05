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
