// SPDX-License-Identifier: GPL-3.0-only

// Package exec is the only connection between the business logic and the
// real OS processes. Tests replace it with a fake, so they do not run real
// commands.
package exec

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"
)

// StepMsg replaces tea.Msg of bubbletea, so this package does not import
// bubbletea. It is a defined type of the empty interface. Thus any tea.Msg
// value is a StepMsg, and it converts back to a tea.Msg with no change.
type StepMsg any

// CommandRunner is the connection between the business logic and the real OS
// processes. Tests replace it with a fake, so they do not run real commands.
type CommandRunner interface {
	Run(ctx context.Context, name string, args ...string) error
	Output(ctx context.Context, name string, args ...string) ([]byte, error)
	CombinedOutput(ctx context.Context, name string, args ...string) ([]byte, error)
	// CombinedOutputWithStdin is like CombinedOutput, but it sends stdin
	// first. Only the chpasswd call in setAdminPassword needs it.
	CombinedOutputWithStdin(ctx context.Context, stdin io.Reader, name string, args ...string) ([]byte, error)
	// Stream sends each line of the combined stdout and stderr to lines when
	// it arrives. It returns the final error of the command. The caller must
	// close lines.
	Stream(ctx context.Context, lines chan<- string, name string, args ...string) error
}

// Tests replace DefaultRunner with a fake. Production code never makes a
// CommandRunner directly.
var DefaultRunner CommandRunner = realRunner{}

type realRunner struct{}

func (realRunner) Run(ctx context.Context, name string, args ...string) error {
	return command(ctx, name, args...).Run()
}

func (realRunner) Output(ctx context.Context, name string, args ...string) ([]byte, error) {
	return command(ctx, name, args...).Output()
}

func (realRunner) CombinedOutput(ctx context.Context, name string, args ...string) ([]byte, error) {
	return command(ctx, name, args...).CombinedOutput()
}

func (realRunner) CombinedOutputWithStdin(ctx context.Context, stdin io.Reader, name string, args ...string) ([]byte, error) {
	cmd := command(ctx, name, args...)
	cmd.Stdin = stdin
	return cmd.CombinedOutput()
}

// cancelDrainPeriod is the time that Stream keeps reading output after a
// cancelled command exited. It is a variable so that tests can change it.
var cancelDrainPeriod = time.Second

// Stream sends each output line of the command to lines, and returns the
// result of the command.
//
// A child process that the command started (for example the root child of
// sudo, or a background job of a script) can keep the write end of the pipe
// open after the command exited. The read then never sees EOF. WaitDelay of
// os/exec does not help, because Stream owns the pipe. Thus, after a cancel,
// Stream waits until the command exits, reads the output that is left for
// cancelDrainPeriod, and then stops reading. Without a cancel, it reads
// until EOF, as before.
func (realRunner) Stream(ctx context.Context, lines chan<- string, name string, args ...string) error {
	cmd := command(ctx, name, args...)
	pr, pw, err := os.Pipe()
	if err != nil {
		return err
	}
	cmd.Stdout = pw
	cmd.Stderr = pw
	if err := cmd.Start(); err != nil {
		pw.Close()
		pr.Close()
		return err
	}
	pw.Close()

	waitErr := make(chan error, 1)
	go func() { waitErr <- cmd.Wait() }()
	readDone := make(chan struct{})
	result := make(chan error, 1)
	go func() {
		err := <-waitErr
		result <- err
		if ctx.Err() != nil {
			select {
			case <-readDone:
			default:
				_ = pr.SetReadDeadline(time.Now().Add(cancelDrainPeriod))
			}
		}
	}()

	scanner := bufio.NewScanner(pr)
	for scanner.Scan() {
		lines <- scanner.Text()
	}
	close(readDone)
	pr.Close()
	return <-result
}

// SudoArgs puts sudo before name and args. The sudo is interactive, or "sudo
// -n" if the caller must never cause a password prompt. If the process
// already runs as root, name and args do not change.
func SudoArgs(interactive bool, name string, args ...string) (string, []string) {
	if os.Getuid() == 0 {
		return name, args
	}
	if interactive {
		return "sudo", append([]string{name}, args...)
	}
	return "sudo", append([]string{"-n", name}, args...)
}

// wrappedCmd copies the *exec.Cmd methods and fields that callers use, and
// sends them through DefaultRunner. Thus tests can fake the call sites, and
// the call sites keep their shape.
type wrappedCmd struct {
	ctx   context.Context
	name  string
	args  []string
	Stdin io.Reader
	// step marks a command that runs under StepContext (RunPrivileged), for
	// the counter of WaitForAbortedCommands. The other case is a ctx from
	// the caller, as in the status probes of RunNonInteractive, which have a
	// time limit.
	step bool
}

func (c wrappedCmd) Run() error {
	defer c.track()()
	return stepErr(c.ctx, DefaultRunner.Run(c.ctx, c.name, c.args...))
}

func (c wrappedCmd) Output() ([]byte, error) {
	defer c.track()()
	out, err := DefaultRunner.Output(c.ctx, c.name, c.args...)
	return out, stepErr(c.ctx, err)
}

func (c wrappedCmd) CombinedOutput() ([]byte, error) {
	defer c.track()()
	var out []byte
	var err error
	if c.Stdin != nil {
		out, err = DefaultRunner.CombinedOutputWithStdin(c.ctx, c.Stdin, c.name, c.args...)
	} else {
		out, err = DefaultRunner.CombinedOutput(c.ctx, c.name, c.args...)
	}
	return out, stepErr(c.ctx, err)
}

// track counts a step command (a command under StepContext) as running for
// WaitForAbortedCommands. It returns the function that removes the count.
func (c wrappedCmd) track() func() {
	if !c.step {
		return func() {}
	}
	return trackRunning()
}

// RunPrivileged puts interactive sudo before name and args, unless the
// process is already root. sudo can ask for a password. The command runs
// under StepContext, so an aborted pipeline sends it SIGTERM. After an
// abort, it does not start.
func RunPrivileged(name string, args ...string) wrappedCmd {
	n, a := SudoArgs(true, name, args...)
	return wrappedCmd{ctx: StepContext(), name: n, args: a, step: true}
}

// RunNonInteractive puts `sudo -n` before name and args, unless the process
// is already root. `sudo -n` fails and does not ask for a password when
// there is no cached sudo ticket. Background status polls must never cause a
// password prompt, because a prompt conflicts with the raw terminal mode of
// bubbletea. k3s.InstalledK3sVersion has the same rule.
func RunNonInteractive(ctx context.Context, name string, args ...string) wrappedCmd {
	n, a := SudoArgs(false, name, args...)
	return wrappedCmd{ctx: ctx, name: n, args: a}
}

// RunStreamed runs a privileged command and sends each output line to ch,
// wrapped with wrap. It returns the final error of the command and not a
// stepDoneMsg. Thus a step can run several commands before it reports done
// or failed. With wrap, callers change each line into their own StepMsg, and
// this package does not need to know their type.
//
// It runs under StepContext. See RunPrivileged.
func RunStreamed(ch chan<- StepMsg, wrap func(line string) StepMsg, name string, args ...string) error {
	n, a := SudoArgs(true, name, args...)
	ctx := StepContext()
	defer trackRunning()()
	lines := make(chan string)
	errCh := make(chan error, 1)
	go func() {
		errCh <- DefaultRunner.Stream(ctx, lines, n, a...)
		close(lines)
	}()
	for line := range lines {
		ch <- wrap(line)
	}
	return stepErr(ctx, <-errCh)
}

// WrapCmdErr returns nil if err is nil. If not, the error starts with what
// the command printed. out is the result of CombinedOutput() or Output().
func WrapCmdErr(out []byte, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", strings.TrimSpace(string(out)), err)
}

// ReadFilePrivileged reads path as the user who runs the tool. If the file
// mode does not allow that, it uses a privileged `cat`.
//
// The configuration files that this tool writes have mode 0644 (see
// internal/config.WritePrivileged). An operator can put a file manually with
// sudo, possibly with mode 0600. To read nothing from that file and continue
// is worse than a prompt, because callers use the content to decide what to
// do (see internal/k3s.NodeMembership). Use this only in Step.Run paths.
// Step.Plan must never cause a sudo prompt, so it uses plain os.ReadFile.
func ReadFilePrivileged(path string) ([]byte, error) {
	data, err := os.ReadFile(path)
	if err == nil || !errors.Is(err, os.ErrPermission) {
		return data, err
	}
	out, cmdErr := RunPrivileged("/usr/bin/cat", path).Output()
	if cmdErr != nil {
		// Return the original permission error and not the error of sudo or
		// cat. The original error tells the operator what is wrong with the
		// file.
		return nil, err
	}
	return out, nil
}
