// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"fmt"
	"slices"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/mattn/go-runewidth"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/osupdate"
	"ruddervirt-setup/internal/stabilizer"
	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/tui"
	"ruddervirt-setup/internal/tui/pipeline"
	versionspkg "ruddervirt-setup/internal/versions"
)

// UpdateModel is the sub-model of the update-versions wizard
// (screenUpdateVersions, screenUpdateChecking, screenUpdateConfirm,
// screenUpdate). It goes from the first page of the "update" menu to the
// self-update pipeline (internal/selfupdate). The first page has a
// ruddervirt-setup row and the component-version fields that are not in
// Settings (config.SettingField.UpdateScreen). Pipeline runs screenUpdate in
// the same way that InstallModel.Pipeline runs screenInstall, but for
// selfupdate.UpdateSteps and not installSteps.
//
// The special case for the Aileron version stays in app.go. After a
// stabilizer HelmChart is detected, it sends the "Aileron version" row of
// screenUpdateVersions to the stabilizer version confirm flow (see
// TestAileronVersionOnceStabilizerDetected). It goes to screens that this
// group does not own (screenStabilizerVersionConfirm and
// screenStabilizerVersionApply), so it is routing between groups. For the
// same reason, settingsSaving and settingsError (shared with Settings) and
// the version and stabilizer caches (which the "available upgrade" icons of
// MenuModel also read) stay on the root Model. View gets them through
// UpdateViewParams, and they are not copied here.
type UpdateModel struct {
	// Cursor, Scroll, Picking, PickCursor, PickScroll, and PickOptions are
	// for the table and the picker of screenUpdateVersions. They have the
	// same shape as in SettingsModel, but for UpdateRows() and not
	// SettingsModel.Rows(). Each UpdateScreen field uses only a picker, so
	// there is no Editing or Input field, unlike Settings.
	Cursor      int
	Scroll      int
	Picking     bool
	PickCursor  int
	PickScroll  int
	PickOptions []string

	// ApplyFrom is the row that Cursor was on when ↓ moved it to Apply
	// upgrades. Thus ↑ from Apply goes back to the same column and does not
	// always go to one of the two columns (see Down, Up, and UpdateColumns).
	ApplyFrom int

	// Checking, CheckErr, LatestVersion, BinaryURL, ChecksumHex, and
	// AlreadyLatest are for the short background check of
	// screenUpdateChecking (checkForUpdateCmd in update.go). The code writes
	// CheckErr but never reads it, because the updateCheckMsg handler in
	// app.go sends an error to screenResult. The field stays as it is, and
	// this comment does not change the code.
	Checking      bool
	CheckErr      string
	LatestVersion string
	BinaryURL     string
	ChecksumHex   string
	AlreadyLatest bool

	// ConfirmInput and ConfirmError are for the yes or no prompt of
	// screenUpdateConfirm.
	ConfirmInput textinput.Model
	ConfirmError string

	// Pipeline runs selfupdate.UpdateSteps for screenUpdate (see the struct
	// doc). Installed is the pipeline-done flag, like in InstallModel and
	// OSUpdateModel. The boot loop in main.go reads it (after Pipeline.Done)
	// to decide whether to run exec on the new binary. This pipeline
	// replaces the running binary, which OSUpdateModel does not do.
	Pipeline  pipeline.Model
	Installed bool
}

// UpdateRow is one row of the table of screenUpdateVersions. It is one of
// these:
//
//   - The ruddervirt-setup row, which opens checkForUpdateCmd and
//     screenUpdateChecking.
//   - The operating-system row, which goes directly to
//     osupdate.OSUpdateSteps through OSUpdateModel, with no check or
//     confirm step.
//   - One of the component version fields that are not in Settings
//     (config.SettingField.UpdateScreen).
type UpdateRow struct {
	IsSelfUpdate bool
	IsOSUpdate   bool
	Field        config.SettingField
}

// ClusterScoped reports whether r upgrades one object for the full cluster
// (applied one time, from any node), and not the state of this machine. That
// is, whether its key is in config.ClusterScopedVersionFields.
// ruddervirt-setup, the OS, and k3s (a binary on each node, see the doc of
// ClusterScopedVersionFields) are all local. A remote upgrade path uses this
// split: only cluster rows make sense to upgrade on a cluster from another
// place.
func (r UpdateRow) ClusterScoped() bool {
	if r.IsSelfUpdate || r.IsOSUpdate {
		return false
	}
	return slices.Contains(config.ClusterScopedVersionFields, r.Field.Key)
}

// UpdateSection names the group that an UpdateRow shows under on
// screenUpdateVersions.
func (r UpdateRow) UpdateSection() string {
	if r.ClusterScoped() {
		return UpdateSectionCluster
	}
	return UpdateSectionLocal
}

// Section headings for the two row groups of screenUpdateVersions.
const (
	UpdateSectionLocal   = "This machine"
	UpdateSectionCluster = "Cluster"
)

// UpdateSectionChromeLines is the number of extra lines that the section
// layout of ViewVersions adds to a single table: the one heading line above
// the two columns. Callers subtract it from VisibleRows, so the scroll
// window stays on the screen.
const UpdateSectionChromeLines = 1

// UpdateRows lists the rows of screenUpdateVersions. First come all local
// rows (this machine): ruddervirt-setup, the operating system, and then the
// local config.SettingFields with UpdateScreen. Then come all cluster-scoped
// rows (see UpdateRow.ClusterScoped). Each group is in the order of
// config.SettingFields. The grouping is here and not only in the view, so
// each section is one continuous block (UpdateColumns splits it into the two
// columns).
//
// Apply is not one of these rows. It is a fixed footer like the Apply of
// SettingsModel.Rows, one cursor position after the last row here (see
// ScrollCursor).
func UpdateRows() []UpdateRow {
	local := []UpdateRow{{IsSelfUpdate: true}, {IsOSUpdate: true}}
	var cluster []UpdateRow
	for _, f := range config.SettingFields {
		if !f.UpdateScreen {
			continue
		}
		r := UpdateRow{Field: f}
		if r.ClusterScoped() {
			cluster = append(cluster, r)
		} else {
			local = append(local, r)
		}
	}
	return append(local, cluster...)
}

// UpdateRowCurrentValue renders the "Version" column for a
// config.SettingField row. If the field is locked, it shows the lock reason.
// If not, it shows the version in effect now (config.EffectiveVersion). For
// a component that stabilizer also upgrades, that is the live HelmChart
// spec.version. For Aileron, it is the newer of the configured value of this
// node and the version that the live cluster runs.
//
// The two rows that are not a SettingField (ruddervirt-setup and OS) and the
// Aileron row that stabilizer manages each have their own source of truth.
// The rowValue function of ViewVersions handles them before they get here.
func UpdateRowCurrentValue(r UpdateRow, p UpdateViewParams) string {
	if r.Field.Locked != nil {
		if locked, reason := r.Field.Locked(&p.Cfg, p.Versions); locked {
			return reason
		}
	}
	current := config.EffectiveVersion(r.Field, &p.Cfg, p.Versions)
	// A component version that the operator selected and did not apply yet.
	// The live spec.version stays the current value until Apply patches it.
	if pending, ok := config.PendingComponentVersion(r.Field, &p.Cfg, p.Versions); ok {
		return fmt.Sprintf("%s (Apply -> %s)", current, pending)
	}
	return current
}

// UpdateRowHasUpgrade reports whether r has a version newer than the
// configured or running version. It uses the same state from other groups
// that ViewVersions renders from (p).
//
// It works for each config.SettingField row through the options function of
// that row. That list already has no downgrades from the current version.
// Thus "an option is not the current value" means "an upgrade exists", and
// the function does not need the version comparison of each component. The
// two rows that are not a SettingField (ruddervirt-setup and OS) and the
// Aileron case with stabilizer (whose options come from
// stabilizer.StabilizerVersionPickerOptions) are special cases. It is
// exported, so the home screen menu can mark the "update" row without a copy
// of this logic (see AnyUpdateAvailable and MenuModel.ViewHome).
func UpdateRowHasUpgrade(r UpdateRow, p UpdateViewParams) bool {
	versions := p.Versions
	if r.IsSelfUpdate {
		return p.SelfUpdateAvailable
	}
	if r.IsOSUpdate {
		return p.OSUpdateAvailable
	}
	if r.Field.Key == "versions.aileron" && versions.StabilizerDetected {
		if p.StabilizerSettingsState == nil {
			return false
		}
		for _, o := range stabilizer.StabilizerVersionPickerOptions(versions.Aileron, p.StabilizerSettingsState.DeclaredVersion) {
			if strings.TrimPrefix(o, "v") != p.StabilizerSettingsState.DeclaredVersion {
				return true
			}
		}
		return false
	}
	if r.Field.Locked != nil {
		if locked, _ := r.Field.Locked(&p.Cfg, versions); locked {
			return false
		}
	}
	if r.Field.Options == nil {
		return false
	}
	// Use config.EffectiveVersion, not Field.Get. On a cluster-scoped field,
	// the configured value can be older than the version that the cluster
	// runs. This occurs on a joining node with the defaults of its image,
	// and on each node other than the one that did an upgrade. A comparison
	// with that value shows a false "upgrade available" for a version that
	// is already installed, or for a version older than the installed one.
	// UpdateRowCurrentValue shows the same value.
	current := config.EffectiveVersion(r.Field, &p.Cfg, versions)
	for _, o := range r.Field.Options(&p.Cfg, versions) {
		if o != current {
			return true
		}
	}
	return false
}

// AnyUpdateAvailable reports whether a row of screenUpdateVersions
// (ruddervirt-setup, OS, or a component) has an upgrade available. The
// "update" menu row of the home screen uses it (see MenuModel.ViewHome).
func AnyUpdateAvailable(p UpdateViewParams) bool {
	for _, r := range UpdateRows() {
		if UpdateRowHasUpgrade(r, p) {
			return true
		}
	}
	return false
}

// UpdateColumns splits the indices of UpdateRows into the two columns of
// screenUpdateVersions: this machine on the left, and the cluster on the
// right. Cursor stays one flat index into UpdateRows, so the Enter handling
// of app.go and the Apply position, len(UpdateRows()), do not change. The
// columns are only the two views of that index that navigation and rendering
// use.
func UpdateColumns() (local, cluster []int) {
	for i, r := range UpdateRows() {
		if r.ClusterScoped() {
			cluster = append(cluster, i)
		} else {
			local = append(local, i)
		}
	}
	return local, cluster
}

// cursorColumn returns the column that holds row, and the position of row in
// that column.
func cursorColumn(row int) (col []int, pos int) {
	local, cluster := UpdateColumns()
	for _, c := range [][]int{local, cluster} {
		for i, idx := range c {
			if idx == row {
				return c, i
			}
		}
	}
	return local, 0
}

// ScrollCursor is the position of the cursor in its own column, for the
// scroll window that both columns share. ViewVersions shows the same
// positions [Scroll, Scroll+visible) of each column. On Apply upgrades, it
// is the position of the row that ↓ came from, so the window does not jump
// when the cursor goes to Apply.
func (m UpdateModel) ScrollCursor() int {
	row := m.Cursor
	if row >= len(UpdateRows()) {
		row = m.ApplyFrom
	}
	_, pos := cursorColumn(row)
	return pos
}

// Up moves the cursor of the picker or the table, whichever is active, up by
// one, and limits the scroll again. app.go calls it directly on tea.KeyUp
// while screenUpdateVersions is the current screen, like SettingsModel.Up.
// It has no Editing check, unlike the Up of Settings, because there is no
// free-text edit mode here (see the struct doc). In the table, ↑ stays in
// the column of the cursor and stops at its top row. From Apply upgrades, it
// goes back to the row that ↓ left (ApplyFrom).
func (m UpdateModel) Up(visibleRows int) UpdateModel {
	if m.Picking {
		if m.PickCursor > 0 {
			m.PickCursor--
		}
		m.PickScroll = clampScroll(m.PickScroll, m.PickCursor, visibleRows)
		return m
	}
	if m.Cursor >= len(UpdateRows()) {
		m.Cursor = m.ApplyFrom
	} else if col, pos := cursorColumn(m.Cursor); pos > 0 {
		m.Cursor = col[pos-1]
	}
	m.Scroll = clampScroll(m.Scroll, m.ScrollCursor(), visibleRows)
	return m
}

// Down is the opposite of Up. See its doc comment. ↓ past the bottom of
// either column goes to Apply upgrades (Cursor == len(UpdateRows()), see
// ScrollCursor) and records the start row in ApplyFrom.
func (m UpdateModel) Down(visibleRows int) UpdateModel {
	if m.Picking {
		if m.PickCursor < len(m.PickOptions)-1 {
			m.PickCursor++
		}
		m.PickScroll = clampScroll(m.PickScroll, m.PickCursor, visibleRows)
		return m
	}
	if m.Cursor < len(UpdateRows()) {
		if col, pos := cursorColumn(m.Cursor); pos < len(col)-1 {
			m.Cursor = col[pos+1]
		} else {
			m.ApplyFrom = m.Cursor
			m.Cursor = len(UpdateRows())
		}
	}
	m.Scroll = clampScroll(m.Scroll, m.ScrollCursor(), visibleRows)
	return m
}

// Left and Right move the table cursor to the other column at the same
// position, limited to the length of that column. They do nothing in the
// picker, on Apply upgrades, or when the cursor is already in the target
// column.
func (m UpdateModel) Left(visibleRows int) UpdateModel {
	local, _ := UpdateColumns()
	return m.switchColumn(local, visibleRows)
}

// Right: see Left.
func (m UpdateModel) Right(visibleRows int) UpdateModel {
	_, cluster := UpdateColumns()
	return m.switchColumn(cluster, visibleRows)
}

func (m UpdateModel) switchColumn(target []int, visibleRows int) UpdateModel {
	if m.Picking || m.Cursor >= len(UpdateRows()) || len(target) == 0 {
		return m
	}
	_, pos := cursorColumn(m.Cursor)
	if pos > len(target)-1 {
		pos = len(target) - 1
	}
	m.Cursor = target[pos]
	m.Scroll = clampScroll(m.Scroll, m.ScrollCursor(), visibleRows)
	return m
}

// ClearConfirm empties ConfirmInput, removes its focus, and clears
// ConfirmError. It does not change any other field, for example Cursor,
// Scroll, or Picking. app.go calls it when Esc cancels screenUpdateConfirm
// back to screenUpdateVersions, which must keep the table position of the
// operator. Reset below is different.
func (m UpdateModel) ClearConfirm() UpdateModel {
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	m.ConfirmError = ""
	return m
}

// Reset sets each field back to its zero start value, except PickOptions and
// Installed. PickOptions is always filled again before Picking becomes true
// (see the picker branch of ViewVersions). Installed is set to true only
// immediately before the process quits, so there is no next screen.
//
// app.go calls it when screenUpdateVersions opens new, from the "update"
// menu or after a forced hostname change. The general Esc handler, which
// leaves any flow and goes back to screenMenu, also calls it.
func (m UpdateModel) Reset() UpdateModel {
	m.Cursor = 0
	m.Scroll = 0
	m.ApplyFrom = 0
	m.Picking = false
	m.PickCursor = 0
	m.PickScroll = 0
	m.Checking = false
	m.CheckErr = ""
	m.LatestVersion = ""
	m.BinaryURL = ""
	m.ChecksumHex = ""
	m.AlreadyLatest = false
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	m.ConfirmError = ""
	m.Pipeline = pipeline.Model{}
	return m
}

// Update sends key presses to ConfirmInput. The yes or no submit logic stays
// in app.go, because it starts Pipeline with pipeline.New, which needs
// selfupdate.UpdateSteps and config.Config. The Esc handling for confirm and
// cancel also stays in app.go. app.go uses the fields of this struct
// directly, like for InstallModel.
func (m UpdateModel) Update(msg tea.Msg) (UpdateModel, tea.Cmd) {
	var cmd tea.Cmd
	m.ConfirmInput, cmd = m.ConfirmInput.Update(msg)
	return m, cmd
}

// ViewChecking renders screenUpdateChecking. It has no state, because the
// update check is a short background step, like InstallModel.ViewPlanning.
// It is a method so that all screens in this group render from the same
// place.
func (m UpdateModel) ViewChecking() string {
	return "\n" + tui.HelpStyle.Render("Checking for updates...") + "\n"
}

// ViewConfirm renders screenUpdateConfirm.
func (m UpdateModel) ViewConfirm() string {
	s := "\n" + tui.TitleStyle.Render("Update ruddervirt-setup") + "\n\n"
	s += fmt.Sprintf("Current version: %s\nLatest version:  %s\n", versionspkg.Version, m.LatestVersion)
	s += "\nThe update downloads the new binary and makes sure that its SHA256\n"
	s += "checksum is correct. Then it replaces /usr/local/bin/ruddervirt-setup\n"
	s += "and starts the menu again on the new version.\n"
	s += fmt.Sprintf("\n%s\n  %s\n", tui.HelpStyle.Render("Type \"yes\" to proceed, or Esc to cancel:"), m.ConfirmInput.View())
	if m.ConfirmError != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render(m.ConfirmError))
	}
	return s
}

// ViewRunning renders screenUpdate, the running self-update pipeline, with
// pipeline.Model.View. Unlike InstallModel.ViewInstall and
// OSUpdateModel.View, the done text has no "Press Esc..." hint. A successful
// self-update quits the process immediately (see the stepDoneMsg handling in
// app.go), and does not wait for Esc.
func (m UpdateModel) ViewRunning(visibleLines int) string {
	return m.Pipeline.View(
		"Updating ruddervirt-setup...",
		tui.SuccessStyle.Render("Update complete. Restarting into the new version..."),
		tui.ErrorStyle.Render("Update failed.")+" "+tui.HelpStyle.Render("Press Esc to return to menu."),
		visibleLines,
	)
}

// UpdateViewParams holds the state from other groups that ViewVersions
// needs, in addition to m: cfg, the version and stabilizer caches, the
// "available" flags of the two rows that are not a config.SettingField, and
// the shared saving and error text (which the Settings screen also writes).
// Thus these values stay on the root Model and are not copied onto this
// struct, like SettingsViewParams.
type UpdateViewParams struct {
	Cfg                     config.Config
	Versions                config.VersionCache
	StabilizerSettingsState *settings.StabilizerSettingsState
	SelfUpdateAvailable     bool
	OSUpdateAvailable       bool
	Error                   string
	Saving                  bool
	TermWidth               int
	VisibleRows             int
}

// ViewVersions renders screenUpdateVersions: the picker overlay and the main
// table.
func (m UpdateModel) ViewVersions(p UpdateViewParams) string {
	if m.Picking {
		rows := UpdateRows()
		field := rows[m.Cursor].Field
		options := m.PickOptions

		width := runewidth.StringWidth(field.Label) + 4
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

		s := "\n" + tui.TitleStyle.Render("Update") + fmt.Sprintf("\n\nSelect %s:\n\n", field.Label)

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

	rows := UpdateRows()
	total := len(rows)
	localIdx, clusterIdx := UpdateColumns()

	versions := p.Versions
	rowHasUpgrade := func(r UpdateRow) bool { return UpdateRowHasUpgrade(r, p) }

	// updateRowIconPrefix is a plain-text prefix with a fixed width of 2
	// columns. The code adds it to the label before fitCell and the width
	// calculation. Thus the alignment does not change when some rows have an
	// upgrade and others do not. The color comes after, with the same rule
	// as tui.ColorToggleArrow in SettingsModel.View: add the style only
	// after fitCell.
	updateRowIconPrefix := func(r UpdateRow) string {
		if rowHasUpgrade(r) {
			return "↑ "
		}
		return "  "
	}

	rowLabel := func(r UpdateRow) string {
		label := ""
		switch {
		case r.IsSelfUpdate:
			label = "ruddervirt-setup"
		case r.IsOSUpdate:
			label = "OS Packages"
		default:
			label = r.Field.Label
		}
		return updateRowIconPrefix(r) + label
	}
	rowValue := func(r UpdateRow) string {
		if r.IsSelfUpdate {
			return versionspkg.Version
		}
		if r.IsOSUpdate {
			if v := osupdate.CurrentOSVersion(); v != "" {
				return "CoreOS " + v
			}
			return "-"
		}
		if r.Field.Key == "versions.aileron" && versions.StabilizerDetected {
			// When stabilizer manages it, the row shows the installed chart
			// version (CHART_VERSION) as the main value. It adds the version
			// that the HelmChart resource asks for only when a rollout is
			// pending or failed. This is the same applied and declared
			// convention as stabilizerSettingRowDisplay
			// (stabilizer_settings_tui.go).
			if p.StabilizerSettingsState == nil {
				return "loading..."
			}
			applied := p.StabilizerSettingsState.AppliedChartVersion
			declared := p.StabilizerSettingsState.DeclaredVersion
			if applied == "" {
				applied = "(unknown)"
			}
			if declared != "" && declared != applied {
				return fmt.Sprintf("%s (rollout pending -> %s)", applied, declared)
			}
			return applied
		}
		return UpdateRowCurrentValue(r, p)
	}

	// Start with the natural column widths of each side. Then make them
	// smaller to fit the terminal: the wider side first, Version before
	// Component, down to a minimum that keeps the labels readable (fitCell
	// cuts the text with "…").
	const (
		tableOverhead = 11 // "│" + cursor(3) + "│ " + " │ " + " │"
		columnGap     = 2
		minLabel      = 12
		minValue      = 8
	)
	type colWidths struct{ label, value int }
	measure := func(idxs []int) colWidths {
		w := colWidths{label: len("Component"), value: len("Version")}
		for _, i := range idxs {
			if l := runewidth.StringWidth(rowLabel(rows[i])); l > w.label {
				w.label = l
			}
			if l := runewidth.StringWidth(rowValue(rows[i])); l > w.value {
				w.value = l
			}
		}
		return w
	}
	left, right := measure(localIdx), measure(clusterIdx)
	termWidth := p.TermWidth
	if termWidth <= 0 {
		termWidth = 80
	}
	tw := func(w colWidths) int { return w.label + w.value + tableOverhead }
fit:
	for tw(left)+columnGap+tw(right) > termWidth {
		wider := &left
		if tw(right) > tw(left) {
			wider = &right
		}
		switch {
		case wider.value > minValue:
			wider.value--
		case wider.label > minLabel:
			wider.label--
		default:
			// The wider side is at its minimum. Try the other side before
			// the line wraps.
			other := &right
			if wider == &right {
				other = &left
			}
			if other.value > minValue {
				other.value--
			} else if other.label > minLabel {
				other.label--
			} else {
				break fit
			}
		}
	}
	totalWidth := tw(left) + columnGap + tw(right)

	// One shared scroll window: positions [start, end) of each column.
	longest := len(localIdx)
	if len(clusterIdx) > longest {
		longest = len(clusterIdx)
	}
	visible := p.VisibleRows
	start := m.Scroll
	if start > longest {
		start = longest
	}

	renderColumn := func(title string, idxs []int, w colWidths) string {
		top := "╭───┬" + strings.Repeat("─", w.label+2) + "┬" + strings.Repeat("─", w.value+2) + "╮"
		sep := "├───┼" + strings.Repeat("─", w.label+2) + "┼" + strings.Repeat("─", w.value+2) + "┤"
		bottom := "╰───┴" + strings.Repeat("─", w.label+2) + "┴" + strings.Repeat("─", w.value+2) + "╯"

		// Use the shared position, but never scroll past the end of this
		// column. Thus the shorter column keeps a full window of its rows
		// and does not become empty while the longer column scrolls.
		colStart := start
		if maxStart := len(idxs) - visible; colStart > maxStart {
			colStart = maxStart
		}
		if colStart < 0 {
			colStart = 0
		}
		colEnd := colStart + visible
		if colEnd > len(idxs) {
			colEnd = len(idxs)
		}

		out := tui.TitleStyle.Render(title) + "\n"
		out += tui.ColorBorders(top) + "\n"
		out += tui.ColorBorders(fmt.Sprintf("│   │ %s │ %s │", fitCell("Component", w.label), fitCell("Version", w.value))) + "\n"
		out += tui.ColorBorders(sep) + "\n"
		for _, i := range idxs[colStart:colEnd] {
			selected := i == m.Cursor
			r := rows[i]
			label := fitCell(rowLabel(r), w.label)
			value := fitCell(rowValue(r), w.value)
			if selected {
				label = tui.SelectedStyle.Render(label)
				value = tui.SelectedStyle.Render(value)
			} else if rowHasUpgrade(r) {
				label = tui.ColorUpdateIcon(label)
			}
			out += fmt.Sprintf("%s%s%s %s %s %s %s\n", tui.ColorBorders("│"), tui.CursorArrow(selected), tui.ColorBorders("│"), label, tui.ColorBorders("│"), value, tui.ColorBorders("│"))
		}
		out += tui.ColorBorders(bottom)
		// Each column has its own scroll hints, because the two columns have
		// different lengths.
		if colStart > 0 {
			out += "\n" + tui.HelpStyle.Render(fmt.Sprintf("  ↑ %d more above", colStart))
		}
		if colEnd < len(idxs) {
			out += "\n" + tui.HelpStyle.Render(fmt.Sprintf("  ↓ %d more below", len(idxs)-colEnd))
		}
		return out
	}

	s := "\n" + tui.TitleStyle.Render("Update") + "\n\n"
	s += lipgloss.JoinHorizontal(lipgloss.Top,
		renderColumn(UpdateSectionLocal, localIdx, left),
		strings.Repeat(" ", columnGap),
		renderColumn(UpdateSectionCluster, clusterIdx, right),
	) + "\n"
	s += tui.HelpStyle.Render("  ↑ marks an available upgrade") + "\n"

	// Apply upgrades is a fixed footer, like the Apply of
	// SettingsModel.View, across both columns. It sends the versions that
	// are selected above (on either side) through the same install pipeline.
	s += tui.RenderApplyBar(totalWidth, "Apply upgrades", m.Cursor == total)

	if p.Saving {
		s += "\n" + tui.HelpStyle.Render("Saving...") + "\n"
	} else if p.Error != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render("Error: "+p.Error))
	}
	s += "\n" + tui.HintBar([2]string{"↑/↓", "navigate"}, [2]string{"←/→", "switch side"}, [2]string{"Enter", "check / choose / apply"}, [2]string{"Esc", "back"}) + "\n"
	return s
}
