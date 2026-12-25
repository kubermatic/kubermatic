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

package userprojectbinding

import (
	"context"
	"slices"
	"testing"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/master-controller-manager/rbac"
	kuberneteshelper "k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/test/testenv"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/config"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

const (
	pollInterval = 100 * time.Millisecond
	pollTimeout  = 30 * time.Second
)

// TestReconcileWithLaggingProjectCache runs the controller with a cache that never contains a
// Project. That is what the controller sees when a binding arrives before its new Project.
func TestReconcileWithLaggingProjectCache(t *testing.T) {
	ctx := t.Context()
	env := testenv.Start(t)

	user := &kubermaticv1.User{
		ObjectMeta: metav1.ObjectMeta{Name: "bob"},
		Spec:       kubermaticv1.UserSpec{Name: "Bob", Email: "bob@example.com"},
	}
	if err := env.Client.Create(ctx, user); err != nil {
		t.Fatalf("failed to create user: %v", err)
	}

	cachedClient := startController(t, env)

	t.Run("binding survives if the project exists but is not in the cache", func(t *testing.T) {
		project := &kubermaticv1.Project{
			ObjectMeta: metav1.ObjectMeta{Name: "existing"},
			Spec:       kubermaticv1.ProjectSpec{Name: "existing"},
		}
		if err := env.Client.Create(ctx, project); err != nil {
			t.Fatalf("failed to create project: %v", err)
		}

		binding := genBinding(user, project.Name)
		if err := env.Client.Create(ctx, binding); err != nil {
			t.Fatalf("failed to create binding: %v", err)
		}

		// adding the finalizer is the last step of a reconcile for an owner
		err := wait.PollUntilContextTimeout(ctx, pollInterval, pollTimeout, true, func(ctx context.Context) (bool, error) {
			if err := env.Client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), binding); err != nil {
				return false, err
			}
			ownedByProject := slices.ContainsFunc(binding.OwnerReferences, func(ref metav1.OwnerReference) bool {
				return ref.Kind == kubermaticv1.ProjectKindName && ref.UID == project.UID
			})
			return ownedByProject && kuberneteshelper.HasFinalizer(binding, rbac.CleanupFinalizerName), nil
		})
		if apierrors.IsNotFound(err) {
			t.Fatalf("binding was deleted although its project exists: %v", err)
		}
		if err != nil {
			t.Fatalf("binding was not reconciled, owners %v, finalizers %v: %v", binding.OwnerReferences, binding.Finalizers, err)
		}

		if err := cachedClient.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(project), &kubermaticv1.Project{}); !apierrors.IsNotFound(err) {
			t.Fatalf("expected the project to be missing in the cache, got error: %v", err)
		}
	})

	t.Run("binding is deleted if the project does not exist", func(t *testing.T) {
		binding := genBinding(user, "missing")
		binding.Finalizers = []string{rbac.CleanupFinalizerName}
		if err := env.Client.Create(ctx, binding); err != nil {
			t.Fatalf("failed to create binding: %v", err)
		}

		err := wait.PollUntilContextTimeout(ctx, pollInterval, pollTimeout, true, func(ctx context.Context) (bool, error) {
			err := env.Client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), binding)
			return apierrors.IsNotFound(err), ctrlruntimeclient.IgnoreNotFound(err)
		})
		if err != nil {
			t.Fatalf("orphaned binding was not deleted, deletionTimestamp %v, finalizers %v: %v", binding.DeletionTimestamp, binding.Finalizers, err)
		}
	})
}

// startController runs the controller until the test ends and returns the cached client that
// the controller uses.
func startController(t *testing.T, env *testenv.Environment) ctrlruntimeclient.Client {
	t.Helper()

	// no Project in this test has this label. labels.Nothing() does not work here, the API
	// server receives it as an empty selector, which matches everything.
	hideAll := labels.SelectorFromSet(labels.Set{"in-cache": "true"})

	mgr, err := ctrl.NewManager(env.Config, ctrl.Options{
		Scheme:     env.Scheme,
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Controller: config.Controller{SkipNameValidation: ptr.To(true)},
		Cache: cache.Options{
			ByObject: map[ctrlruntimeclient.Object]cache.ByObject{
				&kubermaticv1.Project{}: {Label: hideAll},
			},
		},
	})
	if err != nil {
		t.Fatalf("failed to create manager: %v", err)
	}

	if err := Add(t.Context(), mgr, zap.NewNop().Sugar()); err != nil {
		t.Fatalf("failed to add controller to manager: %v", err)
	}

	stopped := make(chan error, 1)
	go func() {
		stopped <- mgr.Start(t.Context())
	}()

	// t.Context() is canceled right before the cleanups run, and this cleanup runs before the
	// one that stops the control plane
	t.Cleanup(func() {
		if err := <-stopped; err != nil {
			t.Errorf("manager failed: %v", err)
		}
	})

	return mgr.GetClient()
}

func genBinding(user *kubermaticv1.User, projectID string) *kubermaticv1.UserProjectBinding {
	return &kubermaticv1.UserProjectBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "binding-" + projectID},
		Spec: kubermaticv1.UserProjectBindingSpec{
			UserEmail: user.Spec.Email,
			ProjectID: projectID,
			Group:     rbac.GenerateActualGroupNameFor(projectID, rbac.OwnerGroupNamePrefix),
		},
	}
}
