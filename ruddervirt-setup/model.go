// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"os"
	"time"

	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/hostname"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/network"
	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/status"
	"ruddervirt-setup/internal/tui/screens"
)

type screen int

const (
	screenMenu screen = iota
	screenResult
	screenInstall
	screenSettings
	screenInstallPlanning
	screenInstallConfirm
	screenUpdateVersions
	screenUpdateChecking
	screenUpdateConfirm
	screenUpdate
	screenOSUpdate
	screenOSUpdateConfirm
	screenPowerOptions
	screenPowerConfirm
	screenPowerApply
	screenPasswordCheck
	screenPasswordChange
	screenHostnameChange
	screenStabilizerAileronCheck
	screenStabilizerWarning
	screenStabilizerZone
	screenStabilizerNatsPassword
	screenStabilizerNebula
	screenStabilizerPlanning
	screenStabilizerConfirm
	screenStabilizerAdopt
	screenStabilizerSettingsConfirm
	screenStabilizerSettingsApply
	screenStabilizerVersionConfirm
	screenStabilizerVersionApply
)

// isStabilizerWizardScreen reports whether s is one of the screens of the
// "Adopt to ruddervirt.com" wizard before the run. The shared Esc-cancel
// handling of app.go uses it. It leaves out screenStabilizerAileronCheck and
// screenStabilizerPlanning, which are short non-interactive checks where Esc
// is blocked, like screenInstallPlanning. It also leaves out
// screenStabilizerAdopt, which has its own check and can be cancelled only
// after it is done or failed.
func isStabilizerWizardScreen(s screen) bool {
	switch s {
	case screenStabilizerWarning, screenStabilizerZone, screenStabilizerNatsPassword,
		screenStabilizerNebula, screenStabilizerConfirm:
		return true
	default:
		return false
	}
}

// stepOutputMsg and stepDoneMsg are aliases for installsteps.StepOutputMsg
// and installsteps.StepDoneMsg, not new types. Thus each existing reference
// in package main (msg.Label, msg.Err, and `case stepDoneMsg:` in app.go)
// works with no change, and there is no second message shape that does not
// match.
type stepOutputMsg = installsteps.StepOutputMsg
type stepDoneMsg = installsteps.StepDoneMsg

// installPlanMsg carries the result of computeInstallPlanCmd back into
// Update: one line for each installSteps entry, in the same order.
type installPlanMsg struct {
	lines []string
}

type settingsSavedMsg struct {
	err error
}

type model struct {
	// menu is the sub-model of the main menu and the result screen
	// (screenMenu, screenResult). See the doc comment of screens.MenuModel.
	menu    screens.MenuModel
	current screen

	// install is the sub-model of the install wizard (screenInstall,
	// screenInstallPlanning, screenInstallConfirm). See the doc comment of
	// screens.InstallModel.
	install screens.InstallModel
	// installConfirmOrigin records the screen whose Apply started
	// screenInstallPlanning and screenInstallConfirm. The Apply of Settings
	// and the Apply upgrades of the Update screen both go into this confirm
	// flow, so Esc needs to know which screen to go back to.
	installConfirmOrigin screen

	cfg config.Config
	// settings is the sub-model of the Settings screen (screenSettings). See
	// the doc comment of screens.SettingsModel. settingsSaving and
	// settingsError stay here and not on settings, because
	// screenUpdateVersions (screens.UpdateModel) also reads and writes them.
	// They are really state between groups, not local to Settings.
	settings       screens.SettingsModel
	settingsSaving bool
	settingsError  string

	// update is the sub-model of the update-versions wizard
	// (screenUpdateVersions, screenUpdateChecking, screenUpdateConfirm,
	// screenUpdate). See the doc comment of screens.UpdateModel.
	update screens.UpdateModel

	// osUpdate is the sub-model of the OS update screen (screenOSUpdate).
	// See the doc comment of screens.OSUpdateModel. The pipeline of update
	// above replaces this process and runs exec on success. An OS update
	// does not replace this process, so Esc goes back to
	// screenUpdateVersions and does not call tea.Quit.
	osUpdate screens.OSUpdateModel

	// power is the sub-model of the "power options" submenu of the main menu
	// (screenPowerOptions, screenPowerConfirm, screenPowerApply). See the
	// doc comment of screens.PowerModel. Like update above, and unlike
	// osUpdate, a successful run never comes back to this process, because
	// the host stops.
	power screens.PowerModel
	// powerConfirmOrigin records the screen that sent the operator to
	// screenPowerConfirm. That is usually screenPowerOptions (the submenu).
	// But the "press r to reboot" shortcut of screenOSUpdate after success
	// also goes there directly (see the "r" key handling in app.go). Thus
	// Esc must cancel back to the screen that the operator came from, for
	// the same reason as installConfirmOrigin above.
	powerConfirmOrigin screen

	// The forced admin password flow, which must finish before "configure"
	// opens. See checkPasswordChangedCmd in password.go.
	password screens.PasswordModel

	// The forced hostname flow, which must finish before "configure",
	// "update", and both Apply footers open (see hostnameLocked in
	// hostname.go), like the password flow above.
	hostname screens.HostnameModel
	// hostnameChangeForUpdate records which flow opened
	// screenHostnameChange, so the completion handlers
	// (screens.HostnameSetMsg and hostnameDeclaredMsg in app.go) know where
	// to continue. False continues the "configure" chain (the password
	// check, then Settings). True goes directly to screenUpdateVersions, in
	// the same way that "update" skips the password check. Each entry point
	// sets this value explicitly, so no old value stays from an earlier
	// visit.
	hostnameChangeForUpdate bool

	termWidth  int
	termHeight int

	shellMode bool
	k9sMode   bool

	// The "Services" summary of the home screen. It is nil until
	// fetchServiceStatusesCmd (status_bridge.go) reports back. It is
	// refreshed every serviceStatusRefreshInterval while the menu shows.
	// serviceStatusUpdatedAt records the time of the last refresh, for
	// "updated Xs ago".
	serviceStatuses        []status.ServiceStatus
	serviceStatusUpdatedAt time.Time

	// The "System" summary of the home screen (internal/status): the CPU,
	// memory, disk, and VM counts, refreshed at the same interval as
	// serviceStatuses above. prevCPUSample is the raw /proc/stat reading of
	// the last fetch. It is the base for the next CPU% calculation (see
	// cpuPercentBetween in internal/status). It is zero until the first
	// fetch completes, and cpuPercentBetween treats zero as "no base", not
	// 0%.
	hostStats          status.HostStats
	hostStatsUpdatedAt time.Time
	prevCPUSample      status.CPUSample

	// cachedK3sVersions and cachedAileronVersions hold the release tags that
	// fetchK3sVersions and fetchAileronVersions found, for the version
	// fields of the Update screen. Init fills them one time with
	// fetchK3sVersionsCmd and fetchAileronVersionsCmd. kube-ovn and Multus
	// need nothing like this, because their options come from the stabilizer
	// catalog (internal/components), and are not downloaded.
	cachedK3sVersions     []string
	cachedAileronVersions []string

	// cachedSelfUpdateAvailable and cachedOSUpdateAvailable are for the
	// "available" icon of the Update screen (screens.UpdateRowHasUpgrade),
	// for the two rows that are not a config.SettingField (ruddervirt-setup
	// and the OS). Init fills them one time with checkSelfUpdateAvailableCmd
	// (update.go) and checkOSUpdateAvailableCmd (os_update.go).
	cachedSelfUpdateAvailable bool
	cachedOSUpdateAvailable   bool

	// cachedStabilizerDetected tells whether a "stabilizer" HelmChart is on
	// the cluster. Init fills it one time with detectStabilizerCmd
	// (aileron_bridge.go). See the doc comment of that function for why it
	// does not refresh at intervals. The Locked functions of the Aileron
	// config.SettingFields (config.go) read it, so they do not run kubectl
	// on each render (see stabilizerLocked and stabilizerChartPresent). It
	// is fetched again after the "Adopt to ruddervirt.com" flow
	// (internal/stabilizer) finishes, so it is correct for the rest of the
	// life of the process.
	cachedStabilizerDetected bool

	// cachedClusterJoinTarget is the cluster that this node is configured to
	// join (the `server:` key of k3s), or "" when the node starts its own
	// cluster. initialModel reads it one time with k3s.NodeMembership,
	// because the answer changes only when an operator edits a configuration
	// file outside this process.
	//
	// It is only for display (the "Cluster" line of the home screen and the
	// text of the install confirm). The install pipeline reads it again in
	// each step with a privileged reader, which a render path must never
	// use. See joiningCluster in k3s_bridge.go.
	cachedClusterJoinTarget string

	// cachedClusterVersions maps a cluster-scoped config.SettingField key to
	// the version of that component that the live cluster runs. It comes
	// from fetchClusterComponentVersionsCmd in Init. For each component in
	// it, the cluster is the source of truth, not the ruddervirt-setup.yaml
	// of this node. See config.VersionCache.ClusterVersions for the reason,
	// and the clusterComponentVersionsMsg case in app.go for the merge,
	// which only raises values and writes the answer back into m.cfg.
	//
	// It is fetched one time, like cachedStabilizerDetected. The values
	// change only when a node applies an upgrade, and the apply path probes
	// the cluster itself and does not trust this cache.
	cachedClusterVersions map[string]string
	// cachedAwaitingAdoption is config.VersionCache.AwaitingAdoption, from
	// the same probe as cachedClusterVersions.
	cachedAwaitingAdoption map[string]bool
	// cachedNotAbort is config.VersionCache.NotAbort, from the same probe.
	cachedNotAbort map[string]string
	// operatorSelected holds the SettingField keys that the operator
	// changed in this session. ReconcileClusterVersions never changes them,
	// so a late cluster probe cannot undo a selection.
	operatorSelected map[string]bool

	// stabilizerAdopt is the sub-model of the "Adopt to ruddervirt.com"
	// wizard (screenStabilizerAileronCheck to screenStabilizerAdopt). It
	// opens from a new action row in Settings -> Advanced (see
	// screens.SettingsRow.IsStabilizerAction). See the doc comment of
	// screens.StabilizerAdoptModel.
	stabilizerAdopt screens.StabilizerAdoptModel

	// Stabilizer settings (settings.StabilizerSettingDefs, from
	// stabilizer-settings.yaml). After cachedStabilizerDetected is true,
	// they show as usual rows in the main Settings table (see
	// SettingsRow.StabilizerDef in screens.SettingsModel.Rows). They use the
	// same settings.Cursor, Picking, Editing, Input, and PickOptions system
	// as each config.SettingField row from config.Config. app.go checks
	// row.StabilizerDef != nil where the storage is different: the values
	// are live cluster state, not config.Config, so there is no
	// config.SettingField Get or Set.
	//
	// stabilizerSettingsState is nil until loadStabilizerSettingsStateCmd
	// (stabilizer_settings_tui.go) returns. The code fetches it only after
	// detectStabilizerCmd confirms that stabilizer is present. Thus a node
	// that never adopted stabilizer does not pay for the extra kubectl call,
	// or risk an unwanted sudo prompt, when it opens Settings.
	// screens.SettingsModel (for the rows) and screens.UpdateModel (for the
	// special case of versions.aileron) both read it (see SettingsViewParams
	// and UpdateViewParams). Thus it stays on the root Model, like
	// cachedStabilizerDetected above.
	stabilizerSettingsState *settings.StabilizerSettingsState

	// stabilizerSettings is the sub-model of screenStabilizerSettingsConfirm
	// and screenStabilizerSettingsApply: the confirm and apply flow for one
	// setting change, which opens from a usual Settings row. See the doc
	// comment of screens.StabilizerSettingsModel.
	stabilizerSettings screens.StabilizerSettingsModel

	// stabilizerVersion is the sub-model of screenStabilizerVersionConfirm
	// and screenStabilizerVersionApply: the confirm and apply flow for a
	// guarded chart-version change. It opens from the "Aileron version" row
	// of the Update screen after stabilizer is detected. Before, that row
	// had a fixed "managed by stabilizer" lock (see stabilizerLocked in
	// config.go, and the special case for versions.aileron in app.go). See
	// the doc comment of screens.StabilizerVersionModel.
	stabilizerVersion screens.StabilizerVersionModel
}

func initialModel() model {
	settingsInput := textinput.New()

	// No placeholder text. There is no color to separate placeholder text
	// from real content, so a "yes" hint can look like a confirmation that
	// the operator already typed.
	installConfirmInput := textinput.New()
	updateConfirmInput := textinput.New()

	passwordNewInput := textinput.New()
	passwordNewInput.EchoMode = textinput.EchoPassword
	passwordNewInput.EchoCharacter = '•'
	passwordConfirmInput := textinput.New()
	passwordConfirmInput.EchoMode = textinput.EchoPassword
	passwordConfirmInput.EchoCharacter = '•'

	hostnameInput := textinput.New()

	stabilizerZoneInput := textinput.New()
	stabilizerNatsPasswordInput := textinput.New()
	stabilizerNatsPasswordInput.EchoMode = textinput.EchoPassword
	stabilizerNatsPasswordInput.EchoCharacter = '•'
	stabilizerNebulaInput := textinput.New()
	stabilizerConfirmInput := textinput.New()

	stabilizerSettingsConfirmInput := textinput.New()

	stabilizerVersionConfirmInput := textinput.New()

	powerConfirmInput := textinput.New()

	cfg, _ := config.LoadConfig(config.ConfigPath)
	if cfg.Network.InterfaceName == "" {
		// Fill in the internet-facing interface, so Settings shows a useful
		// value and not an empty field. It is not saved here. It is saved
		// only if the operator accepts or edits it, or at install time
		// through network.ResolveNetworkForInstall.
		if iface, err := network.DetectDefaultInterface(); err == nil {
			cfg.Network.InterfaceName = iface
		}
	}

	// cfg.System.PasswordChanged is false only between the first boot and
	// the first visit of the operator to "configure", while the password is
	// still the public default from server.bu. Skip the home menu and go
	// directly to the password check and then Settings, so the operator does
	// not need to find "configure".
	//
	// RootLocked opens the same flow. Thus a node from an image that gave
	// root a default password goes through the lock step one time, also if
	// its admin password changed long ago. In that case, the check goes
	// directly to finalizePasswordChangeCmd, with no prompt, only the lock.
	//
	// The hostname check comes first (see hostname.go), so a new node sets a
	// hostname first, then the password, then Settings. hostnameLocked()
	// also controls it. After the install started, there is nothing safe to
	// set, so the flow goes on to the password check.
	current := screenMenu
	switch {
	case !cfg.System.HostnameDeclared && hostname.HostnameIsDefault() && !hostnameLocked():
		current = screenHostnameChange
		hostnameInput.Focus()
	case !cfg.System.PasswordChanged || !cfg.System.RootLocked:
		current = screenPasswordCheck
	}

	return model{
		current:  current,
		settings: screens.SettingsModel{Input: settingsInput},
		install:  screens.InstallModel{ConfirmInput: installConfirmInput},
		update:   screens.UpdateModel{ConfirmInput: updateConfirmInput},
		password: screens.PasswordModel{NewInput: passwordNewInput, ConfirmInput: passwordConfirmInput},
		hostname: screens.HostnameModel{Input: hostnameInput},
		stabilizerAdopt: screens.StabilizerAdoptModel{
			ZoneInput:         stabilizerZoneInput,
			NatsPasswordInput: stabilizerNatsPasswordInput,
			NebulaInput:       stabilizerNebulaInput,
			ConfirmInput:      stabilizerConfirmInput,
		},
		stabilizerSettings: screens.StabilizerSettingsModel{ConfirmInput: stabilizerSettingsConfirmInput},
		stabilizerVersion:  screens.StabilizerVersionModel{ConfirmInput: stabilizerVersionConfirmInput},
		power:              screens.PowerModel{ConfirmInput: powerConfirmInput},
		cfg:                cfg,
		// Use plain os.ReadFile, not exec.ReadFilePrivileged. initialModel
		// runs before the first draw of the TUI, where a sudo prompt is
		// unexpected and conflicts with the terminal setup of bubbletea. A
		// configuration that cannot be read only means that the home screen
		// has no "Cluster" line. The plan preview shows the problem
		// correctly (planConfigReadProblem).
		cachedClusterJoinTarget: k3s.NodeMembership(os.ReadFile).JoinServer,
		// Use this until the first tea.WindowSizeMsg arrives.
		termWidth:  80,
		termHeight: 24,
	}
}

// versionCache collects the live state of the root Model for the Options and
// Locked functions of config.SettingField. It is a method and not five
// identical struct literals in view.go and app.go. If one place leaves out a
// field, a row unlocks, or a picker is empty, on exactly one screen, with no
// message.
func (m model) versionCache() config.VersionCache {
	return config.VersionCache{
		K3s:                m.cachedK3sVersions,
		Aileron:            m.cachedAileronVersions,
		StabilizerDetected: m.cachedStabilizerDetected,
		ClusterJoinTarget:  m.cachedClusterJoinTarget,
		ClusterVersions:    m.cachedClusterVersions,
		AwaitingAdoption:   m.cachedAwaitingAdoption,
		NotAbort:           m.cachedNotAbort,
	}
}

// markOperatorSelected records that the operator changed the field key in
// this session. See operatorSelected.
func (m *model) markOperatorSelected(key string) {
	if m.operatorSelected == nil {
		m.operatorSelected = map[string]bool{}
	}
	m.operatorSelected[key] = true
}

// installCfg is the m.cfg that the install pipeline gets (both its plan and
// its steps). It is the same configuration, with the cluster-version
// snapshot of this session attached as config.Config.ClusterBaseline. Thus
// each cluster-wide step can fail and does not overwrite a version that
// changed on the cluster after the operator opened this menu (see
// clusterVersionConflict). It is attached here at launch and not stored on
// m.cfg, because several save and reload paths replace m.cfg fully and drop
// it with no message.
func (m model) installCfg() config.Config {
	cfg := m.cfg
	cfg.ClusterBaseline = m.cachedClusterVersions
	return cfg
}

func (m model) Init() tea.Cmd {
	cmds := []tea.Cmd{textinput.Blink, fetchK3sVersionsCmd(), fetchAileronVersionsCmd(), detectStabilizerCmd(), fetchServiceStatusesCmd(m.cfg), fetchHostStatsCmd(m.cfg, m.prevCPUSample), tickServiceStatusCmd(), tickServiceStatusRenderCmd(), checkSelfUpdateAvailableCmd(), checkOSUpdateAvailableCmd(), fetchClusterComponentVersionsCmd()}
	if m.current == screenPasswordCheck {
		// initialModel() starts here on the first boot. This is the same
		// command that the "configure" menu item starts.
		cmds = append(cmds, checkPasswordChangedCmd())
	}
	if !m.cfg.System.HostnameDeclared && (!hostname.HostnameIsDefault() || hostnameLocked()) {
		// Check the live hostname and lock state, not m.current ==
		// screenHostnameChange. The boot-loop override in main.go can force
		// m.current back to screenMenu when the hostname was skipped or is
		// still the default. That must not look like "already changed" here.
		//
		// This runs only when nothing safe is left to set: the hostname
		// changed outside this flow, or the install already started
		// (hostnameLocked). It records the state with no message and does
		// not force a screen that has nothing to do. The "already changed
		// outside this flow" branch in password.go has the same reason.
		cmds = append(cmds, finalizeHostnameDeclaredCmd(m.cfg))
	}
	return tea.Batch(cmds...)
}
