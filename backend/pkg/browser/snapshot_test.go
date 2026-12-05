package browser

import (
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
	s := Render("u", "t", strings.Repeat("é", 20000), els)
	assert.LessOrEqual(t, len(s.Text), 32768)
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
