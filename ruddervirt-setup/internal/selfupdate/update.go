// SPDX-License-Identifier: GPL-3.0-only

// Package selfupdate holds the self-update logic of ruddervirt-setup. It
// looks on GitHub for a newer release, downloads the new binary, makes sure
// that the checksum is correct, and installs it. The name selfupdate is
// different from internal/osupdate (the update flow of the OS image). It is
// also different from the Bubble Tea Update() router in app.go, which is not
// related.
package selfupdate

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"ruddervirt-setup/internal/config"
	"ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/installsteps"
	"ruddervirt-setup/internal/k3s"
	"ruddervirt-setup/internal/versions"
)

// ruddervirtRepo is the GitHub repository that self-updates come from. The
// value is fixed in the code and never comes from the user. Thus the update
// flow only connects to one known source over HTTPS.
const ruddervirtRepo = "ruddervirt/ruddervirt-os"

// releaseBinariesBranch holds the ruddervirt-setup binaries, with one
// version folder for each release. release.yml pushes to it after each tag
// build. The binaries are not on the public Releases page, which shows only
// the installer ISO. Users never need the binary directly, and it would
// confuse them.
const releaseBinariesBranch = "release-binaries"

type GHRelease struct {
	TagName string `json:"tag_name"`
}

// SetupBinaryURL returns the raw.githubusercontent.com URL of the
// ruddervirt-setup binary for the given release tag.
func SetupBinaryURL(version string) string {
	return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/ruddervirt-setup", ruddervirtRepo, releaseBinariesBranch, version)
}

// SetupChecksumURL is like SetupBinaryURL, for the ruddervirt-setup.sha256
// file that goes with the binary.
func SetupChecksumURL(version string) string {
	return fmt.Sprintf("https://raw.githubusercontent.com/%s/%s/%s/ruddervirt-setup.sha256", ruddervirtRepo, releaseBinariesBranch, version)
}

// FetchLatestSetupRelease returns the latest GitHub release of
// ruddervirtRepo that is not a draft or a prerelease. It uses
// /releases/latest, which returns one release, so no sort or filter is
// necessary. internal/versions.FetchLatestGitHubRelease does the request,
// and internal/aileron uses it too.
func FetchLatestSetupRelease() (GHRelease, error) {
	rel, err := versions.FetchLatestGitHubRelease(ruddervirtRepo, "latest release")
	if err != nil {
		return GHRelease{}, err
	}
	if rel.TagName == "" {
		return GHRelease{}, fmt.Errorf("latest release has no tag name")
	}
	return GHRelease{TagName: rel.TagName}, nil
}

// The "vMAJOR.MINOR.PATCH" tags of this repository parse and compare the
// same as in internal/versions.ParseSemver and CompareSemver. Thus callers
// use versions.CompareSemver directly (see update.go in package main), and
// this package has no comparator of its own.

// FetchChecksumHex downloads the small ruddervirt-setup.sha256 file. It
// returns the hex digest from the first field of the file, with fields
// separated by whitespace. This is the standard `sha256sum` output format:
// "<hex>  <filename>".
func FetchChecksumHex(url string) (string, error) {
	tmp := filepath.Join(os.TempDir(), "ruddervirt-setup.sha256.tmp")
	defer os.Remove(tmp)
	if err := k3s.DownloadFile(url, tmp); err != nil {
		return "", err
	}
	data, err := os.ReadFile(tmp)
	if err != nil {
		return "", err
	}
	fields := strings.Fields(string(data))
	if len(fields) == 0 {
		return "", fmt.Errorf("empty checksum file")
	}
	return fields[0], nil
}

// sha256File returns the lowercase hex SHA256 digest of the file at path.
func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// downloadVerifiedToPrivilegedPath is like downloadToPrivilegedPath in
// internal/k3s, for callers that must make sure that a file is correct
// before they install it into a path that root owns.
//
// It downloads to a temporary file, calculates its SHA256, and compares it
// with expectedHex, with no difference between uppercase and lowercase. If
// the values do not match, it removes the temporary file and returns an
// error before any privileged mv. Thus a damaged or changed download never
// gets to destPath. It expects one flow at a time, like
// downloadToPrivilegedPath. This is correct because it runs only as a
// one-time action that the user starts, never in parallel.
func downloadVerifiedToPrivilegedPath(url, expectedHex, destPath string, mode os.FileMode) error {
	tmpPath := filepath.Join(os.TempDir(), filepath.Base(destPath))
	if err := k3s.DownloadFile(url, tmpPath); err != nil {
		return err
	}
	got, err := sha256File(tmpPath)
	if err != nil {
		os.Remove(tmpPath)
		return err
	}
	want := strings.ToLower(strings.TrimSpace(expectedHex))
	if got != want {
		os.Remove(tmpPath)
		return fmt.Errorf("checksum mismatch: got %s, want %s", got, want)
	}
	if err := os.Chmod(tmpPath, mode); err != nil {
		os.Remove(tmpPath)
		return err
	}
	if out, err := exec.RunPrivileged("/usr/bin/mv", tmpPath, destPath).CombinedOutput(); err != nil {
		return exec.WrapCmdErr(out, err)
	}
	return nil
}

// The pendingUpdate* variables carry the details of the confirmed update
// into the Run function of UpdateSteps. The signature of Run (cfg
// config.Config, ch chan<- installsteps.StepMsg) has no place for them.
// SetPending sets them immediately before LaunchStep, and nothing reads them
// in parallel. They are not exported on purpose. Never put them in
// config.Config, because that saves them to disk.
var (
	pendingUpdateVersion   string
	pendingUpdateBinaryURL string
	pendingUpdateChecksum  string
)

// SetPending records the update details that the user confirmed in the
// wizard. The Run function of UpdateSteps downloads and installs that
// update. app.go in package main calls SetPending one time, immediately
// before it starts UpdateSteps.
func SetPending(version, binaryURL, checksumHex string) {
	pendingUpdateVersion = version
	pendingUpdateBinaryURL = binaryURL
	pendingUpdateChecksum = checksumHex
}

// InstalledBinaryPath is the path of ruddervirt-setup on an installed host.
// The Update flow of the TUI and the --update-ruddervirt-setup CLI flag
// replace this file. After a TUI update, main.go runs exec on it.
const InstalledBinaryPath = "/usr/local/bin/ruddervirt-setup"

// Install downloads binaryURL, makes sure that it matches checksumHex, and
// moves it to InstalledBinaryPath. UpdateSteps (TUI) and RunUpdateCLI both
// use it.
func Install(binaryURL, checksumHex string) error {
	return downloadVerifiedToPrivilegedPath(binaryURL, checksumHex, InstalledBinaryPath, 0755)
}

const UpdateStepLabel = "Downloading and verifying ruddervirt-setup"

var UpdateSteps = []installsteps.Step{
	{
		Label: UpdateStepLabel,
		Run: func(cfg config.Config, ch chan<- installsteps.StepMsg) {
			ch <- installsteps.StepOutputMsg(fmt.Sprintf("Downloading ruddervirt-setup %s...", pendingUpdateVersion))
			if err := Install(pendingUpdateBinaryURL, pendingUpdateChecksum); err != nil {
				ch <- installsteps.StepDoneMsg{Label: UpdateStepLabel, Err: err}
				return
			}
			ch <- installsteps.StepOutputMsg("Checksum verified; ruddervirt-setup updated")
			ch <- installsteps.StepDoneMsg{Label: UpdateStepLabel}
		},
	},
}
