package models

import (
	"testing"

	tea "github.com/charmbracelet/bubbletea"
)

func TestTypes_RestoreModel_RestoresTheUpdateAndBrowserScreens(t *testing.T) {
	for _, model := range []tea.Model{(*InstallerUpdateModel)(nil), (*UpdateOverviewModel)(nil), (*BrowserFormModel)(nil)} {
		if RestoreModel(model) == nil {
			t.Errorf("%T is missing its branch in RestoreModel", model)
		}
	}
}
