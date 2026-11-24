// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"github.com/charmbracelet/bubbles/textinput"
	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/tui/screens"
)

// stabilizerFieldScreenInfo returns the title, label, input, and help text
// for the plain-text input screen of the "Adopt to ruddervirt.com" wizard
// that m.current is (screenStabilizerZone, screenStabilizerNatsPassword, or
// screenStabilizerNebula). It is one function, because those screens have
// the same one-field layout. Rudder Virt gives each value here. The operator
// does not choose them, so the help text names the value and does not
// describe what it does.
func stabilizerFieldScreenInfo(m model) (title, label string, input textinput.Model, help string) {
	switch m.current {
	case screenStabilizerZone:
		return "Adopt to ruddervirt.com: Zone Name", "Zone name", m.stabilizerAdopt.ZoneInput,
			"Enter the zone name that Rudder Virt gave you.\n\n"
	case screenStabilizerNatsPassword:
		return "Adopt to ruddervirt.com: NATS Password", "NATS password", m.stabilizerAdopt.NatsPasswordInput,
			"Enter the NATS password that Rudder Virt gave you.\n\n"
	case screenStabilizerNebula:
		return "Adopt to ruddervirt.com: Nebula Mesh Config", "Path or URL", m.stabilizerAdopt.NebulaInput,
			"Enter the Nebula mesh configuration that Rudder Virt gave you.\nUse a local file path or an http(s):// URL.\n\n"
	default:
		return "", "", textinput.Model{}, ""
	}
}

// settingsChromeLines is the number of lines that the Settings screen uses
// for everything around the field rows. That is the header, the footer and
// help text, the scroll indicators, the table borders and header row, and
// the fixed Apply action bar below the table. The code subtracts it from the
// terminal height to decide how many fields can show at one time.
const settingsChromeLines = 20

// settingsVisibleRows returns how many setting fields fit in the current
// terminal height. Before the first tea.WindowSizeMsg arrives, it uses a
// safe default.
func (m model) settingsVisibleRows() int {
	h := m.termHeight
	if h <= 0 {
		h = 24
	}
	visible := h - settingsChromeLines
	if visible < 1 {
		visible = 1
	}
	return visible
}

// updateVisibleRows is settingsVisibleRows for the table of
// screenUpdateVersions, minus the lines of its "This machine" and "Cluster"
// section headings (see screens.UpdateSectionChromeLines). The render and
// the scroll limit of Up and Down both use it, so the two always agree. The
// picker overlay has no headings and uses settingsVisibleRows.
func (m model) updateVisibleRows() int {
	visible := m.settingsVisibleRows() - screens.UpdateSectionChromeLines
	if visible < 1 {
		visible = 1
	}
	return visible
}

// clampScroll changes scroll so that cursor stays in the visible window.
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

// installChromeLines is like settingsChromeLines, for the install log
// screen.
const installChromeLines = 5

// installVisibleLogLines returns how many log lines fit in the current
// terminal height. Thus the view shows the end of the log, like `tail -f`,
// and does not print lines that the terminal cannot show.
func (m model) installVisibleLogLines() int {
	h := m.termHeight
	if h <= 0 {
		h = 24
	}
	visible := h - installChromeLines
	if visible < 1 {
		visible = 1
	}
	return visible
}

func (m model) View() string {
	switch m.current {

	case screenInstallPlanning:
		return m.install.ViewPlanning()

	case screenInstallConfirm:
		return m.install.ViewConfirm(installSteps, m.cachedClusterJoinTarget)

	case screenInstall:
		return m.install.ViewInstall(m.installVisibleLogLines())

	case screenResult:
		return m.menu.ViewResult()

	case screenUpdateChecking:
		return m.update.ViewChecking()

	case screenPasswordCheck:
		return m.password.ViewCheck()

	case screenPasswordChange:
		return m.password.ViewChange()

	case screenHostnameChange:
		return m.hostname.View()

	case screenStabilizerAileronCheck:
		return m.stabilizerAdopt.ViewAileronCheck()

	case screenStabilizerWarning:
		return m.stabilizerAdopt.ViewWarning()

	case screenStabilizerZone, screenStabilizerNatsPassword, screenStabilizerNebula:
		title, label, input, help := stabilizerFieldScreenInfo(m)
		return m.stabilizerAdopt.ViewField(title, label, help, input)

	case screenStabilizerPlanning:
		return m.stabilizerAdopt.ViewPlanning()

	case screenStabilizerConfirm:
		return m.stabilizerAdopt.ViewConfirm(m.cfg.Stabilizer.Zone)

	case screenStabilizerAdopt:
		return m.stabilizerAdopt.ViewAdopt(m.installVisibleLogLines())

	case screenStabilizerSettingsConfirm:
		return m.stabilizerSettings.ViewConfirm()

	case screenStabilizerSettingsApply:
		return m.stabilizerSettings.ViewApply(m.installVisibleLogLines())

	case screenStabilizerVersionConfirm:
		current := "(unset)"
		if m.stabilizerSettingsState != nil && m.stabilizerSettingsState.DeclaredVersion != "" {
			current = m.stabilizerSettingsState.DeclaredVersion
		}
		return m.stabilizerVersion.ViewConfirm(current)

	case screenStabilizerVersionApply:
		return m.stabilizerVersion.ViewApply(m.installVisibleLogLines())

	case screenUpdateConfirm:
		return m.update.ViewConfirm()

	case screenUpdate:
		return m.update.ViewRunning(m.installVisibleLogLines())

	case screenOSUpdateConfirm:
		return m.osUpdate.ViewAutoUpdateNotice()

	case screenOSUpdate:
		return m.osUpdate.View(m.installVisibleLogLines())

	case screenPowerOptions:
		return m.power.ViewOptions()

	case screenPowerConfirm:
		return m.power.ViewConfirm()

	case screenPowerApply:
		return m.power.ViewApply(m.installVisibleLogLines())

	case screenUpdateVersions:
		return m.update.ViewVersions(screens.UpdateViewParams{
			Cfg:                     m.cfg,
			Versions:                m.versionCache(),
			StabilizerSettingsState: m.stabilizerSettingsState,
			SelfUpdateAvailable:     m.cachedSelfUpdateAvailable,
			OSUpdateAvailable:       m.cachedOSUpdateAvailable,
			Error:                   m.settingsError,
			Saving:                  m.settingsSaving,
			TermWidth:               m.termWidth,
			VisibleRows:             m.updateVisibleRows(),
		})

	case screenSettings:
		return m.settings.View(screens.SettingsViewParams{
			Cfg:                     m.cfg,
			Versions:                m.versionCache(),
			StabilizerSettingsState: m.stabilizerSettingsState,
			StabilizerValue: func(d settings.StabilizerSettingDef, state *settings.StabilizerSettingsState) string {
				value, _ := stabilizerSettingListValue(d, state)
				return value
			},
			Error:       m.settingsError,
			Saving:      m.settingsSaving,
			TermWidth:   m.termWidth,
			VisibleRows: m.settingsVisibleRows(),
		})

	default:
		statusUpdatedAt := m.serviceStatusUpdatedAt
		if m.hostStatsUpdatedAt.After(statusUpdatedAt) {
			statusUpdatedAt = m.hostStatsUpdatedAt
		}
		homeURL := ""
		if config.ConfigSaved() {
			homeURL = aileronUIURL(m.cfg)
		}
		return m.menu.ViewHome(screens.HomeParams{
			TermWidth:          m.termWidth,
			StabilizerDetected: m.cachedStabilizerDetected,
			ClusterJoinTarget:  m.cachedClusterJoinTarget,
			AileronUIURL:       homeURL,
			ServiceStatuses:    m.serviceStatuses,
			HostStats:          m.hostStats,
			StatusUpdatedAt:    statusUpdatedAt,
			UpdateAvailable: screens.AnyUpdateAvailable(screens.UpdateViewParams{
				Cfg:                     m.cfg,
				Versions:                m.versionCache(),
				StabilizerSettingsState: m.stabilizerSettingsState,
				SelfUpdateAvailable:     m.cachedSelfUpdateAvailable,
				OSUpdateAvailable:       m.cachedOSUpdateAvailable,
			}),
		})
	}
}
