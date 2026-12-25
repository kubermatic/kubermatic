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

// Package testcleanup runs the cleanup of a test also when the test process is interrupted.
package testcleanup

import (
	"container/list"
	"fmt"
	"os"
	"os/signal"
	"runtime/debug"
	"sync"
	"syscall"
	"testing"
)

// Register runs fn when the test ends, like t.Cleanup, or when the process receives SIGINT or
// SIGTERM. fn runs at most once, whichever comes first.
//
// After a signal, the registered functions of all tests run and the process exits with code 1. It
// does not wait for plain t.Cleanup and deferred functions. Functions of one test run newest first,
// functions of parallel tests can overlap. Further signals are ignored, unless the test handles
// signals itself, for example with SetupSignalHandler. So fn should limit its own run time.
//
// fn does not run if go test -timeout expires or if another test or goroutine panics.
//
// The test can still be running when the signal arrives, so fn must not use t. It must also not
// use t.Context(), which is already canceled when the test ends. To delete objects in a cluster,
// fn needs a context of its own. fn must not call Register.
func Register(t testing.TB, fn func() error) {
	t.Helper()

	handleSignals.Do(startSignalHandler)

	var (
		once sync.Once
		err  error
	)
	fnOnce := func() error {
		once.Do(func() { err = fn() })
		return err
	}

	entry := addPending(fnOnce)

	t.Cleanup(func() {
		t.Helper()
		defer removePending(entry)

		if err := fnOnce(); err != nil {
			t.Errorf("cleanup failed: %v", err)
		}
	})
}

var (
	handleSignals sync.Once

	pendingLock sync.Mutex
	pending     list.List
)

func addPending(fn func() error) *list.Element {
	pendingLock.Lock()
	defer pendingLock.Unlock()

	return pending.PushBack(fn)
}

func removePending(entry *list.Element) {
	pendingLock.Lock()
	defer pendingLock.Unlock()

	pending.Remove(entry)
}

func startSignalHandler() {
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-signals
		runPendingAndExit()
	}()
}

func runPendingAndExit() {
	signal.Ignore(syscall.SIGPIPE)
	pendingLock.Lock()

	for entry := pending.Back(); entry != nil; entry = entry.Prev() {
		runAfterSignal(entry.Value.(func() error))
	}

	os.Exit(1)
}

func runAfterSignal(fn func() error) {
	var running sync.WaitGroup
	running.Go(func() {
		defer func() {
			if p := recover(); p != nil {
				fmt.Fprintf(os.Stderr, "cleanup panicked: %v\n%s", p, debug.Stack())
			}
		}()

		if err := fn(); err != nil {
			fmt.Fprintf(os.Stderr, "cleanup failed: %v\n", err)
		}
	})
	running.Wait()
}
