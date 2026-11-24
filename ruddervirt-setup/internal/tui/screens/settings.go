// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/tui"
)

// SettingsModel is the sub-model of the Settings screen (screenSettings). It
// holds the UI state for the cursor, the scroll, the edit, and the picker,
// to browse and edit config.SettingFields. After an adoption, it also shows
// the live stabilizer settings from the cluster in the same table (see Rows
// below).
//
// It has no Saving or Error fields, on purpose, unlike PasswordModel and
// HostnameModel. screenUpdateVersions (UpdateModel) reads and writes the
// same "saving..." and error text (settingsSaving and settingsError in
// model.go). State that another screen reads stays on the root Model. Thus
// those two fields stay on the root Model, and View gets them through
// SettingsViewParams. They are not copied here.
type SettingsModel struct {
	Cursor       int
	Scroll       int
	Editing      bool
	ShowAdvanced bool
	ShowNetwork  bool
	Input        textinput.Model

	// The picker sub-mode is for select fields (config.SettingField.Options
	// is not nil) and for boolean stabilizer settings. Enter opens it in
	// place of the free-text edit box above.
	Picking     bool
	PickCursor  int
	PickScroll  int
	PickOptions []string
}

// SettingsRow is one row in the Settings table. It is one of these:
//
//   - A real config.SettingField. It is nested (indented) if it belongs to
//     a group that can collapse.
//   - A row from the live stabilizer cluster state (StabilizerDef), not from
//     config.Config and config.SettingField. StabilizerDef is not nil after
//     stabilizer is adopted, with one row for each entry in
//     settings.StabilizerSettingDefs.
//   - One of the generated toggle or action rows.
type SettingsRow struct {
	Field           config.SettingField
	IsNetworkToggle bool
	IsToggle        bool
	Nested          bool
	// IsStabilizerAction marks the generated "Adopt to ruddervirt.com"
	// action row. See Rows below.
	IsStabilizerAction bool
	StabilizerDef      *settings.StabilizerSettingDef
}

// NetworkSetupLabel is the toggle row that opens and closes the local
// physical network fields below it (the interface, the addressing, and the
// static IP details).
func NetworkSetupLabel(expanded bool) string {
	if expanded {
		return "▼ Local physical network setup"
	}
	return "▶ Local physical network setup"
}

// AdvancedSettingsLabel is the toggle row that opens and closes the advanced
// fields below it. These fields change rarely.
func AdvancedSettingsLabel(expanded bool) string {
	if expanded {
		return "▼ Advanced settings"
	}
	return "▶ Advanced settings"
}

// Rows lays out the Settings table in display order. It takes cfg and
// stabilizerDetected as parameters and does not use the root Model fields
// directly, because other screen groups also read them (see the doc comment
// of this file). The order is:
//
//  1. The "Local physical network setup" toggle row. When it is open, it
//     shows the interface and addressing fields. For static addressing only,
//     it also shows the static IP, prefix, gateway, and DNS fields. All of
//     them are nested one level.
//  2. The other plain fields (automatic updates, k3s version, and others).
//  3. The "Advanced settings" toggle row, and its fields when it is open.
//
// Apply is not one of these rows. It is a fixed action bar below the table
// (see View), one cursor position after the last row here (ScrollCursor).
// Thus the operator can get to it with Down after the end of the list, and
// it is always visible at the bottom of the page, at any scroll position.
func (m SettingsModel) Rows(cfg config.Config, stabilizerDetected bool) []SettingsRow {
	var plain []SettingsRow
	var network []SettingsRow
	var advanced []config.SettingField

	for _, f := range config.SettingFields {
		switch {
		case f.UpdateScreen:
			continue // lives on the Update screen instead
		case f.Key == "system.aileron_ui_enabled" && stabilizerDetected:
			// When stabilizer manages Aileron, this field from config.Config
			// is always locked. Put the live row in the same place, so the
			// operator finds and changes the value in one place, and the
			// value is editable again.
			if def, ok := settings.StabilizerSettingByKey("aileron_ui_enabled"); ok {
				plain = append(plain, SettingsRow{StabilizerDef: &def})
			}
		case f.Advanced:
			advanced = append(advanced, f)
		case f.NetworkSetup:
			network = append(network, SettingsRow{Field: f, Nested: true})
		case f.StaticOnly:
			if cfg.Network.Addressing == "static" {
				network = append(network, SettingsRow{Field: f, Nested: true})
			}
		default:
			plain = append(plain, SettingsRow{Field: f})
		}
	}

	rows := []SettingsRow{{IsNetworkToggle: true}}
	if m.ShowNetwork {
		rows = append(rows, network...)
	}
	rows = append(rows, plain...)
	rows = append(rows, SettingsRow{IsToggle: true})
	if m.ShowAdvanced {
		for _, f := range advanced {
			rows = append(rows, SettingsRow{Field: f, Nested: true})
		}
		if stabilizerDetected {
			// All stabilizer settings except aileron_ui_enabled, which
			// already has its own row above. Never show it two times.
			for i := range settings.StabilizerSettingDefs {
				d := settings.StabilizerSettingDefs[i]
				if d.Key == "aileron_ui_enabled" {
					continue
				}
				rows = append(rows, SettingsRow{StabilizerDef: &d, Nested: true})
			}
		} else {
			// This row is under Advanced, not a plain row. It is a rare
			// action with large effects, which the operator must coordinate
			// with Rudder Virt. It does not belong with the usual settings.
			rows = append(rows, SettingsRow{IsStabilizerAction: true, Nested: true})
		}
	}
	return rows
}

// ScrollCursor limits Cursor to the last real table row for the scroll
// window. Apply is in its own fixed footer below the table (see Rows), never
// in the scroll window. Thus it must never make the table scroll one row
// more than its content needs.
func (m SettingsModel) ScrollCursor(cfg config.Config, stabilizerDetected bool) int {
	if last := len(m.Rows(cfg, stabilizerDetected)) - 1; m.Cursor > last {
		return last
	}
	return m.Cursor
}

// Up moves the cursor of the picker or the table, whichever is active, up by
// one, and limits the scroll again. app.go calls it directly on tea.KeyUp
// while screenSettings is the current screen, like MenuModel.Up. While
// Editing is true, it does nothing, because the free-text input uses the
// arrow keys then, like each other edit box in this application.
func (m SettingsModel) Up(cfg config.Config, stabilizerDetected bool, visibleRows int) SettingsModel {
	if m.Picking {
		if m.PickCursor > 0 {
			m.PickCursor--
		}
		m.PickScroll = clampScroll(m.PickScroll, m.PickCursor, visibleRows)
		return m
	}
	if !m.Editing {
		if m.Cursor > 0 {
			m.Cursor--
		}
		m.Scroll = clampScroll(m.Scroll, m.ScrollCursor(cfg, stabilizerDetected), visibleRows)
	}
	return m
}

// Down is the opposite of Up. See its doc comment. The limit is
// len(Rows(...)), not len - 1, because one cursor position after the last
// real row is Apply, the fixed action bar below the table (see
// ScrollCursor).
func (m SettingsModel) Down(cfg config.Config, stabilizerDetected bool, visibleRows int) SettingsModel {
	if m.Picking {
		if m.PickCursor < len(m.PickOptions)-1 {
			m.PickCursor++
		}
		m.PickScroll = clampScroll(m.PickScroll, m.PickCursor, visibleRows)
		return m
	}
	if !m.Editing {
		if m.Cursor < len(m.Rows(cfg, stabilizerDetected)) {
			m.Cursor++
		}
		m.Scroll = clampScroll(m.Scroll, m.ScrollCursor(cfg, stabilizerDetected), visibleRows)
	}
	return m
}

// Reset sets Cursor, Scroll, Editing, ShowAdvanced, and ShowNetwork back to
// the start state of the screen. app.go calls it each time Settings opens
// from another place (a new start, not the cancel of Picking or Editing,
// which Esc already handles).
//
// It does not change Picking, PickCursor, PickScroll, Input, or PickOptions,
// on purpose. Each caller gets here only after an earlier full reset already
// set those to zero (see the package doc about the general Esc handler).
// That reset clears them explicitly together with this call.
func (m SettingsModel) Reset() SettingsModel {
	m.Cursor = 0
	m.Scroll = 0
	m.Editing = false
	m.ShowAdvanced = false
	m.ShowNetwork = false
	return m
}

// Update sends key presses to Input. The arrow-key navigation of the list
// and the picker (Up and Down above) stays in app.go. The Enter dispatch
// also stays in app.go, because it uses state from other groups: cfg, the
// version and stabilizer caches, and the confirm flows of other screens
// (installConfirmOrigin, screenStabilizerAileronCheck,
// screenStabilizerSettingsConfirm). app.go uses the fields of this struct
// directly, like for the Esc handling of PasswordModel.
func (m SettingsModel) Update(msg tea.Msg) (SettingsModel, tea.Cmd) {
	var cmd tea.Cmd
	m.Input, cmd = m.Input.Update(msg)
	return m, cmd
}

// SettingsViewParams holds the state from other groups that View needs, in
// addition to m: cfg, the version and stabilizer caches, and the shared
// saving and error text. screenUpdateVersions also writes that text (see the
// doc comment of SettingsModel). Thus the values stay on the root Model and
// are not copied onto this struct.
type SettingsViewParams struct {
	Cfg                     config.Config
	Versions                config.VersionCache
	StabilizerSettingsState *settings.StabilizerSettingsState
	// StabilizerValue calculates the display value of a StabilizerDef row.
	// It is a callback and not a direct call to
	// internal/stabilizer/settings, because the logic
	// (stabilizerSettingListValue) stays a bridge function in
	// stabilizer_settings_tui.go of package main, on purpose. See the doc
	// comment of StabilizerSettingsModel for the reason.
	StabilizerValue func(settings.StabilizerSettingDef, *settings.StabilizerSettingsState) string
	Error           string
	Saving          bool
	TermWidth       int
	VisibleRows     int
}

// View renders screenSettings: the picker overlay, and the main table and
// edit prompt.
func (m SettingsModel) View(p SettingsViewParams) string {
	if m.Picking {
		row := m.Rows(p.Cfg, p.Versions.StabilizerDetected)[m.Cursor]
		pickLabel := row.Field.Label
		if row.StabilizerDef != nil {
			pickLabel = row.StabilizerDef.Key
		}
		options := m.PickOptions

		width := runewidth.StringWidth(pickLabel) + 4
		for _, o := range options {
			if l := runewidth.StringWidth(o) + 4; l > width {
				width = l
			}
		}
		termWidth := p.TermWidth
		if termWidth <= 0 {
			termWidth = 80
		}
		if width > termWidth-2 {
			width = termWidth - 2
		}
		if width < 20 {
			width = 20
		}

		topBorder := "╭" + strings.Repeat("─", width) + "╮"
		bottomBorder := "╰" + strings.Repeat("─", width) + "╯"

		s := "\n" + tui.TitleStyle.Render("Settings") + fmt.Sprintf("\n\nSelect %s:\n\n", pickLabel)
		if row.StabilizerDef != nil {
			// The stabilizer and Aileron settings come from
			// stabilizer-settings.yaml, and this screen has no other
			// description of them. The label of a config.Config field
			// usually explains itself, but these do not. Thus show what the
			// setting does before the operator selects a value.
			s += tui.WrapHelp(row.StabilizerDef.Summary, p.TermWidth) + "\n"
			if row.StabilizerDef.Detail != "" && row.StabilizerDef.Detail != row.StabilizerDef.Summary {
				s += tui.WrapHelp(row.StabilizerDef.Detail, p.TermWidth) + "\n"
			}
			s += "\n"
		}

		visible := p.VisibleRows
		start := m.PickScroll
		end := start + visible
		if end > len(options) {
			end = len(options)
		}
		if start > end {
			start = end
		}
		if start > 0 {
			s += tui.HelpStyle.Render(fmt.Sprintf("  ↑ %d more above", start)) + "\n"
		}

		s += tui.ColorBorders(topBorder) + "\n"
		for i := start; i < end; i++ {
			selected := i == m.PickCursor
			cursor := "  "
			cell := fitCell(options[i], width-2)
			if selected {
				cursor = tui.CursorStyle.Render(">") + " "
				cell = tui.SelectedStyle.Render(cell)
			}
			s += fmt.Sprintf("%s%s%s%s\n", tui.ColorBorders("│"), cursor, cell, tui.ColorBorders("│"))
		}
		s += tui.ColorBorders(bottomBorder) + "\n"
		if end < len(options) {
			s += tui.HelpStyle.Render(fmt.Sprintf("  ↓ %d more below", len(options)-end)) + "\n"
		}

		if p.Error != "" {
			s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render("Error: "+p.Error))
		}
		s += "\n" + tui.HintBar([2]string{"↑/↓", "navigate"}, [2]string{"Enter", "select"}, [2]string{"Esc", "cancel"}) + "\n"
		return s
	}

	rows := m.Rows(p.Cfg, p.Versions.StabilizerDetected)
	total := len(rows)

	rowLabel := func(r SettingsRow) string {
		switch {
		case r.IsNetworkToggle:
			return NetworkSetupLabel(m.ShowNetwork)
		case r.IsToggle:
			return AdvancedSettingsLabel(m.ShowAdvanced)
		case r.IsStabilizerAction:
			// This field is nested (see Rows), so it has the same indent as
			// the other advanced fields.
			return "  Adopt to ruddervirt.com"
		case r.StabilizerDef != nil && r.Nested:
			return "  " + r.StabilizerDef.Key
		case r.StabilizerDef != nil:
			return r.StabilizerDef.Key
		case r.Nested:
			return "  " + r.Field.Label
		default:
			return r.Field.Label
		}
	}
	cfg := p.Cfg
	rowValue := func(r SettingsRow) string {
		if r.IsNetworkToggle || r.IsToggle || r.IsStabilizerAction {
			return ""
		}
		if r.StabilizerDef != nil {
			if p.StabilizerSettingsState == nil {
				return "loading..."
			}
			return p.StabilizerValue(*r.StabilizerDef, p.StabilizerSettingsState)
		}
		if r.Field.Locked != nil {
			if locked, reason := r.Field.Locked(&cfg, p.Versions); locked {
				return reason
			}
		}
		return r.Field.Get(&cfg)
	}

	labelWidth := len("Setting")
	valueWidth := len("Value")
	for _, r := range rows {
		if l := runewidth.StringWidth(rowLabel(r)); l > labelWidth {
			labelWidth = l
		}
		if l := runewidth.StringWidth(rowValue(r)); l > valueWidth {
			valueWidth = l
		}
	}

	termWidth := p.TermWidth
	if termWidth <= 0 {
		termWidth = 80
	}
	const tableOverhead = 11 // "│" + cursor(3) + "│ " + " │ " + " │"
	for labelWidth+valueWidth+tableOverhead > termWidth && valueWidth > 12 {
		valueWidth--
	}
	for labelWidth+valueWidth+tableOverhead > termWidth && labelWidth > 20 {
		labelWidth--
	}
	tableWidth := labelWidth + valueWidth + tableOverhead

	topBorder := "╭───┬" + strings.Repeat("─", labelWidth+2) + "┬" + strings.Repeat("─", valueWidth+2) + "╮"
	sepBorder := "├───┼" + strings.Repeat("─", labelWidth+2) + "┼" + strings.Repeat("─", valueWidth+2) + "┤"
	bottomBorder := "╰───┴" + strings.Repeat("─", labelWidth+2) + "┴" + strings.Repeat("─", valueWidth+2) + "╯"

	s := "\n" + tui.TitleStyle.Render("Settings") + "\n\n"

	visible := p.VisibleRows
	start := m.Scroll
	end := start + visible
	if end > total {
		end = total
	}
	if start > end {
		start = end
	}
	if start > 0 {
		s += tui.HelpStyle.Render(fmt.Sprintf("  ↑ %d more above", start)) + "\n"
	}

	s += tui.ColorBorders(topBorder) + "\n"
	s += tui.ColorBorders(fmt.Sprintf("│   │ %s │ %s │", fitCell("Setting", labelWidth), fitCell("Value", valueWidth))) + "\n"
	s += tui.ColorBorders(sepBorder) + "\n"
	for i := start; i < end; i++ {
		selected := i == m.Cursor
		r := rows[i]
		label := fitCell(rowLabel(r), labelWidth)
		value := fitCell(rowValue(r), valueWidth)
		if selected {
			label = tui.SelectedStyle.Render(label)
			value = tui.SelectedStyle.Render(value)
		} else if r.IsNetworkToggle || r.IsToggle {
			label = tui.ColorToggleArrow(label)
		}
		s += fmt.Sprintf("%s%s%s %s %s %s %s\n", tui.ColorBorders("│"), tui.CursorArrow(selected), tui.ColorBorders("│"), label, tui.ColorBorders("│"), value, tui.ColorBorders("│"))
	}
	s += tui.ColorBorders(bottomBorder) + "\n"

	if end < total {
		s += tui.HelpStyle.Render(fmt.Sprintf("  ↓ %d more below", total-end)) + "\n"
	}

	// Apply is a fixed action bar below the table, not a table row. It is
	// always visible at the bottom of the page, at any scroll position. One
	// cursor position after the last real row selects it.
	s += tui.RenderApplyBar(tableWidth, "Apply (install / re-apply)", m.Cursor == total)

	if m.Editing {
		editRow := rows[m.Cursor]
		if editRow.StabilizerDef != nil {
			def := editRow.StabilizerDef
			hint := ""
			if def.HasUnlimited() {
				hint = " (or \"unlimited\")"
			}
			s += "\n" + tui.WrapHelp(def.Summary, p.TermWidth) + "\n"
			if def.Detail != "" && def.Detail != def.Summary {
				s += tui.WrapHelp(def.Detail, p.TermWidth) + "\n"
			}
			s += fmt.Sprintf("\nEnter the value provided by ruddervirt for %s%s:\n  %s\n", def.Key, hint, m.Input.View())
		} else {
			s += fmt.Sprintf("\nEditing %s:\n  %s\n", editRow.Field.Label, m.Input.View())
		}
		if p.Error != "" {
			s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render("Error: "+p.Error))
		}
		s += "\n" + tui.HintBar([2]string{"Enter", "save"}, [2]string{"Esc", "cancel"}) + "\n"
	} else {
		if p.Saving {
			s += "\n" + tui.HelpStyle.Render("Saving...") + "\n"
		} else if p.Error != "" {
			s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render("Error saving: "+p.Error))
		}
		s += "\n" + tui.HintBar([2]string{"↑/↓", "navigate"}, [2]string{"Enter", "edit / choose / apply"}, [2]string{"Esc", "back"}) + "\n"
	}
	return s
}

// clampScroll changes scroll so that cursor stays in the visible window.
// view.go in package main has an identical copy for the scroll of other
// screens. The two copies are not yet one shared function.
func clampScroll(scroll, cursor, visible int) int {
	if cursor < scroll {
		scroll = cursor
	}
	if cursor >= scroll+visible {
		scroll = cursor - visible + 1
	}
	if scroll < 0 {
		scroll = 0
	}
	return scroll
}

// fitCell cuts s and adds an ellipsis if s is longer than width. If not, it
// adds spaces until s is exactly width long. Thus the columns of the
// Settings table stay aligned for any content length.
func fitCell(s string, width int) string {
	w := runewidth.StringWidth(s)
	if w > width {
		return runewidth.Truncate(s, width, "…")
	}
	return s + strings.Repeat(" ", width-w)
}
