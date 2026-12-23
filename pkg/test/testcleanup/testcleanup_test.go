/*
Copyright 2026 The Kubermatic Kubernetes Platform contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package testcleanup

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

const (
	scenarioEnv = "TESTCLEANUP_SCENARIO"
	printPrefix = "> "
	timeout     = 30 * time.Second
)

type fakeT struct {
	testing.TB

	cleanups []func()
	errors   []string
}

func (f *fakeT) Cleanup(fn func()) {
	f.cleanups = append(f.cleanups, fn)
}

func (f *fakeT) Errorf(format string, args ...any) {
	f.errors = append(f.errors, fmt.Sprintf(format, args...))
}

func TestRegisterRunsWhenTestEnds(t *testing.T) {
	fake := &fakeT{TB: t}
	calls := 0

	Register(fake, func() error {
		calls++
		return errors.New("boom")
	})
	if calls != 0 {
		t.Fatal("function ran before the test ended")
	}

	for _, cleanup := range fake.cleanups {
		cleanup()
	}

	if calls != 1 {
		t.Errorf("expected 1 call, got %d", calls)
	}
	if expected := []string{"cleanup failed: boom"}; !slices.Equal(fake.errors, expected) {
		t.Errorf("expected errors %q, got %q", expected, fake.errors)
	}
	if n := pending.Len(); n != 0 {
		t.Errorf("%d finished functions are still referenced", n)
	}
}

var scenarios = map[string]struct {
	run      func(t *testing.T)
	expected []string
}{
	"all functions run, newest first": {
		run: func(t *testing.T) {
			Register(t, func() error { return printLine("first") })
			Register(t, func() error { return errors.New("boom") })
			Register(t, func() error { return printLine("third") })
			t.Cleanup(func() { _ = printLine("plain cleanup") })
			signalSelf(syscall.SIGINT)
			<-t.Context().Done()
		},
		expected: []string{"third", "cleanup failed: boom", "first"},
	},
	"second signal does not stop the cleanup": {
		run: func(t *testing.T) {
			Register(t, func() error {
				signalSelf(syscall.SIGINT)
				signalSelf(syscall.SIGTERM)
				return printLine("done")
			})
			signalSelf(syscall.SIGTERM)
			<-t.Context().Done()
		},
		expected: []string{"done"},
	},
	"signal waits for a cleanup that is already running": {
		run: func(t *testing.T) {
			Register(t, func() error {
				_ = printLine("started")
				signalSelf(syscall.SIGINT)
				waitForSignalHandler()
				return printLine("finished")
			})
		},
		expected: []string{"started", "finished"},
	},
	"panic does not stop the other functions": {
		run: func(t *testing.T) {
			Register(t, func() error { return printLine("other") })
			Register(t, func() error { panic("oops") })
			signalSelf(syscall.SIGINT)
			<-t.Context().Done()
		},
		expected: []string{"cleanup panicked: oops", "other"},
	},
	"Goexit does not stop the other functions": {
		run: func(t *testing.T) {
			Register(t, func() error { return printLine("other") })
			Register(t, func() error {
				_ = printLine("goexit")
				runtime.Goexit()
				return nil
			})
			signalSelf(syscall.SIGINT)
			<-t.Context().Done()
		},
		expected: []string{"goexit", "other"},
	},
}

func TestRegisterRunsOnSignal(t *testing.T) {
	if name := os.Getenv(scenarioEnv); name != "" {
		scenarios[name].run(t)
		return
	}

	for name, scenario := range scenarios {
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), timeout)
			defer cancel()

			cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestRegisterRunsOnSignal$")
			cmd.Env = append(os.Environ(), scenarioEnv+"="+name)
			output, _ := cmd.CombinedOutput()

			if code := cmd.ProcessState.ExitCode(); code != 1 {
				t.Errorf("expected exit code 1, got %v", cmd.ProcessState)
			}
			if lines := relevantLines(string(output)); !slices.Equal(lines, scenario.expected) {
				t.Errorf("expected output %q, got:\n%s", scenario.expected, output)
			}
		})
	}
}

func TestBrokenOutputPipeDoesNotStopCleanup(t *testing.T) {
	const finishedFileEnv = "TESTCLEANUP_FINISHED_FILE"
	if finishedFile := os.Getenv(finishedFileEnv); finishedFile != "" {
		Register(t, func() error {
			_ = printLine("nobody reads this")
			return os.WriteFile(finishedFile, nil, 0o600)
		})
		signalSelf(syscall.SIGINT)
		<-t.Context().Done()
		return
	}

	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatalf("failed to create pipe: %v", err)
	}
	defer writer.Close()
	if err := reader.Close(); err != nil {
		t.Fatalf("failed to close the reader: %v", err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), timeout)
	defer cancel()

	finishedFile := filepath.Join(t.TempDir(), "finished")
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	cmd.Env = append(os.Environ(), finishedFileEnv+"="+finishedFile)
	cmd.Stdout = writer
	cmd.Stderr = writer
	_ = cmd.Run()

	if code := cmd.ProcessState.ExitCode(); code != 1 {
		t.Errorf("expected exit code 1, got %v", cmd.ProcessState)
	}
	if _, err := os.Stat(finishedFile); err != nil {
		t.Errorf("cleanup did not finish: %v", err)
	}
}

func printLine(line string) error {
	_, err := fmt.Fprintln(os.Stderr, printPrefix+line)
	return err
}

func signalSelf(sig syscall.Signal) {
	self, err := os.FindProcess(os.Getpid())
	if err != nil {
		panic(err)
	}
	if err := self.Signal(sig); err != nil {
		panic(err)
	}
}

func waitForSignalHandler() {
	for pendingLock.TryLock() {
		pendingLock.Unlock()
		time.Sleep(time.Millisecond)
	}
}

func relevantLines(output string) []string {
	var lines []string
	for line := range strings.Lines(output) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, printPrefix) || strings.HasPrefix(line, "cleanup ") {
			lines = append(lines, strings.TrimPrefix(line, printPrefix))
		}
	}

	return lines
}
