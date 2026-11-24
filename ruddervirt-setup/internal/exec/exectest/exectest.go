// SPDX-License-Identifier: GPL-3.0-only

// Package exectest provides a fake internal/exec.CommandRunner. All tests in
// this module that fake shell commands use it.
package exectest

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"

	"ruddervirt-setup/internal/exec"
)

// ErrFake is a general error that a Respond function of a FakeRunner returns
// to fake a failed command.
var ErrFake = errors.New("fake: command failed")

// Outcome is the result of one FakeRunner call.
type Outcome struct {
	Out []byte
	Err error
}

// FakeRunner is a fake exec.CommandRunner for tests. See WithFakeRunner
// below.
type FakeRunner struct {
	mu    sync.Mutex
	Calls []string
	// Respond gives the outcome for an executable and its arguments. If
	// Respond is nil or does not handle the command, the outcome is
	// Outcome{}. This means "succeeds with no output".
	Respond func(name string, args []string) Outcome
}

func (f *FakeRunner) cmdLine(name string, args []string) string {
	return strings.Join(append([]string{name}, args...), " ")
}

func (f *FakeRunner) call(name string, args []string) Outcome {
	f.mu.Lock()
	f.Calls = append(f.Calls, f.cmdLine(name, args))
	f.mu.Unlock()
	if f.Respond == nil {
		return Outcome{}
	}
	return f.Respond(name, args)
}

func (f *FakeRunner) Run(_ context.Context, name string, args ...string) error {
	return f.call(name, args).Err
}

func (f *FakeRunner) Output(_ context.Context, name string, args ...string) ([]byte, error) {
	o := f.call(name, args)
	return o.Out, o.Err
}

func (f *FakeRunner) CombinedOutput(_ context.Context, name string, args ...string) ([]byte, error) {
	o := f.call(name, args)
	return o.Out, o.Err
}

func (f *FakeRunner) CombinedOutputWithStdin(_ context.Context, _ io.Reader, name string, args ...string) ([]byte, error) {
	o := f.call(name, args)
	return o.Out, o.Err
}

func (f *FakeRunner) Stream(_ context.Context, lines chan<- string, name string, args ...string) error {
	o := f.call(name, args)
	for _, l := range strings.Split(strings.TrimRight(string(o.Out), "\n"), "\n") {
		if l != "" {
			lines <- l
		}
	}
	return o.Err
}

// WithFakeRunner replaces exec.DefaultRunner with r while fn runs. Then it
// always puts the original back, so that a fake runner does not stay active
// in a later test.
func WithFakeRunner(r *FakeRunner, fn func()) {
	orig := exec.DefaultRunner
	exec.DefaultRunner = r
	defer func() { exec.DefaultRunner = orig }()
	fn()
}

// CmdContains reports whether each of substrs occurs in name and args,
// joined by spaces. Fake Respond functions use it to identify a command.
// Thus they do not need the exact sudo and -n wrapping that the real runner
// adds.
func CmdContains(name string, args []string, substrs ...string) bool {
	line := strings.Join(append([]string{name}, args...), " ")
	for _, s := range substrs {
		if !strings.Contains(line, s) {
			return false
		}
	}
	return true
}

// HasField reports whether tok is a full space-separated token in line.
// CmdContains matches substrings, so it finds "add" in "ipv4.addresses".
// HasField does not.
func HasField(line, tok string) bool {
	for _, f := range strings.Fields(line) {
		if f == tok {
			return true
		}
	}
	return false
}
