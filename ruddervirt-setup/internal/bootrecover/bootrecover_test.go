// SPDX-License-Identifier: GPL-3.0-only

package bootrecover

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fakeFiles records what a run of WriteAssets asked the fake privileged
// write and chmod functions to do.
type fakeFiles struct {
	writes []string // paths written, in order
	data   map[string]string
	chmods map[string]os.FileMode
	err    error // injected failure for the write primitive
}

func (f *fakeFiles) write(path string, data []byte) error {
	if f.err != nil {
		return f.err
	}
	if f.data == nil {
		f.data = map[string]string{}
	}
	f.writes = append(f.writes, path)
	f.data[path] = string(data)
	return nil
}

func (f *fakeFiles) chmod(path string, mode os.FileMode) error {
	if f.chmods == nil {
		f.chmods = map[string]os.FileMode{}
	}
	f.chmods[path] = mode
	return nil
}

func TestWriteAssetsWritesEveryAssetWithCorrectModes(t *testing.T) {
	f := &fakeFiles{}
	if err := WriteAssets(f.write, f.chmod); err != nil {
		t.Fatalf("WriteAssets: %v", err)
	}

	want := map[string]os.FileMode{
		"/usr/local/bin/ruddervirt-boot-recover":                    0o755, // executable script
		"/etc/systemd/system/ruddervirt-boot-recover.service":       0o644,
		"/etc/kubelet.config":                                       0o644,
		"/etc/systemd/system.conf.d/10-ruddervirt-watchdog.conf":    0o644,
		"/etc/modules-load.d/ruddervirt-watchdog.conf":              0o644,
		"/etc/systemd/system/ruddervirt-boot-recover.timer":         0o644,
		"/etc/systemd/system/ruddervirt-boot-recover-sweep.service": 0o644,
	}
	gotWrites := map[string]bool{}
	for _, p := range f.writes {
		gotWrites[p] = true
	}
	for path, mode := range want {
		if !gotWrites[path] {
			t.Errorf("asset %s was never written", path)
		}
		if m, ok := f.chmods[path]; ok && m != mode {
			t.Errorf("asset %s chmodded %o, want %o", path, m, mode)
		}
	}
	// Only the script has a mode that is not the default. All other files
	// have the default 0644 from the write function, and the code must not
	// chmod them.
	if len(f.chmods) != 1 {
		t.Errorf("chmod called on %d files (want 1, the script only)", len(f.chmods))
	}

	// The embedded script is the real file, not an empty placeholder.
	if !strings.Contains(f.data["/usr/local/bin/ruddervirt-boot-recover"], "reap_corpses") {
		t.Error("embedded recovery script looks wrong (missing reap_corpses)")
	}
	// Sweep frequency: the script must sweep again and again while the CNI
	// becomes ready, not only one time at boot. Corpses can appear at any
	// time in that period, not only in the first seconds. The reap call in
	// the loop of wait_for_cni does this. Make sure that the call is still
	// there.
	if !strings.Contains(f.data["/usr/local/bin/ruddervirt-boot-recover"], "while :; do\n    sweep_all") {
		t.Error("reaper is not looped inside wait_for_cni (corpse-burst regression risk)")
	}
	// Failed pods: the script must also remove controller-owned pods that
	// stopped with recorded exit codes after a reboot. It must not remove
	// pods that a Job owns, because a deletion resets the backoffLimit
	// count.
	script, ok := f.data["/usr/local/bin/ruddervirt-boot-recover"]
	if !ok {
		t.Fatal("script not written")
	}
	if !strings.Contains(script, "sweep_failed()") {
		t.Error("script missing the failed-phase sweep")
	}
	// Succeeded pods: the script must also remove Succeeded pods that
	// kubelet finalized after a reboot. The same rule for Job pods applies.
	if !strings.Contains(script, "sweep_completed()") {
		t.Error("script missing the completed-phase sweep")
	}
	if !strings.Contains(script, "-'!job-name'") && !strings.Contains(script, "-l '!job-name'") {
		t.Error("failed-phase sweep must exclude Job-owned pods")
	}
	// The ExecStart of the unit must be the exact path that the script is
	// written to.
	if !strings.Contains(strings.TrimSpace(f.data["/etc/systemd/system/ruddervirt-boot-recover.service"]), "ExecStart=/usr/local/bin/ruddervirt-boot-recover") {
		t.Error("unit ExecStart does not match script path")
	}
	if !strings.Contains(f.data["/etc/kubelet.config"], "shutdownGracePeriod: 120s") {
		t.Error("kubelet config missing shutdownGracePeriod 120s")
	}

	// Restart sweeps: the timer must exist, run on a schedule, and run the
	// script in --reap-only mode. The boot unit alone cannot handle k3s or
	// containerd restarts after the cluster is ready.
	timer, ok := f.data["/etc/systemd/system/ruddervirt-boot-recover.timer"]
	if !ok {
		t.Fatal("timer unit not written")
	}
	if !strings.Contains(timer, "OnUnitActiveSec=5min") {
		t.Error("timer missing repeating schedule (OnUnitActiveSec)")
	}
	sweep, ok := f.data["/etc/systemd/system/ruddervirt-boot-recover-sweep.service"]
	if !ok {
		t.Fatal("sweep service not written")
	}
	if !strings.Contains(sweep, "--reap-only") {
		t.Error("sweep service does not invoke --reap-only mode")
	}
	if script, ok := f.data["/usr/local/bin/ruddervirt-boot-recover"]; ok {
		if !strings.Contains(script, "--reap-only") {
			t.Error("script missing --reap-only dispatch")
		}
	}
}

func TestWriteAssetsPropagatesWriteFailure(t *testing.T) {
	f := &fakeFiles{err: os.ErrPermission}
	err := WriteAssets(f.write, f.chmod)
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if !strings.Contains(err.Error(), "writing /usr/local/bin/ruddervirt-boot-recover") {
		t.Fatalf("error does not name the failing asset: %v", err)
	}
}

func TestRecoveryScriptIsValidBashHeader(t *testing.T) {
	head := string(recoveryScript[:64])
	if !strings.HasPrefix(head, "#!/bin/bash") && !strings.HasPrefix(head, "#!/usr/bin/env bash") {
		t.Errorf("recovery script missing shebang: %q", head)
	}
}

// TestRecoveryScriptRunsUnderSetU runs the embedded script under `bash -u`
// with a fake kubectl. The API is up, there are no corpses, and the CNI
// readiness is configurable. The test makes sure that both ready paths work.
// It covers two bugs that occurred on real hosts:
//
//   - `local name` without `=` leaves the variable unset in the function.
//     `set -u` then stops the script the first time that the variable is
//     read ("unbound variable"). Thus done_workloads must start as "".
//   - The ready check counted words (`set -- $done_workloads`). Each
//     workload ID is "kind selector", which is two words, so $#==N was
//     never true. The wait always used all of CNI_DEADLINE and then failed.
func TestRecoveryScriptRunsUnderSetU(t *testing.T) {
	bash, err := exec.LookPath("bash")
	if err != nil {
		t.Skip("bash not available")
	}

	dir := t.TempDir()
	stub := filepath.Join(dir, "kubectl")
	if err := os.WriteFile(stub, []byte(`#!/bin/bash
case " $* " in
  *" --raw=/readyz "*) exit 0 ;;
  *" wait --for=condition=Ready "*) exit "${READY_RC:-0}" ;;
  *" get pods "*) exit 0 ;;
  *) echo "unexpected: $*" >&2; exit 1 ;;
esac
`), 0o755); err != nil {
		t.Fatal(err)
	}
	// The sleep does nothing, so the polls with a deadline do not slow down
	// the test. The deadline check still ends the loop.
	if err := os.WriteFile(filepath.Join(dir, "sleep"), []byte(`#!/bin/bash
exit 0
`), 0o755); err != nil {
		t.Fatal(err)
	}

	script := filepath.Join(dir, "ruddervirt-boot-recover.sh")
	body := string(recoveryScript)
	for old, new := range map[string]string{
		"KUBECTL=/usr/local/bin/kubectl": "KUBECTL=" + stub,
		"API_DEADLINE=300":               "API_DEADLINE=1",
		"CNI_DEADLINE=300":               "CNI_DEADLINE=1",
	} {
		if !strings.Contains(body, old) {
			t.Fatalf("cannot stub %q in embedded script", old)
		}
		body = strings.ReplaceAll(body, old, new)
	}
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}

	run := func(readyRC string) (string, int) {
		t.Helper()
		cmd := exec.Command(bash, "-u", script)
		cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"), "READY_RC="+readyRC)
		out, runErr := cmd.CombinedOutput()
		code := 0
		if exit, ok := runErr.(*exec.ExitError); ok {
			code = exit.ExitCode()
		} else if runErr != nil {
			t.Fatalf("running script: %v", runErr)
		}
		return string(out), code
	}

	if out, code := run("0"); code != 0 || !strings.Contains(out, "cluster converged") {
		t.Errorf("converged path: exit=%d output=%q\n", code, out)
	}
	if out, code := run("1"); code > 1 || !strings.Contains(out, "giving up") {
		t.Errorf("never-converges path: exit=%d output=%q\n", code, out)
	}
}
