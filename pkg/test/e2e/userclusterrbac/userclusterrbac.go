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

// Package userclusterrbac tests what the roles of a KKP project can do with a user
// cluster, and that KKP restores its RBAC objects in the user cluster.
package userclusterrbac

import (
	"context"
	"errors"
	"fmt"
	"time"

	rbacusercluster "k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager/rbac"
	"k8c.io/kubermatic/v2/pkg/test/diff"
	"k8c.io/kubermatic/v2/pkg/test/e2e/e2etest"
	"k8c.io/kubermatic/v2/pkg/util/wait"

	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// how long KKP can take to create or restore its RBAC objects.
	reconcileTimeout = 2 * time.Minute
	cleanupTimeout   = 30 * time.Second

	// must not divide the timeouts evenly. otherwise the last attempt starts at
	// the deadline, and its rate limiter error hides the useful last error.
	pollInterval = 700 * time.Millisecond
)

// the ClusterRole and its ClusterRoleBinding have the same name.
var viewers = types.NamespacedName{Name: rbacusercluster.ResourceViewerName}

// Run changes the ClusterRole and ClusterRoleBinding for viewers in the user
// cluster and expects KKP to restore them. It needs no worker nodes. If KKP does
// not restore them, the cleanup does.
func Run(ctx context.Context, t e2etest.T, env e2etest.Env) {
	client := env.UserClusterClient

	var (
		role    *rbacv1.ClusterRole
		binding *rbacv1.ClusterRoleBinding
	)

	e2etest.Step(t, "find the ClusterRole and the ClusterRoleBinding", func() error {
		return waitFor(ctx, func(ctx context.Context) (err error) {
			if role, err = getRole(ctx, client); err != nil {
				return err
			}
			if len(role.Rules) == 0 {
				return errors.New("ClusterRole has no rules")
			}

			binding, err = getBinding(ctx, client)
			return err
		})
	})

	t.Cleanup(func() {
		// the context of the test can be cancelled already
		ctx := context.WithoutCancel(ctx)

		cleanup(ctx, t, "ClusterRole", func(ctx context.Context) (bool, error) {
			return restoreRole(ctx, client, role)
		})
		cleanup(ctx, t, "ClusterRoleBinding", func(ctx context.Context) (bool, error) {
			return restoreBinding(ctx, client, binding)
		})
	})

	e2etest.Step(t, "delete the ClusterRole and wait until KKP creates it again", func() error {
		if err := client.Delete(ctx, role); err != nil {
			return fmt.Errorf("failed to delete ClusterRole: %w", err)
		}

		return waitForRole(ctx, client, role)
	})

	e2etest.Step(t, "remove a rule from the ClusterRole and wait until KKP restores it", func() error {
		current, err := getRole(ctx, client)
		if err != nil {
			return err
		}

		changed := current.DeepCopy()
		changed.Rules = changed.Rules[1:]
		if err := client.Patch(ctx, changed, ctrlruntimeclient.MergeFrom(current)); err != nil {
			return fmt.Errorf("failed to remove a rule from ClusterRole: %w", err)
		}

		return waitForRole(ctx, client, current)
	})

	e2etest.Step(t, "delete the ClusterRoleBinding and wait until KKP creates it again", func() error {
		if err := client.Delete(ctx, binding); err != nil {
			return fmt.Errorf("failed to delete ClusterRoleBinding: %w", err)
		}

		return waitForBinding(ctx, client, binding)
	})

	e2etest.Step(t, "remove the subjects from the ClusterRoleBinding and wait until KKP restores them", func() error {
		current, err := getBinding(ctx, client)
		if err != nil {
			return err
		}

		// the roleRef of a ClusterRoleBinding cannot be changed, only its subjects
		changed := current.DeepCopy()
		changed.Subjects = nil
		if err := client.Patch(ctx, changed, ctrlruntimeclient.MergeFrom(current)); err != nil {
			return fmt.Errorf("failed to remove the subjects from ClusterRoleBinding: %w", err)
		}

		return waitForBinding(ctx, client, current)
	})
}

// waitForRole waits until the ClusterRole was written again after old was read,
// and has the same rules as old. The resource version check makes sure that a
// client with a cache does not return old itself.
func waitForRole(ctx context.Context, client ctrlruntimeclient.Client, old *rbacv1.ClusterRole) error {
	return waitFor(ctx, func(ctx context.Context) error {
		role, err := getRole(ctx, client)
		if err != nil {
			return err
		}
		if role.ResourceVersion == old.ResourceVersion {
			return errors.New("ClusterRole has not changed yet")
		}
		if !equality.Semantic.DeepEqual(role.Rules, old.Rules) {
			return fmt.Errorf("ClusterRole does not have its original rules:\n%s", diff.ObjectDiff(old.Rules, role.Rules))
		}

		return nil
	})
}

// waitForBinding does the same as waitForRole for the ClusterRoleBinding.
func waitForBinding(ctx context.Context, client ctrlruntimeclient.Client, old *rbacv1.ClusterRoleBinding) error {
	return waitFor(ctx, func(ctx context.Context) error {
		binding, err := getBinding(ctx, client)
		if err != nil {
			return err
		}
		if binding.ResourceVersion == old.ResourceVersion {
			return errors.New("ClusterRoleBinding has not changed yet")
		}
		if !equality.Semantic.DeepEqual(binding.RoleRef, old.RoleRef) || !equality.Semantic.DeepEqual(binding.Subjects, old.Subjects) {
			return fmt.Errorf("ClusterRoleBinding binds %v to %v, expected %v to %v", binding.RoleRef, binding.Subjects, old.RoleRef, old.Subjects)
		}

		return nil
	})
}

func waitFor(ctx context.Context, condition func(ctx context.Context) error) error {
	return wait.PollImmediate(ctx, pollInterval, reconcileTimeout, func(ctx context.Context) (transient error, terminal error) {
		return condition(ctx), nil
	})
}

// cleanup calls restore until it succeeds. KKP can write the same object at the
// same time, so an error such as a conflict only leads to a new attempt.
func cleanup(ctx context.Context, t e2etest.T, kind string, restore func(ctx context.Context) (changed bool, err error)) {
	t.Helper()

	restored := false
	err := wait.PollImmediate(ctx, pollInterval, cleanupTimeout, func(ctx context.Context) (transient error, terminal error) {
		changed, err := restore(ctx)
		restored = changed && err == nil
		return err, nil
	})

	switch {
	case err != nil:
		t.Logf("Cleanup: failed to make sure that the %s is restored: %v", kind, err)
	case restored:
		t.Logf("Cleanup: KKP did not restore the %s, so the cleanup restored it", kind)
	}
}

// restoreRole makes one attempt to bring back the original ClusterRole. It
// returns false if there was nothing to do.
func restoreRole(ctx context.Context, client ctrlruntimeclient.Client, original *rbacv1.ClusterRole) (bool, error) {
	current, err := getRole(ctx, client)
	if apierrors.IsNotFound(err) {
		role := original.DeepCopy()
		role.ResourceVersion = ""
		return true, client.Create(ctx, role)
	}
	if err != nil {
		return false, err
	}
	if equality.Semantic.DeepEqual(current.Rules, original.Rules) {
		return false, nil
	}

	current.Rules = original.Rules
	return true, client.Update(ctx, current)
}

// restoreBinding makes one attempt to bring back the original ClusterRoleBinding.
// It returns false if there was nothing to do.
func restoreBinding(ctx context.Context, client ctrlruntimeclient.Client, original *rbacv1.ClusterRoleBinding) (bool, error) {
	current, err := getBinding(ctx, client)
	if apierrors.IsNotFound(err) {
		binding := original.DeepCopy()
		binding.ResourceVersion = ""
		return true, client.Create(ctx, binding)
	}
	if err != nil {
		return false, err
	}
	if equality.Semantic.DeepEqual(current.Subjects, original.Subjects) {
		return false, nil
	}

	current.Subjects = original.Subjects
	return true, client.Update(ctx, current)
}

func getRole(ctx context.Context, client ctrlruntimeclient.Client) (*rbacv1.ClusterRole, error) {
	role := &rbacv1.ClusterRole{}
	if err := client.Get(ctx, viewers, role); err != nil {
		return nil, fmt.Errorf("failed to get ClusterRole: %w", err)
	}

	return role, nil
}

func getBinding(ctx context.Context, client ctrlruntimeclient.Client) (*rbacv1.ClusterRoleBinding, error) {
	binding := &rbacv1.ClusterRoleBinding{}
	if err := client.Get(ctx, viewers, binding); err != nil {
		return nil, fmt.Errorf("failed to get ClusterRoleBinding: %w", err)
	}

	return binding, nil
}
