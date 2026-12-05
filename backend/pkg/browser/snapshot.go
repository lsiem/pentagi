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
	truncatedMarker  = "\n[truncated]"
)

func Render(url, title, pageText string, elements []Element) Snapshot {
	var b strings.Builder
	refs := make(map[int]int64, len(elements))

	fmt.Fprintf(&b, "URL: %s\nTitle: %s\n\n## Interactive elements\n", url, title)
	if len(elements) == 0 {
		b.WriteString("(none)\n")
	}
	for i, el := range elements {
		n := i + 1
		refs[n] = el.NodeID
		fmt.Fprintf(&b, "[%d] %s %q", n, el.Role, el.Name)
		// A typed password must never reach the agent or its logs.
		if el.Value != "" && el.Type != "password" {
			fmt.Fprintf(&b, " value=%q", el.Value)
		}
		if el.Role == "select" {
			fmt.Fprintf(&b, " options=[%s]", strings.Join(el.Options, ", "))
		}
		b.WriteByte('\n')
	}
	b.WriteString("\n## Page\n")

	budget := maxSnapshotBytes - b.Len()
	if len(pageText) > budget {
		cut := max(budget-len(truncatedMarker), 0)
		for cut > 0 && !utf8.RuneStart(pageText[cut]) {
			cut--
		}
		pageText = pageText[:cut] + truncatedMarker
	}
	b.WriteString(pageText)

	return Snapshot{Text: b.String(), Refs: refs}
}
