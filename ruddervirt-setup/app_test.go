// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"strings"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/config"
	execpkg "ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/exec/exectest"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/password"
	"ruddervirt-setup/internal/power"
	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/tui/pipeline"
	"ruddervirt-setup/internal/tui/screens"
)

// TestMenuUpdateOpensUpdateVersionsScreen is a regression test for a bug.
// When the operator selected "update" in the main menu, the code went to the
// general default label branch. It showed only the text "update" as a result
// and did not open the Update screen.
func TestMenuUpdateOpensUpdateVersionsScreen(t *testing.T) {
	m := model{current: screenMenu, menu: screens.MenuModel{Input: "update"}}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(model)

	if got.current != screenUpdateVersions {
		t.Fatalf("current = %v, want screenUpdateVersions", got.current)
	}
	if got.menu.Result == "update" {
		t.Fatalf("menu.Result = %q - selecting update must not just echo the label back as a result", got.menu.Result)
	}
}

// TestMenuArrowNavigation makes sure that ↑ and ↓ move menu.Cursor within
// its limits, with no wrap, and that Enter with no typed input submits the
// highlighted item.
func TestMenuArrowNavigation(t *testing.T) {
	m := model{current: screenMenu}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyUp})
	if got := next.(model).menu.Cursor; got != 0 {
		t.Fatalf("menu.Cursor after Up at 0 = %d, want 0 (clamped)", got)
	}

	m.menu.Cursor = 0
	for i := 0; i < len(screens.MenuOrder)+2; i++ {
		next, _ = m.Update(tea.KeyMsg{Type: tea.KeyDown})
		m = next.(model)
	}
	if m.menu.Cursor != len(screens.MenuOrder)-1 {
		t.Fatalf("menu.Cursor after Down x%d = %d, want %d (clamped)", len(screens.MenuOrder)+2, m.menu.Cursor, len(screens.MenuOrder)-1)
	}

	// menu.Cursor is on "power options" (the last item). Enter with no typed
	// input must submit it directly, like typing "5" or "power options", and
	// open screenPowerOptions.
	next, _ = m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	if got := next.(model).current; got != screenPowerOptions {
		t.Fatalf("current after Enter on \"power options\" = %v, want screenPowerOptions", got)
	}
}

// TestMenuTypedInputWinsOverCursor makes sure that Enter uses the typed
// input and not the ↑/↓ cursor when both are present.
func TestMenuTypedInputWinsOverCursor(t *testing.T) {
	m := model{current: screenMenu, menu: screens.MenuModel{Input: "3", Cursor: 4}} // cursor on "power options", typed "3" (shell)

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(model)

	if !got.shellMode {
		t.Fatalf("shellMode = false, want true - typed \"3\" (shell) should win over the cursor's \"power options\"")
	}
}

// TestUpdateVersionsSelfUpdateRowStartsUpdateCheck makes sure that the
// ruddervirt-setup row of the Update screen (row 0) still opens the
// self-update check flow.
func TestUpdateVersionsSelfUpdateRowStartsUpdateCheck(t *testing.T) {
	m := model{current: screenUpdateVersions, update: screens.UpdateModel{Cursor: 0}}

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(model)

	if got.current != screenUpdateChecking {
		t.Fatalf("current = %v, want screenUpdateChecking", got.current)
	}
	if cmd == nil {
		t.Fatalf("cmd = nil, want checkForUpdateCmd's tea.Cmd")
	}
}

// TestUpdateVersionsApplyRowStartsInstallPlanning makes sure that the
// Apply-upgrades footer of the Update screen (one cursor position after the
// last real row) uses the same install pipeline as the Apply of Settings. It
// also makes sure that the footer records its origin, so a cancel of the
// confirmation goes back to this screen.
func TestUpdateVersionsApplyRowStartsInstallPlanning(t *testing.T) {
	m := model{current: screenUpdateVersions, cfg: config.DefaultConfig()}
	m.update.Cursor = len(screens.UpdateRows())

	next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
	got := next.(model)

	if got.current != screenInstallPlanning {
		t.Fatalf("current = %v, want screenInstallPlanning", got.current)
	}
	if got.installConfirmOrigin != screenUpdateVersions {
		t.Fatalf("installConfirmOrigin = %v, want screenUpdateVersions", got.installConfirmOrigin)
	}
	if cmd == nil {
		t.Fatalf("cmd = nil, want computeInstallPlanCmd's tea.Cmd")
	}
}

// aileronVersionsRowCursor finds the position of "versions.aileron" in
// screens.UpdateRows(). The test uses it and not a fixed index, so it does
// not test the wrong row with no message if the field order changes.
func aileronVersionsRowCursor(t *testing.T) int {
	t.Helper()
	for i, r := range screens.UpdateRows() {
		if !r.IsSelfUpdate && r.Field.Key == "versions.aileron" {
			return i
		}
	}
	t.Fatal("versions.aileron not found in screens.UpdateRows()")
	return -1
}

// TestAileronVersionOnceStabilizerDetected makes sure that the "Aileron
// version" row of the Update screen is no longer locked as "managed by
// stabilizer" after a HelmChart with the name "stabilizer" is detected.
// Enter then opens the guarded chart-version-change flow
// (internal/stabilizer/upgrade.go). See the special case for
// versions.aileron in app.go and view.go.
func TestAileronVersionOnceStabilizerDetected(t *testing.T) {
	cursor := aileronVersionsRowCursor(t)

	t.Run("before stabilizer is detected, still just a normal locked/pickable field", func(t *testing.T) {
		m := model{current: screenUpdateVersions, update: screens.UpdateModel{Cursor: cursor}, cfg: config.DefaultConfig()}
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		got := next.(model)
		if got.current == screenStabilizerVersionConfirm {
			t.Fatal("must not route into the guarded version flow before stabilizer is detected")
		}
	})

	t.Run("detected but state not loaded yet: Enter is a no-op with an error, not a crash", func(t *testing.T) {
		m := model{current: screenUpdateVersions, update: screens.UpdateModel{Cursor: cursor}, cfg: config.DefaultConfig(), cachedStabilizerDetected: true}
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		got := next.(model)
		if got.current != screenUpdateVersions {
			t.Fatalf("current = %v, want to stay on screenUpdateVersions until state loads", got.current)
		}
		if got.settingsError == "" {
			t.Error("want an explanatory error while state is still loading")
		}
	})

	t.Run("detected, state loaded, but nothing fetched yet: Enter is a no-op with an error", func(t *testing.T) {
		m := model{
			current: screenUpdateVersions, update: screens.UpdateModel{Cursor: cursor}, cfg: config.DefaultConfig(),
			cachedStabilizerDetected: true,
			stabilizerSettingsState:  &settings.StabilizerSettingsState{DeclaredVersion: "1.2.3", SelfUpgradeEnabled: true},
		}
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		got := next.(model)
		if got.update.Picking {
			t.Fatal("must not open the picker with no fetched releases")
		}
		if got.settingsError == "" {
			t.Error("want an explanatory error")
		}
	})

	t.Run("detected, state loaded, releases fetched: Enter opens a picker of eligible releases", func(t *testing.T) {
		m := model{
			current: screenUpdateVersions, update: screens.UpdateModel{Cursor: cursor}, cfg: config.DefaultConfig(),
			cachedStabilizerDetected: true,
			cachedAileronVersions:    []string{"v1.4.0", "v1.3.0", "v1.2.3", "v1.2.0"},
			stabilizerSettingsState:  &settings.StabilizerSettingsState{DeclaredVersion: "1.2.3", SelfUpgradeEnabled: true},
		}
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		got := next.(model)
		if !got.update.Picking {
			t.Fatal("want the picker to open")
		}
		want := []string{"v1.4.0", "v1.3.0", "v1.2.3"} // v1.2.0 is below the declared 1.2.3, so it is left out.
		if len(got.update.PickOptions) != len(want) {
			t.Fatalf("pick options = %v, want %v", got.update.PickOptions, want)
		}
		for i, w := range want {
			if got.update.PickOptions[i] != w {
				t.Errorf("pick option[%d] = %q, want %q", i, got.update.PickOptions[i], w)
			}
		}
	})

	t.Run("picker: choosing a release advances to confirm with the plan attached, v-prefix stripped", func(t *testing.T) {
		m := model{
			current: screenUpdateVersions,
			update: screens.UpdateModel{
				Cursor:      cursor,
				Picking:     true,
				PickOptions: []string{"v1.3.0", "v1.2.3"},
				PickCursor:  0,
			},
			cfg:                      config.DefaultConfig(),
			cachedStabilizerDetected: true,
			stabilizerSettingsState:  &settings.StabilizerSettingsState{DeclaredVersion: "1.2.3", SelfUpgradeEnabled: true, DeclaredValues: map[string]any{}},
			stabilizerVersion:        screens.StabilizerVersionModel{ConfirmInput: textinput.New()},
		}

		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		got := next.(model)
		if got.current != screenStabilizerVersionConfirm {
			t.Fatalf("current = %v, want screenStabilizerVersionConfirm", got.current)
		}
		if got.update.Picking {
			t.Error("picker should be closed")
		}
		if got.stabilizerVersion.Target != "1.3.0" {
			t.Errorf("stabilizerVersion.Target = %q, want 1.3.0 (v-prefix stripped)", got.stabilizerVersion.Target)
		}
		if len(got.stabilizerVersion.Patch) == 0 {
			t.Error("want a computed patch carried into the confirm screen")
		}
	})

	t.Run("picker: a refused choice exits the picker with an error, not a crash", func(t *testing.T) {
		m := model{
			current: screenUpdateVersions,
			update: screens.UpdateModel{
				Cursor:      cursor,
				Picking:     true,
				PickOptions: []string{"v1.3.0"},
				PickCursor:  0,
			},
			cfg:                      config.DefaultConfig(),
			cachedStabilizerDetected: true,
			stabilizerSettingsState:  &settings.StabilizerSettingsState{DeclaredVersion: "1.2.3", SelfUpgradeEnabled: false, DeclaredValues: map[string]any{}},
		}

		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		got := next.(model)
		if got.update.Picking {
			t.Error("picker should be closed on refusal")
		}
		if got.current != screenUpdateVersions {
			t.Fatalf("current = %v, want to stay on screenUpdateVersions", got.current)
		}
		if got.settingsError == "" {
			t.Error("want an error explaining the refusal (self-upgrade disabled)")
		}
	})

	t.Run("confirm screen: typing \"yes\" launches the apply pipeline", func(t *testing.T) {
		// pipeline.New starts step.Run on its own goroutine. Without a fake
		// runner, it runs real commands. Without a drain of cmd to
		// stepDoneMsg, that goroutine can still read exec.DefaultRunner
		// after this subtest returns. It then races with the DefaultRunner
		// change of a later test (for example TestFetchVMCounts).
		exectest.WithFakeRunner(&exectest.FakeRunner{}, func() {
			m := model{
				current:                 screenStabilizerVersionConfirm,
				cfg:                     config.DefaultConfig(),
				stabilizerSettingsState: &settings.StabilizerSettingsState{HelmChartNamespace: "kube-system", HelmChartName: "stabilizer"},
				stabilizerVersion: screens.StabilizerVersionModel{
					Target:       "1.3.0",
					Patch:        []byte(`{"spec":{"version":"1.3.0"}}`),
					ConfirmInput: textinput.New(),
				},
			}
			m.stabilizerVersion.ConfirmInput.SetValue("yes")

			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			got := next.(model)
			if got.current != screenStabilizerVersionApply {
				t.Fatalf("current = %v, want screenStabilizerVersionApply", got.current)
			}
			if len(got.stabilizerVersion.Pipeline.Steps) != 2 {
				t.Fatalf("apply pipeline has %d steps, want 2", len(got.stabilizerVersion.Pipeline.Steps))
			}
			if cmd == nil {
				t.Fatal("want pipeline.New's tea.Cmd")
			}
			for {
				if _, done := cmd().(stepDoneMsg); done {
					break
				}
			}
		})
	})

	t.Run("Esc from the version-apply screen (once done) returns to Update, not Settings", func(t *testing.T) {
		m := model{current: screenStabilizerVersionApply, stabilizerVersion: screens.StabilizerVersionModel{Pipeline: pipeline.Model{Done: true}}}
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		got := next.(model)
		if got.current != screenUpdateVersions {
			t.Fatalf("current = %v, want screenUpdateVersions", got.current)
		}
	})
}

// TestVersionFieldsNotInSettingsRows makes sure that the six
// component-version fields are on the Update screen and not in Settings.
func TestVersionFieldsNotInSettingsRows(t *testing.T) {
	m := model{cfg: config.DefaultConfig()}
	for _, r := range m.settings.Rows(m.cfg, m.cachedStabilizerDetected) {
		if r.Field.UpdateScreen {
			t.Errorf("settings.Rows() includes updateScreen field %q, want it moved to screens.UpdateRows", r.Field.Key)
		}
	}

	rows := screens.UpdateRows()
	if len(rows) != 8 { // ruddervirt-setup + OS + 6 version fields
		t.Fatalf("len(screens.UpdateRows()) = %d, want 8", len(rows))
	}
	if !rows[0].IsSelfUpdate {
		t.Fatalf("screens.UpdateRows()[0].IsSelfUpdate = false, want true")
	}
	if !rows[1].IsOSUpdate {
		t.Fatalf("screens.UpdateRows()[1].IsOSUpdate = false, want true")
	}
	wantKeys := []string{"versions.k3s", "versions.kubeovn", "versions.multus", "versions.kubevirt", "versions.cdi", "versions.aileron"}
	for i, key := range wantKeys {
		if got := rows[i+2].Field.Key; got != key {
			t.Errorf("screens.UpdateRows()[%d].Field.Key = %q, want %q", i+2, got, key)
		}
	}
}

// passwordChangeModel makes a small model on screenPasswordChange, with the
// fields that initialModel sets for it. It is a regression fixture for the
// bug "cannot go back to fix a bad password without a restart".
//
// Only the two tests below for routing between groups stay here: Esc from
// confirm, and the Ctrl+S skip. They change m.current and use fields of
// other groups. The local Enter validation tests of the screen are in
// internal/tui/screens/password_test.go.
func passwordChangeModel() model {
	newInput := textinput.New()
	confirmInput := textinput.New()
	return model{
		current: screenPasswordChange,
		password: screens.PasswordModel{
			NewInput:     newInput,
			ConfirmInput: confirmInput,
		},
	}
}

func TestPasswordChangeEscFromConfirmGoesBackToNewField(t *testing.T) {
	m := passwordChangeModel()
	m.password.NewInput.SetValue("longenoughpassword")
	m.password.ConfirmInput.SetValue("typo")
	m.password.ConfirmFocus = true
	m.password.ConfirmInput.Focus()

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
	got := next.(model)

	if got.current != screenPasswordChange {
		t.Fatalf("current = %v, want screenPasswordChange - Esc from confirm must not exit the flow", got.current)
	}
	if got.password.ConfirmFocus {
		t.Fatalf("password.ConfirmFocus = true, want false after stepping back")
	}
	if got.password.NewInput.Value() != "longenoughpassword" {
		t.Fatalf("password.NewInput.Value() = %q, want preserved", got.password.NewInput.Value())
	}
	if got.password.ConfirmInput.Value() != "" {
		t.Fatalf("password.ConfirmInput.Value() = %q, want cleared", got.password.ConfirmInput.Value())
	}
}

// TestPasswordChangeCtrlSSkipsToSettingsWithoutMarkingChanged makes sure
// that Ctrl+S opens Settings without a new password. It also makes sure, on
// purpose, that it does not record PasswordChanged. Thus the next
// "configure" entry asks again and does not accept the public default
// password from then on.
func TestPasswordChangeCtrlSSkipsToSettingsWithoutMarkingChanged(t *testing.T) {
	m := passwordChangeModel()
	m.cfg = config.DefaultConfig()
	m.password.NewInput.SetValue("wip")
	m.password.NewInput.Focus()

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyCtrlS})
	got := next.(model)

	if got.current != screenSettings {
		t.Fatalf("current = %v, want screenSettings", got.current)
	}
	if got.cfg.System.PasswordChanged {
		t.Fatalf("cfg.System.PasswordChanged = true, want false - skip must not silence future prompts")
	}
	if got.password.NewInput.Value() != "" {
		t.Fatalf("password.NewInput.Value() = %q, want cleared", got.password.NewInput.Value())
	}
}

// TestPowerOptionsDisconnectQuits makes sure that "power options" ->
// "Disconnect" still only ends the TUI session, like the old "logout" menu
// item.
func TestPowerOptionsDisconnectQuits(t *testing.T) {
	m := model{current: screenPowerOptions, power: screens.PowerModel{Cursor: 1}} // 1 = "Disconnect" (screens.PowerOrder)

	if _, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter}); cmd == nil {
		t.Fatal("cmd = nil, want tea.Quit (Disconnect)")
	}
}

// TestPowerOptionsRebootConfirmLaunchesPipeline makes sure that "power
// options" -> "Reboot" requires "yes" before it starts power.RebootSteps. It
// also makes sure that Esc before the confirm cancels back to the options
// list and runs nothing.
func TestPowerOptionsRebootConfirmLaunchesPipeline(t *testing.T) {
	t.Run("Esc from the options list cancels back to the menu", func(t *testing.T) {
		m := model{current: screenPowerOptions, power: screens.PowerModel{Cursor: 0}} // 0 = "Reboot"
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEsc})
		got := next.(model)
		if got.current != screenMenu {
			t.Fatalf("current = %v, want screenMenu", got.current)
		}
	})

	t.Run("Reboot row opens the confirm screen, Esc cancels back to the options list", func(t *testing.T) {
		m := model{current: screenPowerOptions, power: screens.PowerModel{Cursor: 0, ConfirmInput: textinput.New()}}
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		got := next.(model)
		if got.current != screenPowerConfirm {
			t.Fatalf("current = %v, want screenPowerConfirm", got.current)
		}

		next, _ = got.Update(tea.KeyMsg{Type: tea.KeyEsc})
		got = next.(model)
		if got.current != screenPowerOptions {
			t.Fatalf("current = %v, want screenPowerOptions", got.current)
		}
	})

	t.Run("typing \"yes\" launches power.RebootSteps", func(t *testing.T) {
		// Use a fake runner and run the cmd to the end, for the same reason
		// as in the stabilizer-version confirm test above. pipeline.New
		// starts Run on its own goroutine, which runs systemctl for real
		// without the fake.
		exectest.WithFakeRunner(&exectest.FakeRunner{}, func() {
			m := model{
				current: screenPowerConfirm,
				cfg:     config.DefaultConfig(),
				power:   screens.PowerModel{ConfirmInput: textinput.New()},
			}
			m.power.ConfirmInput.SetValue("yes")

			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			got := next.(model)
			if got.current != screenPowerApply {
				t.Fatalf("current = %v, want screenPowerApply", got.current)
			}
			if len(got.power.Pipeline.Steps) != 1 || got.power.Pipeline.Steps[0].Label != power.RebootStepLabel {
				t.Fatalf("Pipeline.Steps = %+v, want a single %q step", got.power.Pipeline.Steps, power.RebootStepLabel)
			}
			if cmd == nil {
				t.Fatal("want pipeline.New's tea.Cmd")
			}
			for {
				if _, done := cmd().(stepDoneMsg); done {
					break
				}
			}
		})
	})
}

// TestOSPackagesAutoUpdateNotice makes sure that the OS Packages row shows a
// warning first (screenOSUpdateConfirm) when automatic OS package updates
// are already on. When they are off, the row starts OSUpdateSteps directly,
// as it did before this notice existed.
func TestOSPackagesAutoUpdateNotice(t *testing.T) {
	t.Run("AutoUpdate on: Enter shows the notice instead of updating directly", func(t *testing.T) {
		m := model{
			current: screenUpdateVersions,
			cfg:     config.Config{System: config.SystemConfig{AutoUpdate: true}},
			update:  screens.UpdateModel{Cursor: 1}, // 1 = OS Packages row (screens.UpdateRows)
		}
		next, _ := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
		got := next.(model)
		if got.current != screenOSUpdateConfirm {
			t.Fatalf("current = %v, want screenOSUpdateConfirm", got.current)
		}
		if got.osUpdate.Pipeline.Steps != nil {
			t.Fatalf("Pipeline.Steps = %+v, want nil - must not launch until the notice is acknowledged", got.osUpdate.Pipeline.Steps)
		}

		// Enter on the notice continues.
		exectest.WithFakeRunner(&exectest.FakeRunner{}, func() {
			next, cmd := got.Update(tea.KeyMsg{Type: tea.KeyEnter})
			got = next.(model)
			if got.current != screenOSUpdate {
				t.Fatalf("current = %v, want screenOSUpdate", got.current)
			}
			if cmd == nil {
				t.Fatal("want pipeline.New's tea.Cmd")
			}
			for {
				if _, done := cmd().(stepDoneMsg); done {
					break
				}
			}
		})
	})

	t.Run("AutoUpdate off: Enter updates directly, no notice", func(t *testing.T) {
		exectest.WithFakeRunner(&exectest.FakeRunner{}, func() {
			m := model{
				current: screenUpdateVersions,
				cfg:     config.Config{System: config.SystemConfig{AutoUpdate: false}},
				update:  screens.UpdateModel{Cursor: 1},
			}
			next, cmd := m.Update(tea.KeyMsg{Type: tea.KeyEnter})
			got := next.(model)
			if got.current != screenOSUpdate {
				t.Fatalf("current = %v, want screenOSUpdate", got.current)
			}
			for {
				if _, done := cmd().(stepDoneMsg); done {
					break
				}
			}
		})
	})
}

// TestOSUpdateRebootShortcut makes sure that "r" after a finished OS
// Packages update opens the same reboot confirm and apply flow as "power
// options" -> "Reboot" (see the doc comment of powerConfirmOrigin in
// model.go). It also makes sure that Esc cancels back to screenOSUpdate, not
// screenPowerOptions, because the shortcut came from there.
func TestOSUpdateRebootShortcut(t *testing.T) {
	m := model{current: screenOSUpdate, osUpdate: screens.OSUpdateModel{Pipeline: pipeline.Model{Done: true}}, power: screens.PowerModel{ConfirmInput: textinput.New()}}

	next, _ := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("r")})
	got := next.(model)
	if got.current != screenPowerConfirm {
		t.Fatalf("current = %v, want screenPowerConfirm", got.current)
	}

	next, _ = got.Update(tea.KeyMsg{Type: tea.KeyEsc})
	got = next.(model)
	if got.current != screenOSUpdate {
		t.Fatalf("current = %v, want screenOSUpdate (where the shortcut was pressed), not screenPowerOptions", got.current)
	}
}

// TestPasswordCheckForcesChangeWhenAdminHasNoPassword is a regression test
// for an operator who ran `passwd -d admin`. The empty shadow hash showed as
// `unexpected shadow entry: "admin::20775:0:99999:7:::"` and stopped the
// configure flow. A missing password is now treated like the public default,
// so the flow forces a new one. It is not a parse failure, and it is not
// "not the default hash, so it is correct".
func TestPasswordCheckForcesChangeWhenAdminHasNoPassword(t *testing.T) {
	for _, state := range []password.AdminPasswordState{password.AdminPasswordUnset, password.AdminPasswordDefault} {
		m := passwordChangeModel()
		m.current = screenPasswordCheck
		m.cfg = config.DefaultConfig()

		next, _ := m.Update(passwordCheckMsg{state: state})
		got := next.(model)

		if got.current != screenPasswordChange {
			t.Fatalf("state %v: current = %v, want screenPasswordChange", state, got.current)
		}
		if got.password.State != state {
			t.Errorf("state %v: password.State = %v, want it carried through for ViewChange's copy", state, got.password.State)
		}
		if got.password.Error != "" {
			t.Errorf("state %v: password.Error = %q, want empty - this is a prompt, not a failure", state, got.password.Error)
		}
	}
}

// TestPasswordCheckOKDoesNotPrompt makes sure that an admin password that
// the operator already selected (or a node with SSH keys only and a locked
// admin) skips the forced change screen and goes directly to the final step.
func TestPasswordCheckOKDoesNotPrompt(t *testing.T) {
	m := passwordChangeModel()
	m.current = screenPasswordCheck
	m.cfg = config.DefaultConfig()

	next, cmd := m.Update(passwordCheckMsg{state: password.AdminPasswordOK})
	got := next.(model)

	if got.current == screenPasswordChange {
		t.Fatal("current = screenPasswordChange, want the check to fall through to finalize")
	}
	if cmd == nil {
		t.Fatal("cmd = nil, want finalizePasswordChangeCmd - root still needs locking")
	}
}

// TestFinalizePasswordChangeLocksRoot is the regression test for images that
// gave root the same public default password hash as admin. The confirm of
// the admin password must also lock root, because sudo (which authenticates
// as admin) is the only root access that the node needs.
func TestFinalizePasswordChangeLocksRoot(t *testing.T) {
	r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		line := strings.Join(args, " ")
		switch {
		case strings.Contains(line, "^root:"):
			// passwd -l ran at this point, so root reads back as locked.
			return exectest.Outcome{Out: []byte("root:!:19000:0:99999:7:::\n")}
		case strings.Contains(line, "^admin:"):
			// A password that the operator selected, so admin can still log
			// in. AdminCanLogIn requires this before it locks root.
			return exectest.Outcome{Out: []byte("admin:$6$somethingelse$abc:19000:0:99999:7:::\n")}
		}
		return exectest.Outcome{}
	}}
	var msg tea.Msg
	exectest.WithFakeRunner(r, func() {
		msg = finalizePasswordChangeCmd(config.DefaultConfig())()
	})

	done, ok := msg.(passwordFinalizedMsg)
	if !ok {
		t.Fatalf("msg = %T, want passwordFinalizedMsg", msg)
	}
	if done.err != nil {
		t.Fatalf("passwordFinalizedMsg.err = %v, want nil", done.err)
	}
	if !done.cfg.System.RootLocked {
		t.Error("cfg.System.RootLocked = false, want true so configure stops re-checking /etc/shadow")
	}
	if !done.cfg.System.PasswordChanged {
		t.Error("cfg.System.PasswordChanged = false, want true")
	}
	found := false
	for _, c := range r.Calls {
		if exectest.CmdContains("", strings.Fields(c), "passwd", "-l", "root") {
			found = true
		}
	}
	if !found {
		t.Errorf("expected a passwd -l root call, calls = %v", r.Calls)
	}
}

// TestFinalizePasswordChangeFailsLoudlyIfRootStaysUnlocked tests the choice
// to treat a failed root lock as fatal, on purpose. If Settings opens with
// RootLocked in cfg while root still accepts a known password, that is
// exactly the state that this flow must prevent.
func TestFinalizePasswordChangeFailsLoudlyIfRootStaysUnlocked(t *testing.T) {
	r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		line := strings.Join(args, " ")
		switch {
		case strings.Contains(line, "passwd -l"):
			return exectest.Outcome{Out: []byte("passwd: Permission denied"), Err: exectest.ErrFake}
		case strings.Contains(line, "^admin:"):
			return exectest.Outcome{Out: []byte("admin:$6$somethingelse$abc:19000:0:99999:7:::\n")}
		}
		return exectest.Outcome{}
	}}
	var msg tea.Msg
	exectest.WithFakeRunner(r, func() {
		msg = finalizePasswordChangeCmd(config.DefaultConfig())()
	})

	done, ok := msg.(passwordFinalizedMsg)
	if !ok {
		t.Fatalf("msg = %T, want passwordFinalizedMsg", msg)
	}
	if done.err == nil {
		t.Fatal("passwordFinalizedMsg.err = nil, want the lock failure surfaced")
	}
	if done.cfg.System.RootLocked {
		t.Error("cfg.System.RootLocked = true after a failed lock, want false")
	}
}

// TestFinalizePasswordChangeRefusesToStrandANodeWithNoLogin tests an
// operator who ran `passwd -l admin` (or `passwd -d admin`) on an image that
// adds no SSH keys. The root password is then the only remaining way to log
// in. Thus the flow must refuse to lock it, and must not leave a node that
// only a bootloader recovery can fix.
func TestFinalizePasswordChangeRefusesToStrandANodeWithNoLogin(t *testing.T) {
	r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		line := strings.Join(args, " ")
		switch {
		case strings.Contains(line, "authorized_keys"):
			return exectest.Outcome{Err: exectest.ErrFake} // no keys
		case strings.Contains(line, "getent"):
			return exectest.Outcome{Out: []byte("admin:x:1000:1000::/var/home/admin:/bin/bash\n")}
		case strings.Contains(line, "^admin:"):
			return exectest.Outcome{Out: []byte("admin:!:19000:0:99999:7:::\n")} // locked
		}
		return exectest.Outcome{}
	}}
	var msg tea.Msg
	exectest.WithFakeRunner(r, func() {
		msg = finalizePasswordChangeCmd(config.DefaultConfig())()
	})

	done, ok := msg.(passwordFinalizedMsg)
	if !ok {
		t.Fatalf("msg = %T, want passwordFinalizedMsg", msg)
	}
	if done.err == nil {
		t.Fatal("passwordFinalizedMsg.err = nil, want a refusal to lock root")
	}
	for _, c := range r.Calls {
		if exectest.CmdContains("", strings.Fields(c), "passwd", "-l") {
			t.Errorf("root was locked anyway, calls = %v", r.Calls)
		}
	}
}

// TestFinalizePasswordChangeRejectsALockThatDidNotTake tests the promise
// that RootLocked is recorded only for a node where root is really locked. A
// passwd that exits with 0 and does not change the hash must not be trusted,
// because nothing checks again after the flag is set.
func TestFinalizePasswordChangeRejectsALockThatDidNotTake(t *testing.T) {
	r := &exectest.FakeRunner{Respond: func(name string, args []string) exectest.Outcome {
		line := strings.Join(args, " ")
		switch {
		case strings.Contains(line, "^root:"):
			// passwd -l reported success, but root still has the old hash.
			return exectest.Outcome{Out: []byte("root:" + "$6$ruddervirt0$hVyB:19000:0:99999:7:::\n")}
		case strings.Contains(line, "^admin:"):
			return exectest.Outcome{Out: []byte("admin:$6$somethingelse$abc:19000:0:99999:7:::\n")}
		}
		return exectest.Outcome{}
	}}
	var msg tea.Msg
	exectest.WithFakeRunner(r, func() {
		msg = finalizePasswordChangeCmd(config.DefaultConfig())()
	})

	done, ok := msg.(passwordFinalizedMsg)
	if !ok {
		t.Fatalf("msg = %T, want passwordFinalizedMsg", msg)
	}
	if done.err == nil {
		t.Fatal("passwordFinalizedMsg.err = nil, want the unverified lock reported")
	}
	if done.cfg.System.RootLocked {
		t.Error("cfg.System.RootLocked = true for a lock that did not take, want false")
	}
}

// TestInstallCfgAttachesClusterBaseline: the install pipeline sees the
// cluster-version snapshot of the session only through installCfg.
// installCfg must not change m.cfg, because m.cfg is what is saved.
func TestInstallCfgAttachesClusterBaseline(t *testing.T) {
	m := model{cfg: config.DefaultConfig(), cachedClusterVersions: map[string]string{"versions.multus": "v4.3.118"}}
	if got := m.installCfg().ClusterBaseline["versions.multus"]; got != "v4.3.118" {
		t.Errorf("installCfg().ClusterBaseline[multus] = %q, want the session snapshot v4.3.118", got)
	}
	if m.cfg.ClusterBaseline != nil {
		t.Errorf("m.cfg.ClusterBaseline = %v, want nil - installCfg must not write it back", m.cfg.ClusterBaseline)
	}
}

// TestEscAbortsRunningInstall connects pipeline.Model.HandleEsc to the root
// model. On a running install, Esc arms the abort, another key disarms it,
// and two Esc presses abort the step. Esc is not ignored, so there is a way
// out.
func TestEscAbortsRunningInstall(t *testing.T) {
	t.Cleanup(execpkg.BeginSteps)
	hung := installsteps.Step{Label: "hung", Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
		<-execpkg.StepContext().Done()
		ch <- installsteps.StepDoneMsg{Label: "hung", Err: execpkg.ErrAborted}
	}}
	pl, cmd := pipeline.New([]installsteps.Step{hung}, config.Config{})
	m := model{current: screenInstall}
	m.install.Pipeline = pl

	press := func(k tea.KeyMsg) {
		next, _ := m.Update(k)
		m = next.(model)
	}
	press(tea.KeyMsg{Type: tea.KeyEsc})
	if !m.install.Pipeline.AbortArmed || execpkg.Aborted() {
		t.Fatal("first Esc should only arm the abort")
	}
	press(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune("x")})
	if m.install.Pipeline.AbortArmed {
		t.Fatal("a non-Esc key should disarm the abort")
	}
	press(tea.KeyMsg{Type: tea.KeyEsc})
	press(tea.KeyMsg{Type: tea.KeyEsc})
	if !execpkg.Aborted() || !m.install.Pipeline.Aborting {
		t.Fatal("Esc twice should abort the running step")
	}
	if m.current != screenInstall {
		t.Fatalf("current = %v, want to stay on screenInstall until the step ends", m.current)
	}
	next, _ := m.Update(cmd())
	m = next.(model)
	if !m.install.Pipeline.Failed || !m.install.Pipeline.Aborted {
		t.Fatalf("Failed=%v Aborted=%v, want the install ended by the abort", m.install.Pipeline.Failed, m.install.Pipeline.Aborted)
	}
}

// TestCtrlCAbortsRunningStepBeforeQuitting: Ctrl+C during a step must abort
// the commands of the step (main then waits for them). It must not quit and
// leave them running and orphaned.
func TestCtrlCAbortsRunningStepBeforeQuitting(t *testing.T) {
	t.Cleanup(execpkg.BeginSteps)
	hung := installsteps.Step{Label: "hung", Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
		<-execpkg.StepContext().Done()
		ch <- installsteps.StepDoneMsg{Label: "hung", Err: execpkg.ErrAborted}
	}}
	pl, cmd := pipeline.New([]installsteps.Step{hung}, config.Config{})
	t.Cleanup(func() { cmd() }) // let the step goroutine finish
	m := model{current: screenInstall}
	m.install.Pipeline = pl
	if _, quit := m.Update(tea.KeyMsg{Type: tea.KeyCtrlC}); quit == nil {
		t.Fatal("Ctrl+C returned no command, want tea.Quit")
	}
	if !execpkg.Aborted() {
		t.Fatal("Ctrl+C mid-step should abort the running step's commands")
	}
}
