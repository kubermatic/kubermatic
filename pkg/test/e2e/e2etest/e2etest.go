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

// Package e2etest contains the small shared part of e2e tests that run both in
// this repository and in other test suites, for example Ginkgo suites.
package e2etest

import (
	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"

	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// T is the part of *testing.T that shared tests can use. GinkgoT() satisfies it too.
type T interface {
	Helper()
	Logf(format string, args ...any)
	Fatalf(format string, args ...any)
	Cleanup(func())
}

// Env is the KKP installation and the user cluster that a test runs against.
type Env struct {
	SeedClient        ctrlruntimeclient.Client
	UserClusterClient ctrlruntimeclient.Client
	Cluster           *kubermaticv1.Cluster
}

// Step logs the name and runs fn. If fn returns an error, Step stops the test
// with a message that contains the name. Call it only from the goroutine that
// runs the test, because Fatalf cannot stop the test from another one.
func Step(t T, name string, fn func() error) {
	t.Helper()
	t.Logf("Step: %s", name)

	if err := fn(); err != nil {
		t.Fatalf("Step %q failed: %v", name, err)
	}
}
