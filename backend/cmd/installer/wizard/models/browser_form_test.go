package models

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/files"
	"pentagi/cmd/installer/state"
	"pentagi/cmd/installer/wizard/controller"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"
)

func browserFormOver(t *testing.T, vars map[string]string) (*BrowserFormModel, controller.Controller) {
	t.Helper()

	example, err := os.ReadFile(filepath.Join("..", "..", "..", "..", "..", ".env.example"))
	if err != nil {
		t.Fatal(err)
	}
	envPath := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(envPath, example, 0o600); err != nil {
		t.Fatal(err)
	}

	st, err := state.NewState(envPath)
	if err != nil {
		t.Fatal(err)
	}
	c := controller.NewController(st, files.NewFiles(), checker.CheckResult{})
	for name, value := range vars {
		if err := c.SetVar(name, value); err != nil {
			t.Fatal(err)
		}
	}

	return NewBrowserFormModel(c, styles.New(), window.New()), c
}

func setBrowserField(t *testing.T, form *BrowserFormModel, key, value string) {
	t.Helper()

	i := slices.IndexFunc(form.GetFormFields(), func(f FormField) bool { return f.Key == key })
	if i < 0 {
		t.Fatalf("the browser form has no %s field", key)
	}
	form.fields[i].Input.SetValue(value)
}

func TestBrowserForm_HandleSave_WritesTheThreeVariables(t *testing.T) {
	for _, tc := range []struct {
		label, startURL, url, wantURL string
	}{
		{"an emptied url falls back to the compose service", "ws://browser:6000", "", "ws://browser:6000"},
		{"a typed url is kept", "ws://browser:6000", "ws://chrome.internal:9333", "ws://chrome.internal:9333"},
		{"a disabled service is enabled by selecting it", "", "", "ws://browser:6000"},
	} {
		t.Run(tc.label, func(t *testing.T) {
			form, c := browserFormOver(t, map[string]string{"BROWSER_URL": tc.startURL})
			form.GetListHelper().SelectByValue(&form.modeList, "enabled")
			form.BuildForm()

			setBrowserField(t, form, "url", tc.url)
			setBrowserField(t, form, "image", "chromedp/headless-shell:131.0.6778.85")
			setBrowserField(t, form, "max_sessions", "3")
			if err := form.HandleSave(); err != nil {
				t.Fatal(err)
			}

			for name, want := range map[string]string{
				"BROWSER_URL":          tc.wantURL,
				"BROWSER_IMAGE":        "chromedp/headless-shell:131.0.6778.85",
				"BROWSER_MAX_SESSIONS": "3",
			} {
				if saved, _ := c.GetVar(name); saved.Value != want {
					t.Errorf("%s = %q, want %q", name, saved.Value, want)
				}
			}
		})
	}
}

func TestBrowserForm_HandleSave_DisablingClearsOnlyTheURL(t *testing.T) {
	form, c := browserFormOver(t, map[string]string{"BROWSER_URL": "ws://browser:6000", "BROWSER_MAX_SESSIONS": "6"})
	form.GetListHelper().SelectByValue(&form.modeList, "disabled")
	form.BuildForm()

	if n := len(form.GetFormFields()); n != 0 {
		t.Errorf("the disabled form shows %d fields, want none", n)
	}
	if err := form.HandleSave(); err != nil {
		t.Fatal(err)
	}

	if saved, _ := c.GetVar("BROWSER_URL"); saved.Value != "" {
		t.Errorf("BROWSER_URL = %q after disabling, want empty", saved.Value)
	}
	if saved, _ := c.GetVar("BROWSER_MAX_SESSIONS"); saved.Value != "6" {
		t.Errorf("BROWSER_MAX_SESSIONS = %q after disabling, want 6", saved.Value)
	}
}

func TestBrowserForm_HandleSave_RefusesANonPositiveSessionCap(t *testing.T) {
	for _, value := range []string{"ten", "0", "-1"} {
		t.Run("the cap "+value+" is refused", func(t *testing.T) {
			form, c := browserFormOver(t, nil)
			form.GetListHelper().SelectByValue(&form.modeList, "enabled")
			form.BuildForm()

			setBrowserField(t, form, "max_sessions", value)
			err := form.HandleSave()
			if err == nil || !strings.Contains(err.Error(), "max sessions") {
				t.Fatalf("HandleSave() = %v, want an error naming max sessions", err)
			}
			if saved, _ := c.GetVar("BROWSER_MAX_SESSIONS"); saved.Value != "10" {
				t.Errorf("BROWSER_MAX_SESSIONS = %q after a refused save, want 10", saved.Value)
			}
		})
	}
}
