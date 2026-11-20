// SPDX-License-Identifier: GPL-3.0-only

package exec

import (
	"context"
	"errors"
	"os/exec"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
)

// ErrAborted is what a step's commands, downloads and poll loops return
// once the operator has aborted the running pipeline (AbortSteps).
var ErrAborted = errors.New("aborted by operator")

// abortGracePeriod is how long a cancelled command gets to exit after its
// SIGTERM before os/exec escalates (closes its pipes and SIGKILLs it).
// Escalation only kills the sudo wrapper, never its root child - see
// terminateOnCancel - so this is a backstop for a command that ignores
// SIGTERM, not the normal path.
const abortGracePeriod = 10 * time.Second

var (
	stepMu     sync.Mutex
	stepCtx    context.Context
	stepCancel context.CancelFunc
	// running counts commands started through this package's step paths
	// (RunPrivileged, RunStreamed) that haven't exited yet, so
	// WaitForAbortedCommands can let them finish dying before the process
	// exits. A plain counter rather than a sync.WaitGroup: commands can
	// still be starting (and failing fast) while someone waits, which is
	// exactly the Add-during-Wait reuse a WaitGroup forbids.
	running atomic.Int64
)

func init() { resetStepContext() }

func resetStepContext() {
	stepCtx, stepCancel = context.WithCancel(context.Background())
}

// StepContext is the context every pipeline step's work runs under: the
// privileged commands this package starts, plus downloads and poll loops
// that take it explicitly. It's live by default - so CLI paths that never
// touch a pipeline (`ruddervirt-setup settings`, the non-interactive
// self-update) behave exactly as before - and is cancelled by AbortSteps.
//
// One process-wide context, not one per pipeline, because the TUI runs at
// most one pipeline at a time and every step package already reaches the OS
// through this package: threading a ctx through every Step.Run and domain
// helper would touch every step for no extra safety.
func StepContext() context.Context {
	stepMu.Lock()
	defer stepMu.Unlock()
	return stepCtx
}

// BeginSteps gives a newly launched pipeline a fresh, live StepContext, so
// a previous abort doesn't immediately fail the next run.
func BeginSteps() {
	stepMu.Lock()
	defer stepMu.Unlock()
	stepCancel()
	resetStepContext()
}

// AbortSteps cancels StepContext: every running step command gets SIGTERM
// (see terminateOnCancel), and any command, download or poll loop started
// afterwards fails straight away with ErrAborted / context.Canceled - so a
// step goroutine that keeps going after an abort can't do anything further.
// Safe to call with nothing running.
func AbortSteps() {
	stepMu.Lock()
	defer stepMu.Unlock()
	stepCancel()
}

// Aborted reports whether StepContext has been cancelled - for step code
// that wants to stop between actions without starting another command.
func Aborted() bool { return StepContext().Err() != nil }

// SleepStep sleeps for d, returning ErrAborted early if the pipeline is
// aborted meanwhile. Poll loops use it instead of time.Sleep so an abort
// doesn't have to wait out the interval (or, worse, keep polling).
func SleepStep(d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-StepContext().Done():
		return ErrAborted
	case <-t.C:
		return nil
	}
}

// WaitForAbortedCommands waits up to timeout for every step command still
// running to exit. Called after an abort when the process itself is about
// to exit (Ctrl+C), so cancellation's SIGTERMs are actually delivered and
// the commands reaped instead of being orphaned mid-flight. Reports whether
// everything exited in time.
func WaitForAbortedCommands(timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for running.Load() > 0 {
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(50 * time.Millisecond)
	}
	return true
}

// trackRunning counts one step command as running until the returned func
// is called.
func trackRunning() func() {
	running.Add(1)
	return func() { running.Add(-1) }
}

// terminateOnCancel makes ctx cancellation stop cmd with SIGTERM instead of
// os/exec's default SIGKILL. Load-bearing for every privileged command: they
// run as `sudo <cmd>`, and sudo relays SIGTERM to its root child, but a
// SIGKILL kills only sudo itself and leaves the root child running, orphaned
// - exactly the "abort didn't actually stop it" outcome an abort exists to
// prevent. WaitDelay is the escalation backstop for a command that ignores
// SIGTERM.
func terminateOnCancel(cmd *exec.Cmd) *exec.Cmd {
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = abortGracePeriod
	return cmd
}

// command is exec.CommandContext with terminateOnCancel applied - every
// realRunner method builds its *exec.Cmd through this.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return terminateOnCancel(exec.CommandContext(ctx, name, args...))
}

// stepErr maps a command error caused by an abort to ErrAborted, so the
// failed step reads "aborted by operator" rather than "signal: terminated".
func stepErr(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ErrAborted
	}
	return err
}
