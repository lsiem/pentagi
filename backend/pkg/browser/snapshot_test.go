package browser

import (
	"strconv"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
)

func TestSnapshot_Render_NumbersElementsAndMapsRefs(t *testing.T) {
	s := Render("https://t.example/login", "Sign in", "Welcome", []Element{
		{NodeID: 41, Role: "input", Name: "Email", Type: "email", Value: "a@b.c"},
		{NodeID: 57, Role: "button", Name: "Sign in"},
	})
	want := "URL: https://t.example/login\nTitle: Sign in\n\n## Interactive elements\n" +
		"[1] input \"Email\" value=\"a@b.c\"\n[2] button \"Sign in\"\n\n## Page\nWelcome"
	assert.Equal(t, want, s.Text)
	assert.Equal(t, map[int]int64{1: 41, 2: 57}, s.Refs)
}

func TestSnapshot_Render_OmitsPasswordValue(t *testing.T) {
	s := Render("https://t.example", "T", "p", []Element{
		{NodeID: 1, Role: "input", Name: "Password", Type: "password", Value: "hunter2"},
	})
	assert.NotContains(t, s.Text, "hunter2")
	assert.Contains(t, s.Text, "[1] input \"Password\"\n")
}

func TestSnapshot_Render_PrintsNoneWithoutElements(t *testing.T) {
	s := Render("u", "t", "body", nil)
	assert.Equal(t, "URL: u\nTitle: t\n\n## Interactive elements\n(none)\n\n## Page\nbody", s.Text)
	assert.Empty(t, s.Refs)
}

func TestSnapshot_Render_TruncatesPageTextAtLimit(t *testing.T) {
	els := []Element{{NodeID: 9, Role: "link", Name: "Home"}}
	s := Render("u", "t", strings.Repeat("€", 20000), els)
	assert.Equal(t, 32766, len(s.Text))
	assert.Equal(t, 10896, strings.Count(s.Text, "€"))
	assert.True(t, strings.HasSuffix(s.Text, "\n[truncated]"))
	assert.Contains(t, s.Text, "## Interactive elements\n[1] link \"Home\"\n\n## Page\n")
	assert.True(t, utf8.ValidString(s.Text))
}

func TestSnapshot_Render_ListsSelectOptions(t *testing.T) {
	s := Render("u", "t", "", []Element{
		{NodeID: 3, Role: "select", Name: "Country", Value: "de", Options: []string{"de", "fr"}},
	})
	assert.Contains(t, s.Text, "[1] select \"Country\" value=\"de\" options=[de, fr]\n")
}

func TestSnapshot_Render_CapsTheElementSection(t *testing.T) {
	els := make([]Element, 5000)
	for i := range els {
		els[i] = Element{NodeID: int64(i + 1), Role: "button", Name: strings.Repeat("x", 100)}
	}
	els[0] = Element{NodeID: 1, Role: "input", Name: "Comment", Value: strings.Repeat("v", 100000)}

	s := Render("u", "t", "body text", els)

	assert.LessOrEqual(t, len(s.Text), 32768)
	assert.GreaterOrEqual(t, len(s.Text), 32768-200, "the section was cut far below the cap")
	assert.Contains(t, s.Text, "[1] input \"Comment\" value=\""+strings.Repeat("v", 200)+"…\"\n")
	assert.True(t, strings.HasSuffix(s.Text, "\n[truncated]"))
	for ref := range s.Refs {
		assert.Contains(t, s.Text, "["+strconv.Itoa(ref)+"] ", "reference %d is mapped but not shown", ref)
	}
	assert.Less(t, len(s.Refs), 5000)
}

func TestSnapshot_Render_CapsSelectOptions(t *testing.T) {
	options := make([]string, 1000)
	for i := range options {
		options[i] = "o" + strconv.Itoa(i)
	}
	s := Render("u", "t", "", []Element{{NodeID: 3, Role: "select", Name: "Country", Options: options}})

	assert.Contains(t, s.Text, "o49, …]\n")
	assert.NotContains(t, s.Text, "o50")
}
