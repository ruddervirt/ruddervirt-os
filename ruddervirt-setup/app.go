// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/config"
	execpkg "ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/hostname"
	"ruddervirt-setup/internal/network"
	"ruddervirt-setup/internal/osupdate"
	"ruddervirt-setup/internal/power"
	"ruddervirt-setup/internal/selfupdate"
	"ruddervirt-setup/internal/stabilizer"
	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/tui/pipeline"
	"ruddervirt-setup/internal/tui/screens"
	versionspkg "ruddervirt-setup/internal/versions"
)

func (m model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {

	case tea.WindowSizeMsg:
		m.termWidth = msg.Width
		m.termHeight = msg.Height
		m.settings.Scroll = clampScroll(m.settings.Scroll, m.settings.ScrollCursor(m.cfg, m.cachedStabilizerDetected), m.settingsVisibleRows())
		m.update.Scroll = clampScroll(m.update.Scroll, m.update.ScrollCursor(), m.updateVisibleRows())
		return m, nil

	case k3sVersionsFetchedMsg:
		m.cachedK3sVersions = msg.versions
		return m, nil

	case aileronVersionsFetchedMsg:
		m.cachedAileronVersions = msg.versions
		return m, nil

	case selfUpdateAvailableMsg:
		m.cachedSelfUpdateAvailable = msg.available
		return m, nil

	case osUpdateAvailableMsg:
		m.cachedOSUpdateAvailable = msg.available
		return m, nil

	case clusterComponentVersionsMsg:
		m.cachedClusterVersions = msg.versions
		m.cachedAwaitingAdoption = msg.awaitingAdoption
		m.cachedNotAbort = msg.notAbort
		// Move the configuration of this node to the versions that the
		// cluster runs. Aileron only moves up. The components that
		// stabilizer also upgrades take the live HelmChart version, also
		// when it is lower. Thus a node whose configuration is older than an
		// upgrade from another node does not apply its older version again
		// on its next Apply.
		//
		// The probe runs asynchronously, so the operator can select a
		// version before it returns. The keys in m.operatorSelected are not
		// changed, so the probe never undoes that selection.
		//
		// It shows no message, and a failure is not an error. It only moves
		// a value to the version that is already installed, so the operator
		// has nothing to confirm. A failed save only means that the next
		// start merges again.
		if changed := config.ReconcileClusterVersions(&m.cfg, m.versionCache(), m.operatorSelected); len(changed) > 0 {
			return m, reconcileClusterVersionsCmd(m.cfg)
		}
		return m, nil

	case clusterVersionsReconciledMsg:
		return m, nil

	case stabilizerDetectedMsg:
		m.cachedStabilizerDetected = msg.present
		if msg.present {
			// Fetch the stabilizer settings only after stabilizer is
			// confirmed present. Thus a node that never adopted it does not
			// pay for the extra kubectl call, or an unwanted sudo prompt,
			// when it opens the menu.
			return m, loadStabilizerSettingsStateCmd()
		}
		return m, nil

	case serviceStatusMsg:
		m.serviceStatuses = msg.statuses
		m.serviceStatusUpdatedAt = time.Now()
		return m, nil

	case hostStatsMsg:
		m.hostStats = msg.stats
		m.prevCPUSample = msg.sample
		m.hostStatsUpdatedAt = time.Now()
		return m, nil

	case serviceStatusTickMsg:
		if m.current == screenMenu {
			return m, tea.Batch(fetchServiceStatusesCmd(m.cfg), fetchHostStatsCmd(m.cfg, m.prevCPUSample), tickServiceStatusCmd())
		}
		return m, tickServiceStatusCmd()

	case serviceStatusRenderTickMsg:
		// There is no data to apply. This only schedules the next tick, so
		// the next View() calculates "updated Xs ago" from the current time,
		// not from the time of the last fetch.
		return m, tickServiceStatusRenderCmd()

	case stepOutputMsg:
		switch m.current {
		case screenUpdate:
			var cmd tea.Cmd
			m.update.Pipeline, cmd = m.update.Pipeline.Update(msg, m.cfg)
			return m, cmd
		case screenStabilizerAdopt:
			var cmd tea.Cmd
			m.stabilizerAdopt.Pipeline, cmd = m.stabilizerAdopt.Pipeline.Update(msg, m.cfg)
			return m, cmd
		case screenStabilizerSettingsApply:
			var cmd tea.Cmd
			m.stabilizerSettings.Pipeline, cmd = m.stabilizerSettings.Pipeline.Update(msg, m.cfg)
			return m, cmd
		case screenStabilizerVersionApply:
			var cmd tea.Cmd
			m.stabilizerVersion.Pipeline, cmd = m.stabilizerVersion.Pipeline.Update(msg, m.cfg)
			return m, cmd
		case screenOSUpdate:
			var cmd tea.Cmd
			m.osUpdate.Pipeline, cmd = m.osUpdate.Pipeline.Update(msg, m.cfg)
			return m, cmd
		case screenPowerApply:
			var cmd tea.Cmd
			m.power.Pipeline, cmd = m.power.Pipeline.Update(msg, m.cfg)
			return m, cmd
		default:
			// When all other screens are ruled out, only the install
			// pipeline is left. At most one pipeline runs at a time.
			var cmd tea.Cmd
			m.install.Pipeline, cmd = m.install.Pipeline.Update(msg, m.installCfg())
			return m, cmd
		}

	case stepDoneMsg:
		if m.current == screenPowerApply {
			// There is no special case on success here, unlike the other
			// pipelines. systemctl reboot gives the reboot to systemd, and
			// this process stops with the host a short time later (see
			// screens.PowerModel.ViewApply). There is nothing to fetch again
			// and no exec to do first.
			var cmd tea.Cmd
			m.power.Pipeline, cmd = m.power.Pipeline.Update(msg, m.cfg)
			return m, cmd
		}
		if m.current == screenOSUpdate {
			wasDone := m.osUpdate.Pipeline.Done
			var cmd tea.Cmd
			m.osUpdate.Pipeline, cmd = m.osUpdate.Pipeline.Update(msg, m.cfg)
			if m.osUpdate.Pipeline.Done && !wasDone {
				// Check again, so the icon of the row disappears after the
				// staged deployment shows. Without this, the row shows an
				// old "available" until a restart.
				return m, checkOSUpdateAvailableCmd()
			}
			return m, cmd
		}
		if m.current == screenStabilizerVersionApply {
			wasDone := m.stabilizerVersion.Pipeline.Done
			var cmd tea.Cmd
			m.stabilizerVersion.Pipeline, cmd = m.stabilizerVersion.Pipeline.Update(msg, m.cfg)
			if m.stabilizerVersion.Pipeline.Done && !wasDone {
				// Fetch the real state again. The rollout wait step already
				// confirmed that stabilizer is Available again, so this gets
				// CHART_VERSION and spec.version as they were really
				// applied.
				return m, loadStabilizerSettingsStateCmd()
			}
			return m, cmd
		}
		if m.current == screenStabilizerSettingsApply {
			wasDone := m.stabilizerSettings.Pipeline.Done
			var cmd tea.Cmd
			m.stabilizerSettings.Pipeline, cmd = m.stabilizerSettings.Pipeline.Update(msg, m.cfg)
			if m.stabilizerSettings.Pipeline.Done && !wasDone {
				if m.stabilizerSettingsState != nil {
					// Show the applied change locally before the next fetch.
					// Thus Settings shows "rollout pending -> X" (or the new
					// value when it is done) immediately, with no other
					// kubectl call.
					settings.SetByPath(m.stabilizerSettingsState.DeclaredValues, m.stabilizerSettings.PendingDef.Path, m.stabilizerSettings.PendingValue)
				}
				// Also fetch the real state again. The rollout wait step
				// already confirmed Available again, so the real applied env
				// replaces the local guess.
				return m, loadStabilizerSettingsStateCmd()
			}
			return m, cmd
		}
		if m.current == screenStabilizerAdopt {
			wasDone := m.stabilizerAdopt.Pipeline.Done
			wasFailed := m.stabilizerAdopt.Pipeline.Failed
			var cmd tea.Cmd
			m.stabilizerAdopt.Pipeline, cmd = m.stabilizerAdopt.Pipeline.Update(msg, m.cfg)
			if m.stabilizerAdopt.Pipeline.Failed && !wasFailed {
				stabilizer.ClearPendingSecrets()
				return m, nil
			}
			if m.stabilizerAdopt.Pipeline.Done && !wasDone {
				stabilizer.ClearPendingSecrets()
				// Refresh cachedStabilizerDetected. Init fills it one time,
				// and nothing else starts the fetch again. Thus the Aileron
				// field lock in Settings and the visibility of this action
				// row update without a restart.
				return m, detectStabilizerCmd()
			}
			return m, cmd
		}
		if m.current == screenUpdate {
			wasDone := m.update.Pipeline.Done
			var cmd tea.Cmd
			m.update.Pipeline, cmd = m.update.Pipeline.Update(msg, m.cfg)
			if m.update.Pipeline.Done && !wasDone {
				// Quit immediately, like shellMode and k9sMode. The loop in
				// main() checks update.Installed and runs exec on the new
				// binary. That works only after this old process exits.
				m.update.Installed = true
				return m, tea.Quit
			}
			return m, cmd
		}
		// When all other screens are ruled out, only the install pipeline is
		// left. At most one pipeline runs at a time.
		var cmd tea.Cmd
		m.install.Pipeline, cmd = m.install.Pipeline.Update(msg, m.installCfg())
		return m, cmd

	case aileronReadyCheckMsg:
		if !msg.ready {
			m.current = screenSettings
			m.settingsError = "aileron isn't installed and running yet - finish Apply first, then try again"
			return m, nil
		}
		m.current = screenStabilizerWarning
		return m, nil

	case stabilizerSettingsLoadedMsg:
		// The code fetches this in the background with no message, after
		// stabilizerDetectedMsg confirms that stabilizer is present, or
		// after a successful apply. It never changes the screen. An error
		// matters only if Settings shows it. On other screens, the error is
		// dropped, and the rows show "loading..." until the next successful
		// fetch.
		if msg.err != nil {
			if m.current == screenSettings {
				m.settingsError = msg.err.Error()
			}
			return m, nil
		}
		m.stabilizerSettingsState = msg.state
		return m, nil

	case nebulaConfigResolvedMsg:
		m.stabilizerAdopt.NebulaResolving = false
		if msg.err != nil {
			m.stabilizerAdopt.Error = msg.err.Error()
			return m, nil
		}
		m.stabilizerAdopt.NebulaContent = msg.content
		m.stabilizerAdopt.NebulaInput.Blur()
		m.stabilizerAdopt.Error = ""
		m.current = screenStabilizerPlanning
		return m, computeStabilizerPlanCmd(kubectlBinPath)

	case stabilizerPlanMsg:
		m.stabilizerAdopt.WillAdopt = msg.willAdopt
		m.current = screenStabilizerConfirm
		m.stabilizerAdopt.ConfirmInput.SetValue("")
		m.stabilizerAdopt.ConfirmInput.Focus()
		m.stabilizerAdopt.ConfirmError = ""
		return m, nil

	case updateCheckMsg:
		m.update.Checking = false
		if msg.err != nil {
			m.current = screenResult
			m.menu.Result = fmt.Sprintf("Update check failed: %s", msg.err)
			return m, nil
		}
		m.update.LatestVersion = msg.latestVersion
		if msg.alreadyLatest {
			m.update.AlreadyLatest = true
			m.current = screenResult
			m.menu.Result = fmt.Sprintf("ruddervirt-setup is already up to date (%s).", versionspkg.Version)
			return m, nil
		}
		m.update.BinaryURL = msg.binaryURL
		m.update.ChecksumHex = msg.checksumHex
		m.current = screenUpdateConfirm
		m.update.ConfirmInput.SetValue("")
		m.update.ConfirmInput.Focus()
		m.update.ConfirmError = ""
		return m, nil

	case installPlanMsg:
		m.install.PlanLines = msg.lines
		m.current = screenInstallConfirm
		m.install.ConfirmInput.SetValue("")
		m.install.ConfirmInput.Focus()
		m.install.ConfirmError = ""
		return m, nil

	case settingsSavedMsg:
		m.settingsSaving = false
		if msg.err != nil {
			m.settingsError = msg.err.Error()
		} else {
			m.settingsError = ""
		}
		return m, nil

	case passwordCheckMsg:
		if msg.err != nil {
			m.password.Error = msg.err.Error()
			return m, nil
		}
		if msg.state.NeedsChange() {
			m.current = screenPasswordChange
			m.password.State = msg.state
			m.password.NewInput.SetValue("")
			m.password.ConfirmInput.SetValue("")
			m.password.ConfirmFocus = false
			m.password.ConfirmInput.Blur()
			m.password.NewInput.Focus()
			m.password.Error = ""
			return m, nil
		}
		// The operator already changed the password outside this flow.
		// Examples are an upgrade from a version that is older than this
		// check, or a node with SSH keys only and a locked admin. Only
		// record it and lock root. There is nothing to force.
		m.password.Saving = true
		return m, finalizePasswordChangeCmd(m.cfg)

	case screens.PasswordSetMsg:
		if msg.Err != nil {
			m.password.Saving = false
			m.password.Error = msg.Err.Error()
			return m, nil
		}
		m.password.Saving = true
		return m, finalizePasswordChangeCmd(m.cfg)

	case passwordFinalizedMsg:
		m.password.Saving = false
		if msg.err != nil {
			m.password.Error = msg.err.Error()
			return m, nil
		}
		m.cfg = msg.cfg
		m.password = m.password.ClearInputs()
		m.current = screenSettings
		m.settings = m.settings.Reset()
		m.settingsError = ""
		return m, nil

	case screens.HostnameSetMsg:
		if msg.Err != nil {
			m.hostname.Saving = false
			m.hostname.Error = msg.Err.Error()
			return m, nil
		}
		return m, finalizeHostnameDeclaredCmd(m.cfg)

	case hostnameDeclaredMsg:
		if m.current != screenHostnameChange {
			// This is the background merge from Init(), because the hostname
			// was already not the default. If the save succeeded, only take
			// the saved flag.
			if msg.err == nil {
				m.cfg = msg.cfg
			}
			return m, nil
		}
		m.hostname.Saving = false
		if msg.err != nil {
			m.hostname.Error = msg.err.Error()
			return m, nil
		}
		m.cfg = msg.cfg
		m.hostname = m.hostname.Reset()
		if m.hostnameChangeForUpdate {
			// Continue the "update" flow that this was forced from (see
			// hostnameChangeForUpdate). Use the same reset as the "update"
			// menu case, with no password check.
			m.hostnameChangeForUpdate = false
			m.current = screenUpdateVersions
			m.update = m.update.Reset()
			m.settingsSaving = false
			m.settingsError = ""
			return m, nil
		}
		if !m.cfg.System.PasswordChanged || !m.cfg.System.RootLocked {
			m.current = screenPasswordCheck
			m.password.Error = ""
			return m, checkPasswordChangedCmd()
		}
		m.current = screenSettings
		m.settings = m.settings.Reset()
		m.settingsError = ""
		return m, nil

	case tea.KeyMsg:
		// Any key other than Esc cancels an abort that is armed but not
		// confirmed. See pipeline.Model.HandleEsc.
		if p := m.runningPipeline(); p != nil && p.AbortArmed && msg.Type != tea.KeyEsc {
			*p = p.Disarm()
		}

		switch msg.Type {

		case tea.KeyCtrlC:
			if m.runningPipeline() != nil {
				// A quit during a step must not leave its command running
				// and orphaned after this process exits. Abort it first.
				// main waits until the commands that got SIGTERM exit before
				// it returns (execpkg.WaitForAbortedCommands).
				execpkg.AbortSteps()
			}
			return m, tea.Quit

		case tea.KeyCtrlS:
			// screenHostnameChange has no skip, on purpose. The password can
			// change later, but the hostname can never change after the
			// install starts (hostnameLocked in hostname.go). Thus the
			// operator must set it before Settings and Apply, and cannot
			// postpone it. The code continues to the general no-op below.
			if m.current == screenPasswordChange {
				// This skips for now, not for all time. PasswordChanged
				// stays false, so the next "configure" entry asks again. It
				// does not use Esc, because Esc means cancel or step back,
				// and a skip is a separate action.
				m.current = screenSettings
				m.settings = m.settings.Reset()
				m.settingsError = ""
				m.password = m.password.ClearInputs()
				m.password.ConfirmFocus = false
				m.password.Error = ""
				return m, nil
			}
			return m, nil

		case tea.KeyEsc:
			// Esc lets the operator stop a running pipeline, so a stuck step
			// has a way out other than ending the session. The first Esc
			// arms an abort, the second Esc does it, and a third Esc
			// abandons a step that does not stop (see
			// pipeline.Model.HandleEsc). After the pipeline ends, the usual
			// "failed - press Esc to return" handling of the screen below
			// applies.
			if p := m.runningPipeline(); p != nil {
				*p = p.HandleEsc()
				return m, nil
			}
			if m.current == screenInstall && !m.install.Pipeline.Done && !m.install.Pipeline.Failed {
				return m, nil
			}
			if m.current == screenUpdateChecking {
				return m, nil
			}
			if m.current == screenPasswordCheck && m.password.Error == "" {
				// Block Esc only while the check runs. After the check
				// failed, Esc must work, so the operator is not stuck.
				return m, nil
			}
			if m.current == screenInstallPlanning {
				return m, nil
			}
			if m.current == screenUpdate && !m.update.Pipeline.Done && !m.update.Pipeline.Failed {
				return m, nil
			}
			if m.current == screenStabilizerAdopt && !m.stabilizerAdopt.Pipeline.Done && !m.stabilizerAdopt.Pipeline.Failed {
				return m, nil
			}
			if m.current == screenStabilizerPlanning || m.current == screenStabilizerAileronCheck {
				return m, nil
			}
			if isStabilizerWizardScreen(m.current) {
				// Cancel directly to Settings and clear all inputs of the
				// wizard. These screens go in one direction only, unlike the
				// two-field back navigation of screenPasswordChange, so
				// there is no "back one field" step.
				m.current = screenSettings
				m.stabilizerAdopt = m.stabilizerAdopt.ClearInputs()
				return m, nil
			}
			if m.current == screenOSUpdate && !m.osUpdate.Pipeline.Done && !m.osUpdate.Pipeline.Failed {
				return m, nil
			}
			if m.current == screenOSUpdate {
				m.current = screenUpdateVersions
				m.osUpdate.Pipeline = pipeline.Model{}
				return m, nil
			}
			if m.current == screenOSUpdateConfirm {
				m.current = screenUpdateVersions
				return m, nil
			}
			if m.current == screenPowerApply && !m.power.Pipeline.Done && !m.power.Pipeline.Failed {
				return m, nil
			}
			if m.current == screenPowerApply {
				// In practice, this happens only on Failed. A successful
				// reboot stops this process with the host before the
				// operator can press Esc (see screens.PowerModel.ViewApply).
				// Go back to the screen that started this action, like
				// screenPowerConfirm above.
				m.current = m.powerConfirmOrigin
				m.power.Pipeline = pipeline.Model{}
				return m, nil
			}
			if m.current == screenPowerConfirm {
				// Cancel back to the screen that opened this confirm. That
				// is usually the power options list, but the "press r to
				// reboot" shortcut after an OS update also comes here
				// directly. See the doc comment of powerConfirmOrigin.
				m.current = m.powerConfirmOrigin
				m.power = m.power.ClearConfirm()
				return m, nil
			}
			if m.current == screenPowerOptions {
				m.current = screenMenu
				m.power = m.power.Reset()
				return m, nil
			}
			if m.current == screenStabilizerSettingsApply && !m.stabilizerSettings.Pipeline.Done {
				return m, nil
			}
			if m.current == screenStabilizerSettingsApply {
				// Done, with success or failure. Go back to Settings, which
				// already shows the result: the local update on success, and
				// no change on failure (see stepDoneMsg above).
				m.current = screenSettings
				m.stabilizerSettings.Pipeline = pipeline.Model{}
				return m, nil
			}
			if m.current == screenStabilizerSettingsConfirm {
				// Cancel back to Settings. This is a usual row there (see
				// screens.SettingsModel.Rows), not a separate screen.
				m.current = screenSettings
				m.stabilizerSettings = m.stabilizerSettings.ClearConfirm()
				return m, nil
			}
			if m.current == screenStabilizerVersionApply && !m.stabilizerVersion.Pipeline.Done {
				return m, nil
			}
			if m.current == screenStabilizerVersionApply {
				// Done, with success or failure. Go back to the Update
				// screen, which opened this flow (see the special case for
				// versions.aileron above). Do not go to Settings, unlike the
				// settings flow above.
				m.current = screenUpdateVersions
				m.stabilizerVersion.Pipeline = pipeline.Model{}
				return m, nil
			}
			if m.current == screenStabilizerVersionConfirm {
				// Cancel back to Update. The version came from a picker (see
				// the special case for versions.aileron above), so there is
				// nothing to type again.
				m.current = screenUpdateVersions
				m.stabilizerVersion = m.stabilizerVersion.ClearConfirm()
				return m, nil
			}
			if m.current == screenSettings && m.settings.Picking {
				m.settings.Picking = false
				m.settingsError = ""
				return m, nil
			}
			if m.current == screenSettings && m.settings.Editing {
				m.settings.Editing = false
				m.settingsError = ""
				m.settings.Input.Blur()
				return m, nil
			}
			if m.current == screenUpdateVersions && m.update.Picking {
				m.update.Picking = false
				m.settingsError = ""
				return m, nil
			}
			if m.current == screenPasswordChange && m.password.ConfirmFocus {
				// Step back to the new-password field, not to the general
				// reset below. Thus a mismatch found at confirm can be fixed
				// without leaving the flow. Clear the confirm value, because
				// it was validated only against the earlier new-password
				// value.
				m.password.ConfirmInput.SetValue("")
				m.password.ConfirmInput.Blur()
				m.password.NewInput.CursorEnd()
				m.password.NewInput.Focus()
				m.password.ConfirmFocus = false
				m.password.Error = ""
				return m, nil
			}
			if m.current == screenInstallConfirm {
				// Cancel back to the screen where the operator pressed Apply
				// (Settings or Update, see installConfirmOrigin), not out to
				// the main menu.
				m.current = m.installConfirmOrigin
				m.install = m.install.Reset()
				return m, nil
			}
			if m.current == screenUpdateConfirm {
				// Cancel back to the Update screen, not out to the main
				// menu, for the same reason as screenInstallConfirm above.
				m.current = screenUpdateVersions
				m.update = m.update.ClearConfirm()
				return m, nil
			}
			m.current = screenMenu
			m.menu = m.menu.Reset()
			m.installConfirmOrigin = screenMenu
			m.settings = m.settings.Reset()
			m.settingsSaving = false
			m.settings.Picking = false
			m.settings.PickCursor = 0
			m.settings.PickScroll = 0
			m.settingsError = ""
			m.settings.Input.SetValue("")
			m.settings.Input.Blur()
			m.install = m.install.Reset()
			m.update = m.update.Reset()
			m.password = m.password.Reset()
			m.hostname = m.hostname.Reset()
			m.hostnameChangeForUpdate = false
			m.stabilizerAdopt = m.stabilizerAdopt.Reset()
			stabilizer.ClearPendingSecrets()
			// Do not clear stabilizerSettingsState here. It is cached live
			// cluster data for the Settings display, like
			// cachedStabilizerDetected and cachedAileronVersions. It is not
			// temporary state of one flow.
			m.stabilizerSettings = m.stabilizerSettings.Reset()
			m.stabilizerVersion = m.stabilizerVersion.Reset()
			m.osUpdate.Pipeline = pipeline.Model{}
			m.power = m.power.Reset()
			return m, tea.Batch(fetchServiceStatusesCmd(m.cfg), fetchHostStatsCmd(m.cfg, m.prevCPUSample))

		case tea.KeyUp:
			// When Editing is true and Picking is false, the code continues
			// (no return), so the arrow key still gets to Input through the
			// forwarding block below.
			if m.current == screenSettings && (m.settings.Picking || !m.settings.Editing) {
				m.settings = m.settings.Up(m.cfg, m.cachedStabilizerDetected, m.settingsVisibleRows())
				return m, nil
			}
			if m.current == screenUpdateVersions {
				m.update = m.update.Up(m.updateVisibleRows())
				return m, nil
			}
			if m.current == screenMenu {
				m.menu = m.menu.Up()
				return m, nil
			}
			if m.current == screenPowerOptions {
				m.power = m.power.Up()
				return m, nil
			}

		case tea.KeyDown:
			// The same note about continuing applies as for tea.KeyUp above.
			if m.current == screenSettings && (m.settings.Picking || !m.settings.Editing) {
				m.settings = m.settings.Down(m.cfg, m.cachedStabilizerDetected, m.settingsVisibleRows())
				return m, nil
			}
			if m.current == screenUpdateVersions {
				m.update = m.update.Down(m.updateVisibleRows())
				return m, nil
			}
			if m.current == screenMenu {
				m.menu = m.menu.Down()
				return m, nil
			}
			if m.current == screenPowerOptions {
				m.power = m.power.Down()
				return m, nil
			}

		case tea.KeyLeft, tea.KeyRight:
			// ← and → move between the "This machine" and "Cluster" columns
			// of the Update screen. Other screens do not use them, so the
			// keys continue with no change, for example into a focused text
			// input.
			if m.current == screenUpdateVersions {
				if msg.Type == tea.KeyLeft {
					m.update = m.update.Left(m.updateVisibleRows())
				} else {
					m.update = m.update.Right(m.updateVisibleRows())
				}
				return m, nil
			}

		case tea.KeyEnter:
			if m.current == screenMenu {
				// If typed input is not empty, it always wins over the ↑/↓
				// cursor. See showCursor in screens.MenuModel.ViewHome.
				typed := m.menu.Input
				if typed == "" {
					typed = screens.MenuOrder[m.menu.Cursor]
				}
				if label, ok := screens.ResolveInput(typed); ok {
					m.menu.Input = ""
					switch label {
					case "power options":
						m.current = screenPowerOptions
						m.power = m.power.Reset()
						return m, nil
					case "configure":
						if !m.cfg.System.HostnameDeclared && hostname.HostnameIsDefault() && !hostnameLocked() {
							// The hostname is not set, is still the default,
							// and the install did not lock it
							// (hostnameLocked in hostname.go). Force it
							// before Settings. This check comes before the
							// password check below (see the order in
							// initialModel).
							m.current = screenHostnameChange
							m.hostname.Error = ""
							m.hostnameChangeForUpdate = false
							m.hostname.Input.Focus()
							return m, nil
						}
						if m.cfg.System.PasswordChanged && m.cfg.System.RootLocked {
							m.current = screenSettings
							// Start on the first real field row. Apply is in
							// its own fixed footer below the table (see
							// SettingsModel.ScrollCursor), not at the top of
							// the row list.
							m.settings = m.settings.Reset()
							m.settingsError = ""
							return m, nil
						}
						// The password is not confirmed as changed from the
						// default, or root is still unlocked on a node from
						// an older image. Check it before Settings. If the
						// password is still the default, force a change,
						// then lock root.
						m.current = screenPasswordCheck
						m.password.Error = ""
						return m, checkPasswordChangedCmd()
					case "shell":
						m.shellMode = true
						return m, tea.Quit
					case "k9s":
						m.k9sMode = true
						return m, tea.Quit
					case "update":
						if !m.cfg.System.HostnameDeclared && hostname.HostnameIsDefault() && !hostnameLocked() {
							// "update" can also start the install pipeline
							// (Apply upgrades runs installSteps again)
							// without a visit to "configure". The reason to
							// force the hostname before the install is the
							// same as for "configure" above. But after the
							// hostname is set, the flow continues here and
							// not in Settings (see hostnameChangeForUpdate).
							m.current = screenHostnameChange
							m.hostname.Error = ""
							m.hostnameChangeForUpdate = true
							m.hostname.Input.Focus()
							return m, nil
						}
						// Open screenUpdateVersions, not the
						// ruddervirt-setup check directly. That check is
						// only the first row there, next to the component
						// versions that are not in Settings. Thus all
						// upgrades happen from one place (see
						// screens.UpdateRows).
						m.current = screenUpdateVersions
						m.update = m.update.Reset()
						m.settingsSaving = false
						m.settingsError = ""
						return m, nil
					default:
						m.menu.Result = label
						m.current = screenResult
					}
				} else {
					m.menu.Input = ""
				}
			} else if m.current == screenUpdateConfirm {
				if strings.EqualFold(strings.TrimSpace(m.update.ConfirmInput.Value()), "yes") {
					m.current = screenUpdate
					m.update.ConfirmInput.Blur()
					selfupdate.SetPending(m.update.LatestVersion, m.update.BinaryURL, m.update.ChecksumHex)
					pl, cmd := pipeline.New(selfupdate.UpdateSteps, m.cfg)
					m.update.Pipeline = pl
					return m, cmd
				}
				m.update.ConfirmError = `Type "yes" to proceed, or Esc to cancel.`
			} else if m.current == screenOSUpdateConfirm {
				// Enter continues past the auto-update notice (see
				// IsOSUpdate above). No "yes" check is necessary. It starts
				// the same pipeline as the path with no notice.
				m.current = screenOSUpdate
				pl, cmd := pipeline.New(osupdate.OSUpdateSteps, m.cfg)
				m.osUpdate.Pipeline = pl
				return m, cmd
			} else if m.current == screenPowerOptions {
				switch screens.PowerOrder[m.power.Cursor] {
				case "Disconnect":
					// This is the same as the old "logout" menu item. It
					// only ends this TUI session, and there is nothing to
					// confirm.
					return m, tea.Quit
				case "Reboot":
					m.powerConfirmOrigin = screenPowerOptions
					m.current = screenPowerConfirm
					m.power.ConfirmInput.Focus()
					return m, nil
				}
			} else if m.current == screenPowerConfirm {
				if strings.EqualFold(strings.TrimSpace(m.power.ConfirmInput.Value()), "yes") {
					m.current = screenPowerApply
					m.power.ConfirmInput.Blur()
					pl, cmd := pipeline.New(power.RebootSteps, m.cfg)
					m.power.Pipeline = pl
					return m, cmd
				}
				m.power.ConfirmError = `Type "yes" to reboot, or Esc to cancel.`
			} else if m.current == screenInstallConfirm {
				if strings.EqualFold(strings.TrimSpace(m.install.ConfirmInput.Value()), "yes") {
					m.current = screenInstall
					m.install.ConfirmInput.Blur()
					pl, cmd := pipeline.New(installSteps, m.installCfg())
					m.install.Pipeline = pl
					return m, cmd
				}
				m.install.ConfirmError = `Type "yes" to proceed, or Esc to cancel.`
			} else if m.current == screenSettings {
				if m.settings.Picking {
					row := m.settings.Rows(m.cfg, m.cachedStabilizerDetected)[m.settings.Cursor]
					if row.StabilizerDef != nil {
						def := *row.StabilizerDef
						chosen := m.settings.PickOptions[m.settings.PickCursor]
						value, current, err := resolveStabilizerSettingChange(m.stabilizerSettingsState, def, chosen)
						if err != nil {
							m.settingsError = err.Error()
							return m, nil
						}
						m.settings.Picking = false
						if current != nil && settings.StabilizerSettingValuesEqual(def, value, current) {
							m.settingsError = fmt.Sprintf("%s is already %s - no change", def.Key, settings.FormatStabilizerSettingValue(def, value))
							return m, nil
						}
						m.stabilizerSettings.PendingDef = def
						m.stabilizerSettings.PendingValue = value
						m.stabilizerSettings.PendingCurrent = current
						m.current = screenStabilizerSettingsConfirm
						m.stabilizerSettings.ConfirmInput.SetValue("")
						m.stabilizerSettings.ConfirmInput.Focus()
						m.stabilizerSettings.ConfirmError = ""
						m.settingsError = ""
						return m, nil
					}
					field := row.Field
					chosen := m.settings.PickOptions[m.settings.PickCursor]
					if err := field.Set(&m.cfg, chosen); err != nil {
						m.settingsError = err.Error()
						return m, nil
					}
					m.markOperatorSelected(field.Key)
					m.settings.Picking = false
					m.settingsSaving = true
					m.settingsError = ""
					return m, saveSettingCmd(m.cfg)
				}
				rows := m.settings.Rows(m.cfg, m.cachedStabilizerDetected)
				if m.settings.Cursor == len(rows) {
					// Apply is the fixed footer below the table, one cursor
					// position after the last real row (see
					// SettingsModel.ScrollCursor).
					//
					// This is a second check. "configure" already forces
					// screenHostnameChange before Settings opens. But also
					// check the install trigger, in case Settings opened in
					// another way. The install must never start without a
					// set hostname (hostnameLocked in hostname.go).
					if !m.cfg.System.HostnameDeclared && hostname.HostnameIsDefault() && !hostnameLocked() {
						m.current = screenHostnameChange
						m.hostname.Error = ""
						m.hostnameChangeForUpdate = false
						m.hostname.Input.Focus()
						return m, nil
					}
					if err := network.ResolveNetworkForInstall(&m.cfg.Network); err != nil {
						m.settingsError = err.Error()
						return m, nil
					}
					m.current = screenInstallPlanning
					m.installConfirmOrigin = screenSettings
					m.install.PlanLines = nil
					return m, computeInstallPlanCmd(m.installCfg())
				}
				row := rows[m.settings.Cursor]
				if row.IsStabilizerAction {
					// First make sure that aileron is installed and running.
					// An adoption with an aileron that is missing or
					// unhealthy changes the ownership of resources that do
					// not really exist. Only then go to the coordination
					// warning (selfhosted@ruddervirt.com must give the
					// secrets first).
					m.current = screenStabilizerAileronCheck
					m.settingsError = ""
					m.stabilizerAdopt.Error = ""
					return m, checkAileronReadyCmd(kubectlBinPath)
				}
				if row.StabilizerDef != nil {
					// This row comes from the live cluster, not from
					// config.Config. It is handled separately from field.Get
					// and field.Set below. But it uses the same
					// settings.Picking, Editing, Input, and PickOptions
					// fields as each row from config.Config, so it is a
					// usual row in the table.
					//
					// The confirm of Picking is handled earlier (the `if
					// m.settings.Picking` branch above always returns). Only
					// the confirm of Editing needs handling here, because
					// the second Enter press of an edit comes through this
					// same row dispatch.
					def := *row.StabilizerDef
					state := m.stabilizerSettingsState
					if m.settings.Editing {
						if state == nil {
							m.settingsError = "stabilizer settings are still loading - try again in a moment"
							return m, nil
						}
						value, current, err := resolveStabilizerSettingChange(state, def, m.settings.Input.Value())
						if err != nil {
							m.settingsError = err.Error()
							return m, nil
						}
						m.settings.Editing = false
						m.settings.Input.Blur()
						if current != nil && settings.StabilizerSettingValuesEqual(def, value, current) {
							m.settingsError = fmt.Sprintf("%s is already %s - no change", def.Key, settings.FormatStabilizerSettingValue(def, value))
							return m, nil
						}
						m.stabilizerSettings.PendingDef = def
						m.stabilizerSettings.PendingValue = value
						m.stabilizerSettings.PendingCurrent = current
						m.current = screenStabilizerSettingsConfirm
						m.stabilizerSettings.ConfirmInput.SetValue("")
						m.stabilizerSettings.ConfirmInput.Focus()
						m.stabilizerSettings.ConfirmError = ""
						m.settingsError = ""
						return m, nil
					}
					if state == nil {
						m.settingsError = "stabilizer settings are still loading - try again in a moment"
						return m, nil
					}
					if state.JobActive {
						m.settingsError = fmt.Sprintf("a stabilizer release operation is already running (job helm-install-%s). Wait until it finishes, then try again", state.HelmChartName)
						return m, nil
					}
					if _, _, editable := stabilizerSettingRowDisplay(def, state); !editable {
						m.settingsError = fmt.Sprintf("%s can't be changed right now", def.Key)
						return m, nil
					}
					m.settingsError = ""
					if def.Type == settings.StabilizerSettingBool {
						m.settings.PickOptions = []string{"true", "false"}
						m.settings.PickCursor = 0
						if appliedRaw, ok := state.AppliedEnv[def.Env]; ok {
							for i, o := range m.settings.PickOptions {
								if strings.EqualFold(o, appliedRaw) {
									m.settings.PickCursor = i
									break
								}
							}
						}
						m.settings.Picking = true
						return m, nil
					}
					m.settings.Input.SetValue(state.AppliedEnv[def.Env])
					m.settings.Input.CursorEnd()
					m.settings.Input.Focus()
					m.settings.Editing = true
					return m, nil
				}
				if row.IsNetworkToggle {
					m.settings.ShowNetwork = !m.settings.ShowNetwork
					return m, nil
				}
				if row.IsToggle {
					// The position of this row never changes when it opens
					// or closes, because an open toggle only adds rows after
					// it. The cursor does not move.
					m.settings.ShowAdvanced = !m.settings.ShowAdvanced
					return m, nil
				}
				field := row.Field
				versions := m.versionCache()
				if field.Locked != nil {
					if locked, reason := field.Locked(&m.cfg, versions); locked {
						m.settingsError = reason
						return m, nil
					}
				}
				if field.Options != nil {
					options := field.Options(&m.cfg, versions)
					if len(options) == 0 {
						return m, nil // Nothing to select yet: still fetching, or nothing found.
					}
					m.settings.PickOptions = options
					m.settings.PickCursor = 0
					if current := field.Get(&m.cfg); current != "" {
						for i, o := range options {
							if o == current {
								m.settings.PickCursor = i
								break
							}
						}
					}
					m.settings.PickScroll = clampScroll(0, m.settings.PickCursor, m.settingsVisibleRows())
					m.settings.Picking = true
					m.settingsError = ""
					return m, nil
				}
				if m.settings.Editing {
					if err := field.Set(&m.cfg, m.settings.Input.Value()); err != nil {
						m.settingsError = err.Error()
						return m, nil
					}
					m.markOperatorSelected(field.Key)
					m.settings.Editing = false
					m.settingsSaving = true
					m.settingsError = ""
					m.settings.Input.Blur()
					return m, saveSettingCmd(m.cfg)
				}
				m.settings.Input.SetValue(field.Get(&m.cfg))
				m.settings.Input.CursorEnd()
				m.settings.Input.Focus()
				m.settings.Editing = true
				m.settingsError = ""
			} else if m.current == screenUpdateVersions {
				rows := screens.UpdateRows()
				if m.update.Picking {
					field := rows[m.update.Cursor].Field
					chosen := m.update.PickOptions[m.update.PickCursor]
					if field.Key == "versions.aileron" && m.cachedStabilizerDetected {
						if m.stabilizerSettingsState == nil {
							m.settingsError = "still loading stabilizer state - try again in a moment"
							return m, nil
						}
						target := strings.TrimPrefix(chosen, "v")
						patch, cleared, err := stabilizer.PlanStabilizerVersionUpgrade(m.stabilizerSettingsState, target)
						if err != nil {
							m.update.Picking = false
							m.settingsError = err.Error()
							return m, nil
						}
						m.update.Picking = false
						m.stabilizerVersion.Target = target
						m.stabilizerVersion.Patch = patch
						m.stabilizerVersion.ClearedPins = cleared
						m.current = screenStabilizerVersionConfirm
						m.stabilizerVersion.ConfirmInput.SetValue("")
						m.stabilizerVersion.ConfirmInput.Focus()
						m.stabilizerVersion.ConfirmError = ""
						m.settingsError = ""
						return m, nil
					}
					if err := field.Set(&m.cfg, chosen); err != nil {
						m.settingsError = err.Error()
						return m, nil
					}
					m.markOperatorSelected(field.Key)
					m.update.Picking = false
					m.settingsSaving = true
					m.settingsError = ""
					return m, saveSettingCmd(m.cfg)
				}
				if m.update.Cursor == len(rows) {
					// Apply upgrades is the fixed footer below the table,
					// one cursor position after the last real row (see
					// screens.UpdateModel.ScrollCursor). It uses the same
					// install pipeline as the Apply of Settings.
					//
					// This is a second check, the same as for the Apply of
					// Settings above. "update" already forces
					// screenHostnameChange first, but this is the real
					// install trigger, so check here too.
					if !m.cfg.System.HostnameDeclared && hostname.HostnameIsDefault() && !hostnameLocked() {
						m.current = screenHostnameChange
						m.hostname.Error = ""
						m.hostnameChangeForUpdate = true
						m.hostname.Input.Focus()
						return m, nil
					}
					if err := network.ResolveNetworkForInstall(&m.cfg.Network); err != nil {
						m.settingsError = err.Error()
						return m, nil
					}
					m.current = screenInstallPlanning
					m.installConfirmOrigin = screenUpdateVersions
					m.install.PlanLines = nil
					return m, computeInstallPlanCmd(m.installCfg())
				}
				row := rows[m.update.Cursor]
				if row.IsSelfUpdate {
					m.current = screenUpdateChecking
					m.update.Checking = true
					m.update.CheckErr = ""
					return m, checkForUpdateCmd()
				}
				if row.IsOSUpdate {
					// There is no separate check or confirm step. This
					// applies `rpm-ostree upgrade --bypass-driver` directly
					// (osupdate.OSUpdateSteps, os_update.go). A k3s or
					// KubeVirt version change can move to an unexpected
					// version, but this cannot. rpm-ostree only moves to the
					// latest deployment on the configured stream, and the
					// change starts only after a reboot. Thus there is
					// nothing useful to confirm.
					//
					// The exception is when automatic OS package updates are
					// already on (cfg.System.AutoUpdate). Zincati already
					// does this in the background, so a notice
					// (screenOSUpdateConfirm) shows first. See
					// screens.OSUpdateModel.ViewAutoUpdateNotice.
					if m.cfg.System.AutoUpdate {
						m.current = screenOSUpdateConfirm
						return m, nil
					}
					m.current = screenOSUpdate
					pl, cmd := pipeline.New(osupdate.OSUpdateSteps, m.cfg)
					m.osUpdate.Pipeline = pl
					return m, cmd
				}
				field := row.Field
				versions := m.versionCache()
				if field.Key == "versions.aileron" && versions.StabilizerDetected {
					// After stabilizer manages Aileron, "Aileron version"
					// means the spec.version of the stabilizer chart.
					// Aileron is a subchart of it, with the same version as
					// the Aileron release tags (see
					// stabilizer.StabilizerVersionPickerOptions). The fetch
					// and the picker work like the other component-version
					// rows. The difference is that the guarded flow
					// (internal/stabilizer/upgrade.go) validates the value,
					// not a plain field.Set. The row is no longer locked.
					if m.stabilizerSettingsState == nil {
						m.settingsError = "still loading stabilizer state - try again in a moment"
						return m, nil
					}
					options := stabilizer.StabilizerVersionPickerOptions(m.cachedAileronVersions, m.stabilizerSettingsState.DeclaredVersion)
					if len(options) == 0 {
						m.settingsError = "no eligible releases fetched yet - try again in a moment"
						return m, nil // Nothing to select yet, for example still fetching.
					}
					m.update.PickOptions = options
					m.update.PickCursor = 0
					m.update.PickScroll = clampScroll(0, m.update.PickCursor, m.settingsVisibleRows())
					m.update.Picking = true
					m.settingsError = ""
					return m, nil
				}
				if field.Locked != nil {
					if locked, reason := field.Locked(&m.cfg, versions); locked {
						m.settingsError = reason
						return m, nil
					}
				}
				// Each updateScreen field uses only a picker (each
				// component-version field sets options), so there is always
				// something to open.
				options := field.Options(&m.cfg, versions)
				if len(options) == 0 {
					return m, nil // Nothing to select yet: still fetching, or nothing found.
				}
				m.update.PickOptions = options
				m.update.PickCursor = 0
				if current := field.Get(&m.cfg); current != "" {
					for i, o := range options {
						if o == current {
							m.update.PickCursor = i
							break
						}
					}
				}
				m.update.PickScroll = clampScroll(0, m.update.PickCursor, m.settingsVisibleRows())
				m.update.Picking = true
				m.settingsError = ""
			} else if m.current == screenPasswordChange {
				var cmd tea.Cmd
				m.password, cmd = m.password.Update(msg)
				return m, cmd
			} else if m.current == screenHostnameChange {
				var cmd tea.Cmd
				m.hostname, cmd = m.hostname.Update(msg)
				return m, cmd
			} else if m.current == screenStabilizerWarning {
				m.current = screenStabilizerZone
				m.stabilizerAdopt.ZoneInput.SetValue(m.cfg.Stabilizer.Zone)
				m.stabilizerAdopt.ZoneInput.CursorEnd()
				m.stabilizerAdopt.ZoneInput.Focus()
				m.stabilizerAdopt.Error = ""
				return m, nil
			} else if m.current == screenStabilizerZone {
				zone, err := stabilizer.NonEmptyField("zone name", m.stabilizerAdopt.ZoneInput.Value())
				if err != nil {
					m.stabilizerAdopt.Error = err.Error()
					return m, nil
				}
				m.cfg.Stabilizer.Zone = zone
				m.stabilizerAdopt.ZoneInput.Blur()
				// The NATS URL is fixed
				// (stabilizer.DefaultStabilizerNatsURL), and the NATS user
				// name is always the zone name. Thus neither has its own
				// input screen.
				m.current = screenStabilizerNatsPassword
				m.stabilizerAdopt.NatsPasswordInput.SetValue("")
				m.stabilizerAdopt.NatsPasswordInput.Focus()
				m.stabilizerAdopt.Error = ""
				return m, nil
			} else if m.current == screenStabilizerNatsPassword {
				if _, err := stabilizer.NonEmptyField("NATS password", m.stabilizerAdopt.NatsPasswordInput.Value()); err != nil {
					m.stabilizerAdopt.Error = err.Error()
					return m, nil
				}
				m.stabilizerAdopt.NatsPasswordInput.Blur()
				m.current = screenStabilizerNebula
				m.stabilizerAdopt.NebulaInput.SetValue("")
				m.stabilizerAdopt.NebulaInput.Focus()
				m.stabilizerAdopt.Error = ""
				return m, nil
			} else if m.current == screenStabilizerNebula {
				pathOrURL, err := stabilizer.NonEmptyField("nebula config path/URL", m.stabilizerAdopt.NebulaInput.Value())
				if err != nil {
					m.stabilizerAdopt.Error = err.Error()
					return m, nil
				}
				m.stabilizerAdopt.NebulaResolving = true
				m.stabilizerAdopt.Error = ""
				return m, resolveNebulaConfigCmd(pathOrURL)
			} else if m.current == screenStabilizerConfirm {
				if strings.EqualFold(strings.TrimSpace(m.stabilizerAdopt.ConfirmInput.Value()), "yes") {
					// The NATS URL and user name are fixed. See
					// screenStabilizerZone above.
					m.cfg.Stabilizer.NatsURL = stabilizer.DefaultStabilizerNatsURL
					natsUser := m.cfg.Stabilizer.Zone
					natsPassword := m.stabilizerAdopt.NatsPasswordInput.Value()
					stabilizer.SetPendingSecrets(natsUser, natsPassword, m.stabilizerAdopt.NebulaContent)
					m.cfg.Stabilizer.Version = versionspkg.DefaultStabilizerVersion
					m.current = screenStabilizerAdopt
					m.stabilizerAdopt.ConfirmInput.Blur()
					m.stabilizerAdopt.NatsPasswordInput.SetValue("")
					m.stabilizerAdopt.NatsPasswordInput.Blur()
					m.stabilizerAdopt.NebulaInput.SetValue("")
					m.stabilizerAdopt.NebulaInput.Blur()
					m.stabilizerAdopt.NebulaContent = ""
					pl, cmd := pipeline.New(stabilizer.AdoptSteps, m.cfg)
					m.stabilizerAdopt.Pipeline = pl
					return m, tea.Batch(saveSettingCmd(m.cfg), cmd)
				}
				m.stabilizerAdopt.ConfirmError = `Type "yes" to proceed, or Esc to cancel.`
			} else if m.current == screenStabilizerSettingsConfirm {
				if strings.EqualFold(strings.TrimSpace(m.stabilizerSettings.ConfirmInput.Value()), "yes") {
					if m.stabilizerSettingsState == nil {
						return m, nil
					}
					m.stabilizerSettings.ConfirmInput.Blur()
					steps := stabilizerSettingsApplySteps(
						m.stabilizerSettingsState.HelmChartNamespace, m.stabilizerSettingsState.HelmChartName,
						m.stabilizerSettings.PendingDef, m.stabilizerSettings.PendingValue)
					pl, cmd := pipeline.New(steps, m.cfg)
					m.stabilizerSettings.Pipeline = pl
					m.current = screenStabilizerSettingsApply
					return m, cmd
				}
				m.stabilizerSettings.ConfirmError = `Type "yes" to proceed, or Esc to cancel.`
			} else if m.current == screenStabilizerVersionConfirm {
				if strings.EqualFold(strings.TrimSpace(m.stabilizerVersion.ConfirmInput.Value()), "yes") {
					if m.stabilizerSettingsState == nil {
						return m, nil
					}
					m.stabilizerVersion.ConfirmInput.Blur()
					steps := stabilizerVersionApplySteps(
						m.stabilizerSettingsState.HelmChartNamespace, m.stabilizerSettingsState.HelmChartName,
						m.stabilizerVersion.Patch, m.stabilizerVersion.Target)
					pl, cmd := pipeline.New(steps, m.cfg)
					m.stabilizerVersion.Pipeline = pl
					m.current = screenStabilizerVersionApply
					return m, cmd
				}
				m.stabilizerVersion.ConfirmError = `Type "yes" to proceed, or Esc to cancel.`
			}
			return m, nil

		case tea.KeyBackspace:
			if m.current == screenMenu && len(m.menu.Input) > 0 {
				m.menu = m.menu.Backspace()
				return m, nil
			}

		case tea.KeyRunes:
			// This is the "press r to reboot" shortcut after a successful OS
			// Packages update (see the done text of
			// screens.OSUpdateModel.View). It uses the confirm and apply
			// flow of the power options for the reboot, and not a separate
			// flow. Thus there is exactly one reboot implementation. See the
			// doc comment of powerConfirmOrigin for the Esc-back detail that
			// comes with this.
			if m.current == screenOSUpdate && m.osUpdate.Pipeline.Done && strings.EqualFold(msg.String(), "r") {
				m.powerConfirmOrigin = screenOSUpdate
				m.current = screenPowerConfirm
				m.power.ConfirmInput.Focus()
				return m, nil
			}
		}
	}

	if m.current == screenSettings && m.settings.Editing {
		var cmd tea.Cmd
		m.settings, cmd = m.settings.Update(msg)
		return m, cmd
	}

	if m.current == screenInstallConfirm {
		var cmd tea.Cmd
		m.install, cmd = m.install.Update(msg)
		return m, cmd
	}

	if m.current == screenUpdateConfirm {
		var cmd tea.Cmd
		m.update, cmd = m.update.Update(msg)
		return m, cmd
	}

	if m.current == screenPasswordChange {
		var cmd tea.Cmd
		m.password, cmd = m.password.Update(msg)
		return m, cmd
	}

	if m.current == screenHostnameChange {
		var cmd tea.Cmd
		m.hostname, cmd = m.hostname.Update(msg)
		return m, cmd
	}

	if m.current == screenStabilizerZone {
		var cmd tea.Cmd
		m.stabilizerAdopt.ZoneInput, cmd = m.stabilizerAdopt.ZoneInput.Update(msg)
		return m, cmd
	}

	if m.current == screenStabilizerNatsPassword {
		var cmd tea.Cmd
		m.stabilizerAdopt.NatsPasswordInput, cmd = m.stabilizerAdopt.NatsPasswordInput.Update(msg)
		return m, cmd
	}

	if m.current == screenStabilizerNebula {
		var cmd tea.Cmd
		m.stabilizerAdopt.NebulaInput, cmd = m.stabilizerAdopt.NebulaInput.Update(msg)
		return m, cmd
	}

	if m.current == screenStabilizerConfirm {
		var cmd tea.Cmd
		m.stabilizerAdopt.ConfirmInput, cmd = m.stabilizerAdopt.ConfirmInput.Update(msg)
		return m, cmd
	}

	if m.current == screenStabilizerSettingsConfirm {
		var cmd tea.Cmd
		m.stabilizerSettings.ConfirmInput, cmd = m.stabilizerSettings.ConfirmInput.Update(msg)
		return m, cmd
	}

	if m.current == screenStabilizerVersionConfirm {
		var cmd tea.Cmd
		m.stabilizerVersion.ConfirmInput, cmd = m.stabilizerVersion.ConfirmInput.Update(msg)
		return m, cmd
	}

	if m.current == screenPowerConfirm {
		var cmd tea.Cmd
		m.power.ConfirmInput, cmd = m.power.ConfirmInput.Update(msg)
		return m, cmd
	}

	if m.current == screenMenu {
		if keyMsg, ok := msg.(tea.KeyMsg); ok {
			if keyMsg.Type == tea.KeyRunes {
				m.menu = m.menu.TypeRune(keyMsg.String())
			}
		}
	}

	return m, nil
}

// runningPipeline returns the step pipeline of the current screen if a step
// is running, and nil if not. It is the one place that knows which screen
// owns which pipeline, for the Esc abort and the Ctrl+C handling above. It
// returns a pointer into m, so callers can update the pipeline in place.
func (m *model) runningPipeline() *pipeline.Model {
	var p *pipeline.Model
	switch m.current {
	case screenInstall:
		p = &m.install.Pipeline
	case screenUpdate:
		p = &m.update.Pipeline
	case screenOSUpdate:
		p = &m.osUpdate.Pipeline
	case screenPowerApply:
		p = &m.power.Pipeline
	case screenStabilizerAdopt:
		p = &m.stabilizerAdopt.Pipeline
	case screenStabilizerSettingsApply:
		p = &m.stabilizerSettings.Pipeline
	case screenStabilizerVersionApply:
		p = &m.stabilizerVersion.Pipeline
	}
	if p == nil || !p.Running() {
		return nil
	}
	return p
}
