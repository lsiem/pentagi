package registry

import (
	"os"
	"path/filepath"
	"testing"

	"pentagi/cmd/installer/checker"
	"pentagi/cmd/installer/files"
	"pentagi/cmd/installer/state"
	"pentagi/cmd/installer/wizard/controller"
	"pentagi/cmd/installer/wizard/models"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"
)

func TestRegistry_GetScreen_BuildsEveryToolsScreen(t *testing.T) {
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
	s, w := styles.New(), window.New()
	r := NewRegistry(c, s, w, files.NewFiles(), nil)

	items := models.NewToolsHandler(c, s, w).LoadItems()
	if !containsScreen(items, models.BrowserFormScreen) {
		t.Errorf("the tools menu does not offer %s", models.BrowserFormScreen)
	}
	for _, item := range items {
		if _, mock := r.GetScreen(item.ID).(*models.MockFormModel); mock {
			t.Errorf("the tools menu offers %s, which has no registered screen", item.ID)
		}
	}
}

func containsScreen(items []models.ListItem, id models.ScreenID) bool {
	for _, item := range items {
		if item.ID == id {
			return true
		}
	}
	return false
}
