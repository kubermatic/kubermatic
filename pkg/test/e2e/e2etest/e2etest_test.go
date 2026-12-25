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

package e2etest

import (
	"errors"
	"fmt"
	"runtime"
	"slices"
	"testing"
)

var _ T = (*testing.T)(nil)

type fakeT struct {
	logs   []string
	fatals []string
}

func (f *fakeT) Helper()        {}
func (f *fakeT) Cleanup(func()) {}

func (f *fakeT) Logf(format string, args ...any) {
	f.logs = append(f.logs, fmt.Sprintf(format, args...))
}

func (f *fakeT) Fatalf(format string, args ...any) {
	f.fatals = append(f.fatals, fmt.Sprintf(format, args...))
	runtime.Goexit()
}

func TestStep(t *testing.T) {
	testcases := []struct {
		name           string
		err            error
		expectedLogs   []string
		expectedFatals []string
	}{
		{
			name:         "a successful step lets the test continue",
			expectedLogs: []string{"Step: first", "Step: second"},
		},
		{
			name:           "an error stops the test and names the step",
			err:            errors.New("boom"),
			expectedLogs:   []string{"Step: first"},
			expectedFatals: []string{`Step "first" failed: boom`},
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			fake := &fakeT{}

			// like testing.T, the fake ends its goroutine in Fatalf
			done := make(chan struct{})
			go func() {
				defer close(done)
				Step(fake, "first", func() error { return tc.err })
				Step(fake, "second", func() error { return nil })
			}()
			<-done

			if !slices.Equal(fake.logs, tc.expectedLogs) {
				t.Errorf("expected logs %q, got %q", tc.expectedLogs, fake.logs)
			}

			if !slices.Equal(fake.fatals, tc.expectedFatals) {
				t.Errorf("expected failures %q, got %q", tc.expectedFatals, fake.fatals)
			}
		})
	}
}
