// SPDX-License-Identifier: GPL-3.0-only

package exec

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// TestCancelSendsSIGTERMNotSIGKILL tests the property that the abort depends
// on. Each privileged command runs as `sudo <cmd>`. sudo sends SIGTERM on to
// its root child, but SIGKILL stops only sudo and leaves the child orphaned.
// Thus a context cancel must send SIGTERM. The script records the signal
// with a TERM trap, which cannot run on SIGKILL.
func TestCancelSendsSIGTERMNotSIGKILL(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "got-term")
	ctx, cancel := context.WithCancel(context.Background())
	lines := make(chan string, 10)
	errCh := make(chan error, 1)
	go func() {
		errCh <- realRunner{}.Stream(ctx, lines, "/bin/sh", "-c",
			`trap 'echo term > "$0"; exit 0' TERM; echo started; sleep 30 & wait`, marker)
	}()
	select {
	case <-lines: // Started. The trap is installed.
	case <-time.After(5 * time.Second):
		t.Fatal("script never started")
	}
	cancel()
	select {
	case <-errCh:
	case <-time.After(5 * time.Second):
		t.Fatal("Stream didn't return within 5s of cancel - cancellation isn't stopping the command")
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the command never ran its TERM trap (%v) - cancel didn't send SIGTERM", err)
	}
}

// TestAbortStepsInterruptsSleepAndResets: SleepStep returns ErrAborted soon
// after an abort. Everything stays aborted until BeginSteps. BeginSteps
// gives the next pipeline a live context again.
func TestAbortStepsInterruptsSleepAndResets(t *testing.T) {
	BeginSteps()
	t.Cleanup(BeginSteps)

	go func() {
		time.Sleep(50 * time.Millisecond)
		AbortSteps()
	}()
	start := time.Now()
	if err := SleepStep(10 * time.Second); !errors.Is(err, ErrAborted) {
		t.Fatalf("SleepStep() = %v, want ErrAborted", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("SleepStep took %v to notice the abort", d)
	}
	if !Aborted() {
		t.Fatal("Aborted() = false after AbortSteps")
	}

	BeginSteps()
	if Aborted() {
		t.Fatal("Aborted() = true after BeginSteps, want a fresh live context")
	}
	if err := SleepStep(time.Millisecond); err != nil {
		t.Fatalf("SleepStep() after BeginSteps = %v, want nil", err)
	}
}

// TestAbortedStepCommandReportsErrAborted: a step command (RunPrivileged)
// that an abort stops reports ErrAborted, which shows as "aborted by
// operator" in the pipeline log. It does not report the raw "signal:
// terminated". A command that starts after the abort never runs.
func TestAbortedStepCommandReportsErrAborted(t *testing.T) {
	BeginSteps()
	t.Cleanup(BeginSteps)
	prev := DefaultRunner
	t.Cleanup(func() { DefaultRunner = prev })

	var ran bool
	DefaultRunner = funcRunner(func(ctx context.Context) error {
		ran = true
		<-ctx.Done()
		return errors.New("signal: terminated")
	})
	go func() {
		time.Sleep(50 * time.Millisecond)
		AbortSteps()
	}()
	if err := RunPrivileged("/bin/true").Run(); !errors.Is(err, ErrAborted) {
		t.Fatalf("Run() = %v, want ErrAborted", err)
	}
	if !ran {
		t.Fatal("runner never invoked")
	}
	if !WaitForAbortedCommands(time.Second) {
		t.Fatal("WaitForAbortedCommands = false with nothing left running")
	}

	DefaultRunner = funcRunner(func(ctx context.Context) error {
		if ctx.Err() == nil {
			t.Error("a command started after the abort got a live context")
		}
		return ctx.Err()
	})
	if err := RunPrivileged("/bin/true").Run(); err == nil || !strings.Contains(err.Error(), "aborted") {
		t.Fatalf("Run() after abort = %v, want ErrAborted", err)
	}
}

// funcRunner is a CommandRunner. Each of its methods runs f(ctx).
type funcRunner func(ctx context.Context) error

func (f funcRunner) Run(ctx context.Context, _ string, _ ...string) error { return f(ctx) }
func (f funcRunner) Output(ctx context.Context, _ string, _ ...string) ([]byte, error) {
	return nil, f(ctx)
}
func (f funcRunner) CombinedOutput(ctx context.Context, _ string, _ ...string) ([]byte, error) {
	return nil, f(ctx)
}
func (f funcRunner) CombinedOutputWithStdin(ctx context.Context, _ io.Reader, _ string, _ ...string) ([]byte, error) {
	return nil, f(ctx)
}
func (f funcRunner) Stream(ctx context.Context, _ chan<- string, _ string, _ ...string) error {
	return f(ctx)
}
