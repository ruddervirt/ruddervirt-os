// SPDX-License-Identifier: GPL-3.0-only

package screens

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/mattn/go-runewidth"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/tui/pipeline"
	versionspkg "ruddervirt-setup/internal/versions"
)

func TestUpdateModelViewChecking(t *testing.T) {
	m := UpdateModel{}
	if out := m.ViewChecking(); !strings.Contains(out, "Checking for updates") {
		t.Errorf("ViewChecking() = %q, want it to mention checking for updates", out)
	}
}

func TestUpdateModelViewConfirm(t *testing.T) {
	m := UpdateModel{
		LatestVersion: "v9.9.9",
		ConfirmInput:  textinput.New(),
		ConfirmError:  "boom",
	}
	out := m.ViewConfirm()
	if !strings.Contains(out, versionspkg.Version) {
		t.Errorf("ViewConfirm() = %q, want the current version shown", out)
	}
	if !strings.Contains(out, "v9.9.9") {
		t.Errorf("ViewConfirm() = %q, want the latest version shown", out)
	}
	if !strings.Contains(out, "boom") {
		t.Errorf("ViewConfirm() = %q, want the confirm error shown", out)
	}
}

// TestUpdateModelPipelineWiringAdvancesToDone and StopsOnFailure are the
// same as TestInstallModelPipelineWiringAdvancesToDone and StopsOnFailure.
// See the installStep and drainPipeline helpers in install_test.go (used
// here too) for why these use test steps and not the real
// selfupdate.UpdateSteps.
func TestUpdateModelPipelineWiringAdvancesToDone(t *testing.T) {
	steps := []installsteps.Step{installStep("first", nil), installStep("second", nil)}
	cfg := config.Config{}

	pl, cmd := pipeline.New(steps, cfg)
	m := UpdateModel{ConfirmInput: textinput.New(), Pipeline: pl}

	m.Pipeline = drainPipeline(t, m.Pipeline, cmd, cfg)

	if !m.Pipeline.Done {
		t.Fatal("Pipeline.Done = false, want true after both steps succeed")
	}
	out := m.ViewRunning(10)
	if !strings.Contains(out, "Update complete.") {
		t.Errorf("ViewRunning() = %q, want the success message", out)
	}
}

func TestUpdateModelPipelineWiringStopsOnFailure(t *testing.T) {
	steps := []installsteps.Step{installStep("first", errors.New("boom"))}
	cfg := config.Config{}

	pl, cmd := pipeline.New(steps, cfg)
	m := UpdateModel{ConfirmInput: textinput.New(), Pipeline: pl}

	m.Pipeline = drainPipeline(t, m.Pipeline, cmd, cfg)

	if !m.Pipeline.Failed {
		t.Fatal("Pipeline.Failed = false, want true after a step errors")
	}
	out := m.ViewRunning(10)
	if !strings.Contains(out, "Update failed.") {
		t.Errorf("ViewRunning() = %q, want the failure message", out)
	}
	if !strings.Contains(out, "Press Esc to return to menu.") {
		t.Errorf("ViewRunning() = %q, want the return-to-menu hint on failure", out)
	}
}

func TestUpdateModelUpdateForwardsToConfirmInput(t *testing.T) {
	m := UpdateModel{ConfirmInput: textinput.New()}
	m.ConfirmInput.Focus()

	got, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("yes")})
	if got.ConfirmInput.Value() != "yes" {
		t.Fatalf("ConfirmInput.Value() = %q, want %q - typing must forward to ConfirmInput", got.ConfirmInput.Value(), "yes")
	}
}

func TestUpdateModelClearConfirmLeavesTableStateAlone(t *testing.T) {
	m := UpdateModel{
		Cursor: 2, Scroll: 1, LatestVersion: "v9.9.9",
		ConfirmInput: textinput.New(),
		ConfirmError: `Type "yes" to proceed, or Esc to cancel.`,
	}
	m.ConfirmInput.SetValue("yes")
	m.ConfirmInput.Focus()

	got := m.ClearConfirm()

	if got.ConfirmInput.Value() != "" || got.ConfirmInput.Focused() {
		t.Errorf("ConfirmInput = %q/focused=%v, want cleared and blurred", got.ConfirmInput.Value(), got.ConfirmInput.Focused())
	}
	if got.ConfirmError != "" {
		t.Errorf("ConfirmError = %q, want cleared", got.ConfirmError)
	}
	if got.Cursor != 2 || got.Scroll != 1 {
		t.Errorf("Cursor/Scroll = %d/%d, want left untouched at 2/1", got.Cursor, got.Scroll)
	}
	if got.LatestVersion != "v9.9.9" {
		t.Errorf("LatestVersion = %q, want left untouched", got.LatestVersion)
	}
}

func TestUpdateModelResetClearsEveryField(t *testing.T) {
	m := UpdateModel{
		Cursor: 2, Scroll: 1, Picking: true, PickCursor: 3, PickScroll: 1,
		PickOptions:   []string{"a", "b"},
		Checking:      true,
		CheckErr:      "boom",
		LatestVersion: "v9.9.9",
		BinaryURL:     "https://example.com/bin",
		ChecksumHex:   "deadbeef",
		AlreadyLatest: true,
		ConfirmInput:  textinput.New(),
		ConfirmError:  `Type "yes" to proceed, or Esc to cancel.`,
		Pipeline:      pipeline.Model{Done: true},
		Installed:     false,
	}
	m.ConfirmInput.SetValue("yes")
	m.ConfirmInput.Focus()

	got := m.Reset()

	if got.Cursor != 0 || got.Scroll != 0 {
		t.Errorf("Cursor/Scroll = %d/%d, want 0/0", got.Cursor, got.Scroll)
	}
	if got.Picking || got.PickCursor != 0 || got.PickScroll != 0 {
		t.Errorf("Picking/PickCursor/PickScroll = %v/%d/%d, want false/0/0", got.Picking, got.PickCursor, got.PickScroll)
	}
	if got.Checking {
		t.Error("Checking = true, want false")
	}
	if got.CheckErr != "" || got.LatestVersion != "" || got.BinaryURL != "" || got.ChecksumHex != "" {
		t.Errorf("CheckErr/LatestVersion/BinaryURL/ChecksumHex = %q/%q/%q/%q, want all cleared", got.CheckErr, got.LatestVersion, got.BinaryURL, got.ChecksumHex)
	}
	if got.AlreadyLatest {
		t.Error("AlreadyLatest = true, want false")
	}
	if got.ConfirmInput.Value() != "" || got.ConfirmInput.Focused() {
		t.Errorf("ConfirmInput = %q/focused=%v, want cleared and blurred", got.ConfirmInput.Value(), got.ConfirmInput.Focused())
	}
	if got.ConfirmError != "" {
		t.Errorf("ConfirmError = %q, want cleared", got.ConfirmError)
	}
	if got.Pipeline.Done {
		t.Error("Pipeline.Done = true, want the zero-value pipeline")
	}
}

func TestUpdateRows(t *testing.T) {
	rows := UpdateRows()
	if len(rows) != 8 { // ruddervirt-setup + OS + 6 version fields
		t.Fatalf("len(UpdateRows()) = %d, want 8", len(rows))
	}
	if !rows[0].IsSelfUpdate {
		t.Errorf("UpdateRows()[0].IsSelfUpdate = false, want true")
	}
	if !rows[1].IsOSUpdate {
		t.Errorf("UpdateRows()[1].IsOSUpdate = false, want true")
	}
	for _, r := range rows[2:] {
		if !r.Field.UpdateScreen {
			t.Errorf("UpdateRows() row %q isn't tagged UpdateScreen", r.Field.Key)
		}
	}
}

// TestUpdateRowsGroupsLocalBeforeCluster makes sure that UpdateRows puts
// each row of this machine (ruddervirt-setup, OS, k3s) before each
// cluster-scoped row. It also makes sure that the cluster group is exactly
// config.ClusterScopedVersionFields, and that each group is one continuous
// block. UpdateColumns and the column navigation both need this.
func TestUpdateRowsGroupsLocalBeforeCluster(t *testing.T) {
	rows := UpdateRows()
	var local, cluster []string
	seenCluster := false
	for _, r := range rows {
		key := r.Field.Key
		switch {
		case r.IsSelfUpdate:
			key = "self"
		case r.IsOSUpdate:
			key = "os"
		}
		if r.ClusterScoped() {
			seenCluster = true
			cluster = append(cluster, key)
			if r.UpdateSection() != UpdateSectionCluster {
				t.Errorf("row %q UpdateSection() = %q, want %q", key, r.UpdateSection(), UpdateSectionCluster)
			}
			continue
		}
		if seenCluster {
			t.Errorf("local row %q comes after a cluster row - groups must be contiguous", key)
		}
		local = append(local, key)
	}
	if want := []string{"self", "os", "versions.k3s"}; !slices.Equal(local, want) {
		t.Errorf("local rows = %v, want %v", local, want)
	}
	if !slices.Equal(cluster, config.ClusterScopedVersionFields) {
		t.Errorf("cluster rows = %v, want config.ClusterScopedVersionFields %v", cluster, config.ClusterScopedVersionFields)
	}
}

// TestUpdateModelViewVersionsSectionHeadings makes sure that the two columns
// render next to each other: both headings on one line, with "This machine"
// to the left of "Cluster", k3s in the left column, and kube-ovn in the
// right column.
func TestUpdateModelViewVersionsSectionHeadings(t *testing.T) {
	out := UpdateModel{}.ViewVersions(UpdateViewParams{
		Cfg:         config.DefaultConfig(),
		TermWidth:   120,
		VisibleRows: 20,
	})
	var headingLine string
	col := func(sub string) int {
		for _, l := range strings.Split(out, "\n") {
			if i := strings.Index(l, sub); i >= 0 {
				if strings.Contains(sub, UpdateSectionLocal) {
					headingLine = l
				}
				return runewidth.StringWidth(stripANSI(l[:i]))
			}
		}
		t.Fatalf("%q not found in rendered output:\n%s", sub, out)
		return -1
	}
	localCol, clusterCol := col(UpdateSectionLocal), col(UpdateSectionCluster)
	if !strings.Contains(headingLine, UpdateSectionCluster) {
		t.Errorf("headings not on one line - want the columns side by side:\n%s", out)
	}
	if localCol >= clusterCol {
		t.Errorf("%q at column %d, %q at %d - want this machine on the left", UpdateSectionLocal, localCol, UpdateSectionCluster, clusterCol)
	}
	if k := col("k3s"); k >= clusterCol {
		t.Errorf("k3s at column %d, want it left of the cluster column (%d)", k, clusterCol)
	}
	if o := col("kube-ovn"); o < clusterCol {
		t.Errorf("kube-ovn at column %d, want it in the cluster column (>= %d)", o, clusterCol)
	}
}

// stripANSI removes SGR escape sequences, so the test can measure the
// visible column of a rendered line.
func stripANSI(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == 0x1b && i+1 < len(s) && s[i+1] == '[' {
			j := i + 2
			for j < len(s) && s[j] != 'm' {
				j++
			}
			i = j
			continue
		}
		b.WriteByte(s[i])
	}
	return b.String()
}

// TestUpdateModelColumnNavigation: ↑ and ↓ stay in a column. ↓ past the
// bottom of either column goes to Apply, and ↑ goes back to the start row. ←
// and → go to the other column at the same position, limited to its length.
func TestUpdateModelColumnNavigation(t *testing.T) {
	local, cluster := UpdateColumns()
	apply := len(UpdateRows())
	const vis = 20

	m := UpdateModel{}
	m = m.Right(vis)
	if m.Cursor != cluster[0] {
		t.Fatalf("Right from local[0]: Cursor = %d, want cluster[0] (%d)", m.Cursor, cluster[0])
	}
	m = m.Up(vis)
	if m.Cursor != cluster[0] {
		t.Errorf("Up at top of cluster column: Cursor = %d, want it to stay at %d", m.Cursor, cluster[0])
	}

	// Go down the cluster column. It never goes into the local column, and
	// it ends on Apply.
	for i := 1; i < len(cluster); i++ {
		m = m.Down(vis)
		if m.Cursor != cluster[i] {
			t.Fatalf("Down #%d in cluster column: Cursor = %d, want %d", i, m.Cursor, cluster[i])
		}
	}
	m = m.Down(vis)
	if m.Cursor != apply {
		t.Fatalf("Down off the bottom of cluster: Cursor = %d, want Apply (%d)", m.Cursor, apply)
	}
	if got := m.Right(vis).Left(vis).Cursor; got != apply {
		t.Errorf("Left/Right on Apply moved the cursor to %d, want them to be no-ops", got)
	}
	m = m.Up(vis)
	if m.Cursor != cluster[len(cluster)-1] {
		t.Errorf("Up from Apply: Cursor = %d, want back on cluster's last row %d", m.Cursor, cluster[len(cluster)-1])
	}

	// Left from a position past the length of the local column stops at the
	// last local row.
	m = m.Left(vis)
	if m.Cursor != local[len(local)-1] {
		t.Errorf("Left from cluster's last row: Cursor = %d, want local's last row %d (clamped)", m.Cursor, local[len(local)-1])
	}
	m = m.Down(vis)
	if m.Cursor != apply {
		t.Errorf("Down off the bottom of local: Cursor = %d, want Apply (%d)", m.Cursor, apply)
	}
	if m = m.Up(vis); m.Cursor != local[len(local)-1] {
		t.Errorf("Up from Apply: Cursor = %d, want back on local's last row %d", m.Cursor, local[len(local)-1])
	}
}

// TestUpdateModelUpDown makes sure that Up and Down move Cursor (table) or
// PickCursor (picker) within their limits, and limit the scroll again.
func TestUpdateModelUpDown(t *testing.T) {
	t.Run("table cursor clamps at 0 and at Apply (len(UpdateRows()))", func(t *testing.T) {
		m := UpdateModel{}
		m = m.Up(5)
		if m.Cursor != 0 {
			t.Fatalf("Cursor after Up at 0 = %d, want 0 (clamped)", m.Cursor)
		}
		last := len(UpdateRows())
		for i := 0; i < last+3; i++ {
			m = m.Down(5)
		}
		if m.Cursor != last {
			t.Fatalf("Cursor after repeated Down = %d, want %d (clamped at Apply)", m.Cursor, last)
		}
	})

	t.Run("picker cursor clamps within PickOptions instead of the table", func(t *testing.T) {
		m := UpdateModel{Picking: true, PickOptions: []string{"a", "b", "c"}, Cursor: 4}
		m = m.Down(5)
		m = m.Down(5)
		m = m.Down(5)
		m = m.Down(5)
		if m.PickCursor != 2 {
			t.Fatalf("PickCursor after repeated Down = %d, want 2 (clamped at len(PickOptions)-1)", m.PickCursor)
		}
		if m.Cursor != 4 {
			t.Fatalf("Cursor = %d, want unchanged (4) while Picking", m.Cursor)
		}
		m = m.Up(5)
		if m.PickCursor != 1 {
			t.Fatalf("PickCursor after Up = %d, want 1", m.PickCursor)
		}
	})
}

// TestUpdateModelViewVersionsUpgradeIcon makes sure that ViewVersions puts
// the "↑ available upgrade" icon on the self-update and OS rows exactly when
// SelfUpdateAvailable or OSUpdateAvailable is true. The equivalent
// full-dispatch smoke test is TestUpdateScreenUpgradeIcon in view_test.go.
func TestUpdateModelViewVersionsUpgradeIcon(t *testing.T) {
	m := UpdateModel{}
	out := m.ViewVersions(UpdateViewParams{
		Cfg:                 config.DefaultConfig(),
		SelfUpdateAvailable: true,
		OSUpdateAvailable:   false,
		TermWidth:           120,
		VisibleRows:         20,
	})
	lines := strings.Split(out, "\n")
	// findRowLine returns the line of a row only up to the end of its label.
	// The Update screen renders its two columns next to each other, so the
	// rest of the line is a row from the other column, with its own "↑".
	findRowLine := func(label string) string {
		for _, l := range lines {
			if i := strings.Index(l, label); i >= 0 {
				return l[:i+len(label)]
			}
		}
		t.Fatalf("row %q not found in rendered output:\n%s", label, out)
		return ""
	}
	if !strings.Contains(findRowLine("ruddervirt-setup"), "↑") {
		t.Error("ruddervirt-setup row should show the upgrade icon (SelfUpdateAvailable=true)")
	}
	if strings.Contains(findRowLine("OS Packages"), "↑") {
		t.Error("OS Packages row should NOT show the upgrade icon (OSUpdateAvailable=false)")
	}
}

// TestUpdateRowComponentValue: a component row shows the live HelmChart
// version, a selection that Apply will patch, or the adoption wait.
func TestUpdateRowComponentValue(t *testing.T) {
	var kubevirt UpdateRow
	for _, r := range UpdateRows() {
		if r.Field.Key == "versions.kubevirt" {
			kubevirt = r
		}
	}
	if kubevirt.Field.Key == "" {
		t.Fatal("no versions.kubevirt row")
	}
	cfg := config.DefaultConfig()
	cfg.Versions.KubeVirt = "1.8.2"
	live := config.VersionCache{ClusterVersions: map[string]string{"versions.kubevirt": "1.9.1"}}

	p := UpdateViewParams{Cfg: cfg, Versions: live}
	if got := UpdateRowCurrentValue(kubevirt, p); got != "1.9.1" {
		t.Errorf("value = %q, want the live 1.9.1", got)
	}
	if !UpdateRowHasUpgrade(kubevirt, p) {
		t.Error("no upgrade shown, but 1.9.1+fix.1 is listed")
	}

	p.Cfg.Versions.KubeVirt = "1.9.1+fix.1"
	if got := UpdateRowCurrentValue(kubevirt, p); got != "1.9.1 (Apply -> 1.9.1+fix.1)" {
		t.Errorf("value = %q, want the pending patch shown", got)
	}

	p.Versions.AwaitingAdoption = map[string]bool{"versions.kubevirt": true}
	if got := UpdateRowCurrentValue(kubevirt, p); got != "waiting for stabilizer adoption" {
		t.Errorf("value = %q, want the adoption wait", got)
	}
	if UpdateRowHasUpgrade(kubevirt, p) {
		t.Error("an upgrade shown for an install that waits for adoption")
	}
}
