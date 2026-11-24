// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	tea "github.com/charmbracelet/bubbletea"
	"ruddervirt-setup/internal/selfupdate"
	"ruddervirt-setup/internal/versions"
)

// selfUpdateAvailableMsg is the result of a passive background check: is
// there a newer ruddervirt-setup release? It is only for the "available"
// icon of the Update screen (see screens.UpdateRowHasUpgrade).
// checkForUpdateCmd and updateCheckMsg below run the interactive check and
// confirm flow. This check never changes m.current, so Init() can start it
// on each launch. A failure is not an error, like fetchAileronVersionsCmd
// and fetchK3sVersionsCmd.
type selfUpdateAvailableMsg struct {
	available bool
}

func checkSelfUpdateAvailableCmd() tea.Cmd {
	return func() tea.Msg {
		rel, err := selfupdate.FetchLatestSetupRelease()
		if err != nil {
			return selfUpdateAvailableMsg{}
		}
		cmp, ok := versions.CompareSemver(rel.TagName, versions.Version)
		return selfUpdateAvailableMsg{available: ok && cmp > 0}
	}
}

// updateCheckMsg carries the result of checkForUpdateCmd back to Update().
type updateCheckMsg struct {
	latestVersion string
	binaryURL     string
	checksumHex   string
	alreadyLatest bool
	err           error
}

// checkForUpdateCmd asks GitHub for the latest ruddervirt-setup release and
// compares it with the version of the running binary. If the release is
// newer, it also downloads the checksum file. Thus selfupdate.UpdateSteps
// can use it immediately after the user confirms, with no other network
// call.
func checkForUpdateCmd() tea.Cmd {
	return func() tea.Msg {
		rel, err := selfupdate.FetchLatestSetupRelease()
		if err != nil {
			return updateCheckMsg{err: err}
		}
		if cmp, ok := versions.CompareSemver(rel.TagName, versions.Version); ok && cmp <= 0 {
			return updateCheckMsg{latestVersion: rel.TagName, alreadyLatest: true}
		}
		checksumHex, err := selfupdate.FetchChecksumHex(selfupdate.SetupChecksumURL(rel.TagName))
		if err != nil {
			return updateCheckMsg{err: err}
		}
		return updateCheckMsg{
			latestVersion: rel.TagName,
			binaryURL:     selfupdate.SetupBinaryURL(rel.TagName),
			checksumHex:   checksumHex,
		}
	}
}
