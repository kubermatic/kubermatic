//go:build integration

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

package testenv

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/crd"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func TestStartInstallsAllCRDs(t *testing.T) {
	env := Start(t)

	groups, err := crd.Groups()
	if err != nil {
		t.Fatalf("failed to list CRD groups: %v", err)
	}

	for _, group := range groups {
		crds, err := crd.CRDsForGroup(group)
		if err != nil {
			t.Fatalf("failed to load CRDs for group %s: %v", group, err)
		}

		for _, c := range crds {
			if _, err := env.Client.RESTMapper().RESTMapping(schema.GroupKind{Group: group, Kind: c.Spec.Names.Kind}); err != nil {
				t.Errorf("CRD %s is not served: %v", c.Name, err)
			}
		}
	}
}

func TestStartTwice(t *testing.T) {
	ctx := t.Context()
	master := Start(t)
	seed := Start(t)

	project := &kubermaticv1.Project{
		ObjectMeta: metav1.ObjectMeta{Name: "abcd"},
		Spec:       kubermaticv1.ProjectSpec{Name: "test"},
	}
	if err := master.Client.Create(ctx, project); err != nil {
		t.Fatalf("failed to create project on master: %v", err)
	}

	key := ctrlruntimeclient.ObjectKeyFromObject(project)
	if err := master.Client.Get(ctx, key, &kubermaticv1.Project{}); err != nil {
		t.Fatalf("failed to get project from master: %v", err)
	}
	if err := seed.Client.Get(ctx, key, &kubermaticv1.Project{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected project to be missing on seed, got error: %v", err)
	}

	if master.Scheme == seed.Scheme {
		t.Error("both environments use the same scheme")
	}
	if master.WebhookOptions.Port == seed.WebhookOptions.Port {
		t.Errorf("both environments use webhook port %d", seed.WebhookOptions.Port)
	}
}

func TestStopsWhenTestEnds(t *testing.T) {
	ctx := t.Context()

	var env *Environment
	t.Run("start", func(t *testing.T) {
		env = Start(t)
		if err := env.Client.List(ctx, &kubermaticv1.ProjectList{}); err != nil {
			t.Fatalf("failed to list projects: %v", err)
		}
	})
	if env == nil {
		t.Fatal("environment did not start")
	}

	if err := env.Client.List(ctx, &kubermaticv1.ProjectList{}); err == nil {
		t.Fatal("kube-apiserver still answers after the test ended")
	}
}

func TestInterruptLeavesNothingBehind(t *testing.T) {
	const childEnv = "TESTENV_INTERRUPT_CHILD"
	if os.Getenv(childEnv) != "" {
		Start(t)
		Start(t)
		<-t.Context().Done()
		return
	}

	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Minute)
	defer cancel()

	var output bytes.Buffer
	tmpDir := t.TempDir()
	child := exec.CommandContext(ctx, os.Args[0], "-test.run=^"+t.Name()+"$")
	child.Env = append(os.Environ(), "TMPDIR="+tmpDir, childEnv+"=true")
	child.Stdout = &output
	child.Stderr = &output
	child.WaitDelay = 10 * time.Second
	if err := child.Start(); err != nil {
		t.Fatalf("failed to start child: %v", err)
	}
	t.Cleanup(func() {
		_ = child.Process.Kill()
		_ = child.Wait()
		for _, pid := range controlPlanePIDs(t, tmpDir) {
			_ = syscall.Kill(pid, syscall.SIGKILL)
		}
		if t.Failed() {
			t.Logf("output of the child:\n%s", &output)
		}
	})

	const firstControlPlaneAndSecondEtcd = 3
	err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 2*time.Minute, true, func(context.Context) (bool, error) {
		return len(controlPlanePIDs(t, tmpDir)) >= firstControlPlaneAndSecondEtcd, nil
	})
	if err != nil {
		t.Fatalf("second environment did not start: %v", err)
	}

	if err := child.Process.Signal(syscall.SIGINT); err != nil {
		t.Fatalf("failed to interrupt child: %v", err)
	}
	_ = child.Wait()

	if pids := controlPlanePIDs(t, tmpDir); len(pids) != 0 {
		t.Errorf("processes are still running: %v", pids)
	}
	leftovers, err := os.ReadDir(tmpDir)
	if err != nil {
		t.Fatalf("failed to list temporary directory: %v", err)
	}
	if len(leftovers) != 0 {
		t.Errorf("temporary files still exist: %v", leftovers)
	}
}

func controlPlanePIDs(t *testing.T, tmpDir string) []int {
	t.Helper()

	output, err := exec.CommandContext(context.Background(), "ps", "-axww", "-o", "pid=,command=").Output()
	if err != nil {
		t.Fatalf("failed to list processes: %v", err)
	}

	etcdOrAPIServerDirFlag := "-dir=" + tmpDir + "/k8s_test_framework_"

	var pids []int
	for line := range strings.Lines(string(output)) {
		if !strings.Contains(line, etcdOrAPIServerDirFlag) {
			continue
		}
		pid, err := strconv.Atoi(strings.Fields(line)[0])
		if err != nil {
			t.Fatalf("failed to parse process %q: %v", line, err)
		}
		pids = append(pids, pid)
	}

	return pids
}
