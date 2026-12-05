package models

import (
	"fmt"
	"strconv"
	"strings"

	"pentagi/cmd/installer/wizard/controller"
	"pentagi/cmd/installer/wizard/locale"
	"pentagi/cmd/installer/wizard/logger"
	"pentagi/cmd/installer/wizard/styles"
	"pentagi/cmd/installer/wizard/window"

	"github.com/charmbracelet/bubbles/list"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
)

// BrowserFormModel configures the interactive browser session service
type BrowserFormModel struct {
	*BaseScreen

	modeList     list.Model
	modeDelegate *BaseListDelegate
}

func NewBrowserFormModel(c controller.Controller, s styles.Styles, w window.Window) *BrowserFormModel {
	m := &BrowserFormModel{}

	m.BaseScreen = NewBaseScreen(c, s, w, m, m)
	m.initializeModeList(s)

	return m
}

func (m *BrowserFormModel) initializeModeList(styles styles.Styles) {
	options := []BaseListOption{
		{Value: "enabled", Display: locale.ToolsBrowserEnabled},
		{Value: "disabled", Display: locale.ToolsBrowserDisabled},
	}

	m.modeDelegate = NewBaseListDelegate(
		styles.FormLabel.Align(lipgloss.Center),
		MinMenuWidth-6,
	)

	m.modeList = m.GetListHelper().CreateList(options, m.modeDelegate, MinMenuWidth-6, 2)

	m.GetListHelper().SelectByValue(&m.modeList, m.GetController().GetBrowserConfig().Mode)
}

func (m *BrowserFormModel) getSelectedMode() string {
	if selected := m.GetListHelper().GetSelectedValue(&m.modeList); selected != "" {
		return selected
	}

	return "disabled"
}

// BaseScreenHandler interface implementation

func (m *BrowserFormModel) BuildForm() tea.Cmd {
	config := m.GetController().GetBrowserConfig()
	fields := []FormField{}

	if m.getSelectedMode() == "enabled" {
		fields = append(fields,
			m.createTextField("url", locale.ToolsBrowserURL, locale.ToolsBrowserURLDesc,
				controller.DefaultBrowserURL, config.URL.Value),
			m.createTextField("image", locale.ToolsBrowserImage, locale.ToolsBrowserImageDesc,
				config.Image.Default, config.Image.Value),
			m.createTextField("max_sessions", locale.ToolsBrowserMaxSessions, locale.ToolsBrowserMaxSessionsDesc,
				config.MaxSessions.Default, config.MaxSessions.Value),
		)
	}

	m.SetFormFields(fields)
	return nil
}

func (m *BrowserFormModel) createTextField(key, title, description, placeholder, value string) FormField {
	input := textinput.New()
	input.Prompt = ""
	input.PlaceholderStyle = m.GetStyles().FormPlaceholder
	input.Placeholder = placeholder

	if value != "" {
		input.SetValue(value)
	}

	return FormField{
		Key:         key,
		Title:       title,
		Description: description,
		Input:       input,
		Value:       input.Value(),
	}
}

func (m *BrowserFormModel) GetFormTitle() string {
	return locale.ToolsBrowserFormTitle
}

func (m *BrowserFormModel) GetFormDescription() string {
	return locale.ToolsBrowserFormDescription
}

func (m *BrowserFormModel) GetFormName() string {
	return locale.ToolsBrowserFormName
}

func (m *BrowserFormModel) GetFormSummary() string {
	return ""
}

func (m *BrowserFormModel) GetFormOverview() string {
	var sections []string

	sections = append(sections, m.GetStyles().Subtitle.Render(locale.ToolsBrowserFormTitle))
	sections = append(sections, "")
	sections = append(sections, m.GetStyles().Paragraph.Bold(true).Render(locale.ToolsBrowserFormDescription))
	sections = append(sections, "")
	sections = append(sections, m.GetStyles().Paragraph.Render(locale.ToolsBrowserFormOverview))

	return strings.Join(sections, "\n")
}

func (m *BrowserFormModel) GetCurrentConfiguration() string {
	var sections []string

	sections = append(sections, m.GetStyles().Subtitle.Render(m.GetFormName()))

	config := m.GetController().GetBrowserConfig()
	if config.Mode != "enabled" {
		sections = append(sections, "• "+locale.UIMode+m.GetStyles().Warning.Render(locale.StatusDisabled))
		return strings.Join(sections, "\n")
	}

	sections = append(sections, "• "+locale.UIMode+m.GetStyles().Success.Render(locale.StatusEnabled))
	sections = append(sections, fmt.Sprintf("• %s: %s",
		locale.ToolsBrowserURL, m.GetStyles().Info.Render(config.URL.Value)))
	if image := config.Image.Value; image != "" {
		sections = append(sections, fmt.Sprintf("• %s: %s",
			locale.ToolsBrowserImage, m.GetStyles().Info.Render(image)))
	}
	if maxSessions := config.MaxSessions.Value; maxSessions != "" {
		sections = append(sections, fmt.Sprintf("• %s: %s",
			locale.ToolsBrowserMaxSessions, m.GetStyles().Info.Render(maxSessions)))
	}

	return strings.Join(sections, "\n")
}

func (m *BrowserFormModel) IsConfigured() bool {
	return m.GetController().GetBrowserConfig().Mode == "enabled"
}

func (m *BrowserFormModel) GetHelpContent() string {
	var sections []string

	sections = append(sections, m.GetStyles().Subtitle.Render(locale.ToolsBrowserFormTitle))
	sections = append(sections, "")

	if m.getSelectedMode() == "enabled" {
		sections = append(sections, locale.ToolsBrowserEnabledHelp)
	} else {
		sections = append(sections, locale.ToolsBrowserDisabledHelp)
	}

	return strings.Join(sections, "\n")
}

func (m *BrowserFormModel) HandleSave() error {
	config := m.GetController().GetBrowserConfig()

	newConfig := &controller.BrowserConfig{
		Mode:        m.getSelectedMode(),
		URL:         config.URL,
		Image:       config.Image,
		MaxSessions: config.MaxSessions,
	}

	for _, field := range m.GetFormFields() {
		value := strings.TrimSpace(field.Input.Value())

		switch field.Key {
		case "url":
			newConfig.URL.Value = value
		case "image":
			newConfig.Image.Value = value
		case "max_sessions":
			if value != "" {
				if n, err := strconv.Atoi(value); err != nil || n < 1 {
					return fmt.Errorf("invalid number for max sessions: %s", value)
				}
			}
			newConfig.MaxSessions.Value = value
		}
	}

	if err := m.GetController().UpdateBrowserConfig(newConfig); err != nil {
		logger.Errorf("[BrowserFormModel] SAVE: error updating browser config: %v", err)
		return err
	}

	logger.Log("[BrowserFormModel] SAVE: success")
	return nil
}

func (m *BrowserFormModel) HandleReset() {
	config := m.GetController().ResetBrowserConfig()

	m.GetListHelper().SelectByValue(&m.modeList, config.Mode)

	m.BuildForm()
}

func (m *BrowserFormModel) OnFieldChanged(fieldIndex int, oldValue, newValue string) {}

func (m *BrowserFormModel) GetFormFields() []FormField {
	return m.fields
}

func (m *BrowserFormModel) SetFormFields(fields []FormField) {
	m.fields = fields
}

// BaseListHandler interface implementation

func (m *BrowserFormModel) GetList() *list.Model {
	return &m.modeList
}

func (m *BrowserFormModel) GetListDelegate() *BaseListDelegate {
	return m.modeDelegate
}

func (m *BrowserFormModel) OnListSelectionChanged(oldSelection, newSelection string) {
	m.BuildForm()
}

func (m *BrowserFormModel) GetListTitle() string {
	return locale.ToolsBrowserModeTitle
}

func (m *BrowserFormModel) GetListDescription() string {
	return locale.ToolsBrowserModeDesc
}

func (m *BrowserFormModel) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if msg, ok := msg.(tea.KeyMsg); ok {
		if cmd := m.HandleListInput(msg); cmd != nil {
			return m, cmd
		}
		if cmd := m.HandleFieldInput(msg); cmd != nil {
			return m, cmd
		}
	}

	cmd := m.BaseScreen.Update(msg)
	return m, cmd
}

var _ BaseScreenModel = (*BrowserFormModel)(nil)
var _ BaseScreenHandler = (*BrowserFormModel)(nil)
var _ BaseListHandler = (*BrowserFormModel)(nil)
