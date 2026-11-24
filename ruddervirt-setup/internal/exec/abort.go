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

// ErrAborted is the error that the commands, downloads, and poll loops of a
// step return after the operator aborts the running pipeline (AbortSteps).
var ErrAborted = errors.New("aborted by operator")

// abortGracePeriod is the time that a cancelled command gets to exit after
// SIGTERM. After that, os/exec closes its pipes and sends SIGKILL. SIGKILL
// stops only the sudo wrapper, never its root child (see terminateOnCancel).
// Thus this is a last fallback for a command that ignores SIGTERM, not the
// usual path.
const abortGracePeriod = 10 * time.Second

var (
	stepMu     sync.Mutex
	stepCtx    context.Context
	stepCancel context.CancelFunc
	// running counts the commands that the step paths of this package
	// started (RunPrivileged, RunStreamed) and that did not exit yet.
	// WaitForAbortedCommands uses it to let them stop before the process
	// exits. It is a plain counter and not a sync.WaitGroup. Commands can
	// still start (and fail fast) while a caller waits, and a WaitGroup does
	// not allow Add during Wait.
	running atomic.Int64
)

func init() { resetStepContext() }

func resetStepContext() {
	stepCtx, stepCancel = context.WithCancel(context.Background())
}

// StepContext is the context for the work of each pipeline step. This
// includes the privileged commands that this package starts, and the
// downloads and poll loops that take it as a parameter. It is live by
// default, so CLI paths that use no pipeline (`ruddervirt-setup settings`
// and the non-interactive self-update) work as before. AbortSteps cancels
// it.
//
// There is one context for the process, not one for each pipeline. The TUI
// runs one pipeline at a time at most, and all step packages use this
// package to reach the OS. A ctx parameter in each Step.Run and domain
// function changes each step and adds no safety.
func StepContext() context.Context {
	stepMu.Lock()
	defer stepMu.Unlock()
	return stepCtx
}

// BeginSteps gives a new pipeline a new, live StepContext, so an earlier
// abort does not immediately fail the next run.
func BeginSteps() {
	stepMu.Lock()
	defer stepMu.Unlock()
	stepCancel()
	resetStepContext()
}

// AbortSteps cancels StepContext. Each running step command gets SIGTERM
// (see terminateOnCancel). Each command, download, or poll loop that starts
// after this fails immediately with ErrAborted or context.Canceled. Thus a
// step goroutine that continues after an abort cannot do more work. It is
// safe to call when nothing runs.
func AbortSteps() {
	stepMu.Lock()
	defer stepMu.Unlock()
	stepCancel()
}

// Aborted reports whether StepContext is cancelled. Step code uses it to
// stop between actions without a new command.
func Aborted() bool { return StepContext().Err() != nil }

// SleepStep sleeps for d. If the pipeline is aborted during the sleep, it
// returns ErrAborted early. Poll loops use it in place of time.Sleep, so an
// abort does not wait for the interval to end or continue to poll.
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

// WaitForAbortedCommands waits up to timeout until each running step command
// exits. The process calls it after an abort, when it is about to exit
// (Ctrl+C). Thus the SIGTERM signals arrive and the commands are reaped, and
// no command stays orphaned. It reports whether all commands exited in time.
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

// trackRunning counts one step command as running until the caller calls the
// returned function.
func trackRunning() func() {
	running.Add(1)
	return func() { running.Add(-1) }
}

// terminateOnCancel makes a ctx cancellation stop cmd with SIGTERM, not with
// the os/exec default SIGKILL. All privileged commands need this. They run
// as `sudo <cmd>`, and sudo sends SIGTERM on to its root child. SIGKILL
// stops only sudo and leaves the root child running and orphaned. Then the
// abort did not stop the command, which is the problem that an abort must
// prevent. WaitDelay is the fallback for a command that ignores SIGTERM.
func terminateOnCancel(cmd *exec.Cmd) *exec.Cmd {
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = abortGracePeriod
	return cmd
}

// command is exec.CommandContext with terminateOnCancel applied. Each
// realRunner method makes its *exec.Cmd through this function.
func command(ctx context.Context, name string, args ...string) *exec.Cmd {
	return terminateOnCancel(exec.CommandContext(ctx, name, args...))
}

// stepErr changes a command error that an abort caused into ErrAborted. Thus
// the failed step shows "aborted by operator" and not "signal: terminated".
func stepErr(ctx context.Context, err error) error {
	if err != nil && ctx.Err() != nil {
		return ErrAborted
	}
	return err
}
