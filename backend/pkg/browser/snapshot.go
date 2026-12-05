package browser

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

type Element struct {
	NodeID  int64
	Role    string // link | button | input | select | textarea
	Name    string // accessible name or visible text
	Type    string // input type; "" otherwise
	Value   string
	Options []string // select only
}

type Snapshot struct {
	Text string        // what the agent reads
	Refs map[int]int64 // reference number -> NodeID
}

const (
	maxSnapshotBytes = 32 * 1024
	maxFieldBytes    = 200
	maxLocationBytes = 2048
	maxOptions       = 50
	truncatedMarker  = "\n[truncated]"
	pageHeading      = "\n## Page\n"
)

// Render caps the whole text at maxSnapshotBytes: every field of an element comes from the page,
// which may be hostile, so the element section is budgeted as well as the page text.
func Render(url, title, pageText string, elements []Element) Snapshot {
	var b strings.Builder
	refs := make(map[int]int64, len(elements))

	fmt.Fprintf(&b, "URL: %s\nTitle: %s\n\n## Interactive elements\n", capBytes(url, maxLocationBytes), capBytes(title, maxLocationBytes))
	if len(elements) == 0 {
		b.WriteString("(none)\n")
	}
	elementBudget := maxSnapshotBytes - len(pageHeading) - len(truncatedMarker)
	for i, el := range elements {
		line := renderElement(i+1, el)
		if b.Len()+len(line) > elementBudget {
			b.WriteString(pageHeading[1:])
			b.WriteString(truncatedMarker[1:])
			return Snapshot{Text: b.String(), Refs: refs}
		}
		refs[i+1] = el.NodeID
		b.WriteString(line)
	}
	b.WriteString(pageHeading)

	budget := maxSnapshotBytes - b.Len()
	if len(pageText) > budget {
		pageText = cutAtRune(pageText, max(budget-len(truncatedMarker), 0)) + truncatedMarker
	}
	b.WriteString(pageText)

	return Snapshot{Text: b.String(), Refs: refs}
}

func renderElement(n int, el Element) string {
	var b strings.Builder
	fmt.Fprintf(&b, "[%d] %s %q", n, el.Role, capField(el.Name))
	// A typed password must never reach the agent or its logs.
	if el.Value != "" && el.Type != "password" {
		fmt.Fprintf(&b, " value=%q", capField(el.Value))
	}
	if el.Role == "select" {
		options := el.Options
		if len(options) > maxOptions {
			options = append(options[:maxOptions:maxOptions], "…")
		}
		capped := make([]string, len(options))
		for i, o := range options {
			capped[i] = capField(o)
		}
		fmt.Fprintf(&b, " options=[%s]", strings.Join(capped, ", "))
	}
	b.WriteByte('\n')
	return b.String()
}

func capField(s string) string {
	return capBytes(s, maxFieldBytes)
}

func capBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return cutAtRune(s, n) + "…"
}

func cutAtRune(s string, n int) string {
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
