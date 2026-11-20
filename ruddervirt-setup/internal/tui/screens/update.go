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

// UpdateModel is the update-versions wizard's sub-model
// (screenUpdateVersions, screenUpdateChecking, screenUpdateConfirm,
// screenUpdate) - the "update" menu's landing page (a ruddervirt-setup row
// plus the component-version fields moved out of Settings,
// config.SettingField.UpdateScreen) through to the self-update pipeline
// itself (internal/selfupdate). The second screen group to wire in
// internal/tui/pipeline's generic step-runner: Pipeline backs screenUpdate
// exactly the way InstallModel.Pipeline backs screenInstall, for
// selfupdate.UpdateSteps instead of installSteps.
//
// The guarded Aileron-version special-casing (routing screenUpdateVersions'
// "Aileron version" row into the stabilizer-version-confirm flow once a
// stabilizer HelmChart is detected - see
// TestAileronVersionOnceStabilizerDetected) stays in app.go: it dispatches
// into screens this group doesn't own (screenStabilizerVersionConfirm/
// Apply), so it's cross-group routing. Same reason settingsSaving/
// settingsError (shared with Settings) and the version/stabilizer caches
// (also read by MenuModel's "available upgrade" icons) stay on the root
// Model, threaded through UpdateViewParams instead of duplicated here.
type UpdateModel struct {
	// Cursor/Scroll/Picking/PickCursor/PickScroll/PickOptions back
	// screenUpdateVersions' table/picker - same shape as SettingsModel, for
	// UpdateRows() instead of SettingsModel.Rows(). Unlike Settings, every
	// UpdateScreen field is picker-only, so there's no Editing/Input field.
	Cursor      int
	Scroll      int
	Picking     bool
	PickCursor  int
	PickScroll  int
	PickOptions []string

	// ApplyFrom is the row Cursor was on when ↓ moved it onto Apply
	// upgrades, so ↑ from Apply returns to the same column instead of
	// always landing in one of them (see Down/Up and UpdateColumns).
	ApplyFrom int

	// Checking/CheckErr/LatestVersion/BinaryURL/ChecksumHex/AlreadyLatest
	// back screenUpdateChecking's brief background check (checkForUpdateCmd,
	// update.go). CheckErr is write-only - never read back, since app.go's
	// updateCheckMsg handler routes an error to screenResult instead -
	// preserved as-is rather than "fixed" here.
	Checking      bool
	CheckErr      string
	LatestVersion string
	BinaryURL     string
	ChecksumHex   string
	AlreadyLatest bool

	// ConfirmInput/ConfirmError back screenUpdateConfirm's yes/no prompt.
	ConfirmInput textinput.Model
	ConfirmError string

	// Pipeline runs selfupdate.UpdateSteps for screenUpdate itself (see
	// struct doc). Installed mirrors InstallModel/OSUpdateModel's own
	// pipeline-completion flag: main.go's boot loop reads it (once
	// Pipeline.Done) to decide whether to re-exec into the freshly-installed
	// binary, since finishing this pipeline replaces the running binary
	// itself (unlike OSUpdateModel).
	Pipeline  pipeline.Model
	Installed bool
}

// UpdateRow is one row of screenUpdateVersions' landing table: either the
// ruddervirt-setup row (delegates into checkForUpdateCmd/
// screenUpdateChecking), the operating-system row (delegates straight into
// osupdate.OSUpdateSteps via OSUpdateModel, no separate check/confirm
// step), or one of the component version fields moved out of Settings
// (config.SettingField.UpdateScreen).
type UpdateRow struct {
	IsSelfUpdate bool
	IsOSUpdate   bool
	Field        config.SettingField
}

// ClusterScoped reports whether r upgrades one cluster-wide object (applied
// once, from any node) rather than this machine's own state - i.e. whether
// its key is in config.ClusterScopedVersionFields. ruddervirt-setup, the OS
// and k3s (a per-node binary, see ClusterScopedVersionFields' doc) are all
// local. This is the split a remote upgrade path keys off: only cluster
// rows make sense to drive against a cluster from somewhere else.
func (r UpdateRow) ClusterScoped() bool {
	if r.IsSelfUpdate || r.IsOSUpdate {
		return false
	}
	return slices.Contains(config.ClusterScopedVersionFields, r.Field.Key)
}

// UpdateSection names the group an UpdateRow renders under on
// screenUpdateVersions.
func (r UpdateRow) UpdateSection() string {
	if r.ClusterScoped() {
		return UpdateSectionCluster
	}
	return UpdateSectionLocal
}

// Section headings for screenUpdateVersions' two row groups.
const (
	UpdateSectionLocal   = "This machine"
	UpdateSectionCluster = "Cluster"
)

// UpdateSectionChromeLines is how many extra lines ViewVersions' section
// layout adds over a single table: the one heading line above the two
// side-by-side columns. Callers shrink VisibleRows by it to keep the scroll
// window on screen.
const UpdateSectionChromeLines = 1

// UpdateRows lists screenUpdateVersions' rows: every local (this-machine)
// row first - ruddervirt-setup, the operating system, then the local
// config.SettingFields tagged UpdateScreen - followed by every
// cluster-scoped row (see UpdateRow.ClusterScoped), each group in
// config.SettingFields' order. Grouping here (not just in the view) keeps
// each section contiguous (UpdateColumns splits it into the two columns). Apply isn't one
// of these rows - same fixed-footer treatment as SettingsModel.Rows' Apply,
// one cursor position past the last row here (see ScrollCursor).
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
// config.SettingField row: the field's lock reason if it's locked, otherwise
// the version currently in effect (config.EffectiveVersion - the newer of
// this node's configured value and what the live cluster runs).
//
// The two non-SettingField rows (ruddervirt-setup, OS) and the
// stabilizer-managed Aileron row are handled by ViewVersions' own rowValue
// before it reaches here, since each has its own source of truth.
func UpdateRowCurrentValue(r UpdateRow, p UpdateViewParams) string {
	if r.Field.Locked != nil {
		if locked, reason := r.Field.Locked(&p.Cfg, p.Versions); locked {
			return reason
		}
	}
	return config.EffectiveVersion(r.Field, &p.Cfg, p.Versions)
}

// UpdateRowHasUpgrade reports whether r has something newer than what's
// currently configured/running, given the same cross-group state
// ViewVersions renders from (p). Generalized across every
// config.SettingField row via its own options func (already filtered to "no
// downgrades from current", so "any option isn't the current value" means
// "an upgrade exists") rather than duplicating each component's version
// comparator. The two non-SettingField rows (ruddervirt-setup, OS) and the
// stabilizer-managed Aileron case (options come from
// stabilizer.StabilizerVersionPickerOptions instead) are special-cased.
// Exported so the home screen's menu can flag the "update" row without
// duplicating this logic (see AnyUpdateAvailable, MenuModel.ViewHome).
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
	// config.EffectiveVersion, not Field.Get: on a cluster-scoped field the
	// configured value can be older than what the cluster runs (a joining
	// node's image defaults, or any node other than the one an upgrade was
	// performed from), and comparing against it would flag a stale "upgrade
	// available" for a version already installed - or worse, one older than
	// installed. Same value the row renders, see UpdateRowCurrentValue.
	current := config.EffectiveVersion(r.Field, &p.Cfg, versions)
	for _, o := range r.Field.Options(&p.Cfg, versions) {
		if o != current {
			return true
		}
	}
	return false
}

// AnyUpdateAvailable reports whether any screenUpdateVersions row
// (ruddervirt-setup, OS, or a component) has an upgrade available, for the
// home screen's "update" menu row (see MenuModel.ViewHome).
func AnyUpdateAvailable(p UpdateViewParams) bool {
	for _, r := range UpdateRows() {
		if UpdateRowHasUpgrade(r, p) {
			return true
		}
	}
	return false
}

// UpdateColumns splits UpdateRows' indices into screenUpdateVersions' two
// side-by-side columns: this machine on the left, the cluster on the right.
// Cursor stays a flat index into UpdateRows (so app.go's Enter handling and
// the Apply position, len(UpdateRows()), are unchanged); these are just the
// two views of it navigation and rendering work in.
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

// cursorColumn returns the column holding row and row's offset within it.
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

// ScrollCursor is the cursor's offset within its own column, for the
// scroll window both columns share (ViewVersions shows the same offsets
// [Scroll, Scroll+visible) of each). On Apply upgrades it's the offset of
// the row ↓ came from, so landing on Apply doesn't jump the window.
func (m UpdateModel) ScrollCursor() int {
	row := m.Cursor
	if row >= len(UpdateRows()) {
		row = m.ApplyFrom
	}
	_, pos := cursorColumn(row)
	return pos
}

// Up moves the cursor (picker or table, whichever is active) up by one,
// re-clamping scroll - called directly from app.go on tea.KeyUp while
// screenUpdateVersions is current, same named-navigation-method shape as
// SettingsModel.Up. No Editing guard, unlike Settings' Up (see struct doc:
// there's no free-text edit mode here). In the table, ↑ stays within the
// cursor's column (stopping at its top row), and from Apply upgrades
// returns to the row ↓ left (ApplyFrom).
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

// Down mirrors Up - see its doc comment. ↓ past the bottom of either column
// lands on Apply upgrades (Cursor == len(UpdateRows()), see ScrollCursor),
// remembering where it came from in ApplyFrom.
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

// Left/Right move the table cursor to the other column at the same offset
// (clamped to that column's length). No-ops in the picker, on Apply
// upgrades, and when already in the target column.
func (m UpdateModel) Left(visibleRows int) UpdateModel {
	local, _ := UpdateColumns()
	return m.switchColumn(local, visibleRows)
}

// Right - see Left.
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

// ClearConfirm blanks and blurs ConfirmInput and clears ConfirmError,
// leaving every other field (notably Cursor/Scroll/Picking) untouched -
// app.go calls this when Esc cancels screenUpdateConfirm back into
// screenUpdateVersions, which must keep the operator's table position,
// unlike Reset below.
func (m UpdateModel) ClearConfirm() UpdateModel {
	m.ConfirmInput.SetValue("")
	m.ConfirmInput.Blur()
	m.ConfirmError = ""
	return m
}

// Reset clears every field back to its just-entered zero value, except
// PickOptions (always repopulated before Picking flips true again, see
// ViewVersions' picker branch) and Installed (only ever set true right
// before quitting, so there's no further screen to land back on). app.go
// calls this landing on screenUpdateVersions fresh (from the "update" menu,
// or resuming after a forced hostname declaration) and from the generic
// cross-group Esc handler that abandons any flow back to screenMenu.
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

// Update forwards key presses to ConfirmInput. The yes/no submit logic
// (launching Pipeline via pipeline.New, which needs
// selfupdate.UpdateSteps/config.Config) and confirm/cancel Esc handling
// stay in app.go, called directly against this struct's fields - same
// convention as InstallModel.
func (m UpdateModel) Update(msg tea.Msg) (UpdateModel, tea.Cmd) {
	var cmd tea.Cmd
	m.ConfirmInput, cmd = m.ConfirmInput.Update(msg)
	return m, cmd
}

// ViewChecking renders screenUpdateChecking. Holds no state of its own
// (checking for an update is a brief background step, same as
// InstallModel.ViewPlanning); kept as a method so every screen in this
// group renders from the same place.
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

// ViewRunning renders screenUpdate - the running self-update pipeline
// itself - via pipeline.Model.View. Unlike
// InstallModel.ViewInstall/OSUpdateModel.View, the done copy carries no
// "Press Esc..." hint: a successful self-update quits the process
// immediately (see app.go's stepDoneMsg handling) rather than waiting for
// the operator to press Esc.
func (m UpdateModel) ViewRunning(visibleLines int) string {
	return m.Pipeline.View(
		"Updating ruddervirt-setup...",
		tui.SuccessStyle.Render("Update complete. Restarting into the new version..."),
		tui.ErrorStyle.Render("Update failed.")+" "+tui.HelpStyle.Render("Press Esc to return to menu."),
		visibleLines,
	)
}

// UpdateViewParams bundles the cross-group state ViewVersions needs beyond
// m itself - cfg, the version/stabilizer caches, the two
// non-config.SettingField rows' "available" flags, and the shared
// saving/error feedback text (also written by the Settings screen) - so
// they stay on the root Model rather than being duplicated onto this
// struct, same convention as SettingsViewParams.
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

// ViewVersions renders screenUpdateVersions - both the picker overlay and
// the main table view.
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

	// updateRowIconPrefix is a fixed-width (2 column) plain-text prefix
	// baked into the label BEFORE fitCell/width computation, so alignment
	// never shifts depending on which rows have an upgrade; color is
	// applied after, same "style only after fitCell" rule as
	// tui.ColorToggleArrow in SettingsModel.View.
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
				return v
			}
			return "-"
		}
		if r.Field.Key == "versions.aileron" && versions.StabilizerDetected {
			// Once stabilizer manages it, shows the installed chart version
			// (CHART_VERSION) as the primary value, with what the HelmChart
			// resource asks for appended only when a rollout is pending or
			// failed - same applied-vs-declared convention as
			// stabilizerSettingRowDisplay (stabilizer_settings_tui.go).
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

	// Natural column widths per side, then shrink to fit the terminal:
	// always the wider side first, Version before Component, down to a
	// floor that keeps labels legible (fitCell truncates with "…").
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
			// The wider side is at its floor; try the other one before
			// giving up and letting the line wrap.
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

	// One shared scroll window: offsets [start, end) of each column.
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

		// The shared offset, but never scrolled past this column's own
		// end: the shorter column keeps a full window of its rows instead of
		// emptying out while the longer one scrolls.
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
		// Per-column scroll hints, since the two columns differ in length.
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

	// Apply upgrades: same fixed-footer treatment as SettingsModel.View's
	// Apply, spanning both columns - pushes whatever versions are picked
	// above (either side) through the same install pipeline.
	s += tui.RenderApplyBar(totalWidth, "Apply upgrades", m.Cursor == total)

	if p.Saving {
		s += "\n" + tui.HelpStyle.Render("Saving...") + "\n"
	} else if p.Error != "" {
		s += fmt.Sprintf("\n%s\n", tui.ErrorStyle.Render("Error: "+p.Error))
	}
	s += "\n" + tui.HintBar([2]string{"↑/↓", "navigate"}, [2]string{"←/→", "switch side"}, [2]string{"Enter", "check / choose / apply"}, [2]string{"Esc", "back"}) + "\n"
	return s
}
