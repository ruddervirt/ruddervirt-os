// SPDX-License-Identifier: GPL-3.0-only

package main

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	tea "github.com/charmbracelet/bubbletea"

	"ruddervirt-setup/internal/config"
	execpkg "ruddervirt-setup/internal/exec"
	"ruddervirt-setup/internal/selfupdate"
	"ruddervirt-setup/internal/stabilizer/settings"
	"ruddervirt-setup/internal/tui"
)

func main() {
	// Non-interactive subcommands are checked first. `ruddervirt-setup
	// settings ...` (see internal/stabilizer/settings/cli.go) runs directly
	// over SSH and does not use the TUI branch of ruddervirt-shell.sh. It
	// needs no TUI, no RUDDERVIRT_SHELL, and no self-update loop.
	if len(os.Args) > 1 && os.Args[1] == "settings" {
		os.Exit(settings.RunSettingsCLI(os.Args[2:]))
	}
	// The same applies to the non-interactive self-update (for Ansible and
	// similar tools). See internal/selfupdate/cli.go.
	if len(os.Args) > 1 && os.Args[1] == selfupdate.UpdateFlag {
		os.Exit(selfupdate.RunUpdateCLI(os.Args[2:]))
	}

	// RUDDERVIRT_SHELL tells ruddervirt-shell.sh not to start this menu
	// again when a login shell starts in one of the runShell() sessions
	// below.
	os.Setenv("RUDDERVIRT_SHELL", "1")

	opts := tui.ProgramOptions()
	firstRun := true
	for {
		im := initialModel()
		if !firstRun && (im.current == screenPasswordCheck || im.current == screenHostnameChange) {
			// initialModel forces these flows while they are still open.
			// That is correct on the first launch. But this loop makes a new
			// model after each k9s or shell session, and an operator can
			// postpone one of these flows without finishing it. The flow is
			// then still open, and the operator goes directly back into it
			// each time. Thus open the menu here. "configure" and "update"
			// still check again and ask when necessary.
			im.current = screenMenu
		}
		firstRun = false

		p := tea.NewProgram(im, opts...)
		m, err := p.Run()
		// Ctrl+C during a step aborted it (see tea.KeyCtrlC in app.go). Give
		// the commands that got SIGTERM time to exit, so no install command
		// stays orphaned after the menu closes.
		if execpkg.Aborted() && !execpkg.WaitForAbortedCommands(15*time.Second) {
			fmt.Println("Warning: A step command did not stop in 15 seconds. It is possibly still running.")
		}
		if err != nil {
			fmt.Printf("Error: %v\n", err)
			os.Exit(1)
		}

		switch fm := m.(model); {
		case fm.shellMode:
			runShell()
		case fm.k9sMode:
			runK9s()
		case fm.update.Installed:
			// main() ignores os.Args, so an exec with the same argv is safe.
			// It gives control directly to the new binary, and the admin
			// does not need to log in again.
			exe := selfupdate.InstalledBinaryPath
			fmt.Println("\nUpdate installed. Restarting into the new version...")
			if err := syscall.Exec(exe, os.Args, os.Environ()); err != nil {
				fmt.Printf("Could not restart %s: %v\n", exe, err)
				fmt.Println("The update is installed. It starts at your next login.")
			}
		default:
			return
		}
	}
}

// runShell starts an interactive bash login shell as a child process, not
// with syscall.Exec. Thus, when the shell exits, control goes back to main,
// and the loop shows the menu again. The session does not end.
func runShell() {
	fmt.Println("\nYou are exiting to a bash shell. Type \"exit\" or press ctrl+d to return to the menu.")
	cmd := exec.Command("/bin/bash", "-l")
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	// An exit code that is not zero (for example, after a failed last
	// command) is not an error here. Go back to the menu in both cases.
	_ = cmd.Run()
}

// runK9s starts k9s as a child process, like runShell. It gives an explicit
// --kubeconfig, because k9s has no built-in default for
// /etc/rancher/k3s/k3s.yaml, unlike `k3s kubectl`. KUBECONFIG also does not
// get through the sudo wrapper of exec.RunPrivileged.
//
// -A (all namespaces) fixes the "k9s is empty" problem. The default
// namespace of k9s is the namespace of the kubeconfig context, usually
// "default", which usually has nothing running. All workloads are in
// kube-system, kubevirt, rook-ceph, and other namespaces.
// ensureK9sViewsConfig works with -A and sorts the list by namespace, not in
// the default order of k9s.
func runK9s() {
	ensureK9sViewsConfig()
	fmt.Println("\nLaunching k9s. Press ctrl+c or type \":quit\" to return to the menu.")
	// Make the command directly, not through exec.RunPrivileged or
	// DefaultRunner. k9s needs a live *exec.Cmd to pass the interactive TTY
	// through, and the CommandRunner shape, which buffers output for fakes,
	// does not support that.
	name, args := execpkg.SudoArgs(true, "k9s", "--kubeconfig", "/etc/rancher/k3s/k3s.yaml", "-A")
	cmd := exec.Command(name, args...)
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	_ = cmd.Run()
}

// k9sViewsConfigPath is the view and sort configuration file of k9s for each
// resource ($XDG_CONFIG_HOME/k9s/views.yaml). runK9s starts k9s as root
// through sudo, which resets HOME. Thus this is the configuration directory
// of root, not of the admin user.
const k9sViewsConfigPath = "/root/.config/k9s/views.yaml"

// k9sViewsConfig sorts the pod view, which k9s shows at launch, by
// namespace. Schema:
// https://github.com/derailed/k9s/blob/master/internal/config/views.go.
const k9sViewsConfig = `views:
  v1/pods:
    sortColumn: NAMESPACE:asc
`

// ensureK9sViewsConfig writes k9sViewsConfig only the first time that k9s
// starts. Thus it never overwrites a views.yaml that a person changed later.
func ensureK9sViewsConfig() {
	if execpkg.RunPrivileged("/usr/bin/test", "-f", k9sViewsConfigPath).Run() == nil {
		return
	}
	_ = config.WritePrivileged(k9sViewsConfigPath, []byte(k9sViewsConfig))
}
