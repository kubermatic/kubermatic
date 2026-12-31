//go:build ee && integration

/*
                  Kubermatic Enterprise Read-Only License
                         Version 1.0 ("KERO-1.0”)
                     Copyright © 2026 Kubermatic GmbH

   1.	You may only view, read and display for studying purposes the source
      code of the software licensed under this license, and, to the extent
      explicitly provided under this license, the binary code.
   2.	Any use of the software which exceeds the foregoing right, including,
      without limitation, its execution, compilation, copying, modification
      and distribution, is expressly prohibited.
   3.	THE SOFTWARE IS PROVIDED “AS IS”, WITHOUT WARRANTY OF ANY KIND,
      EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
      MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT.
      IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY
      CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT,
      TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE
      SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

   END OF TERMS AND CONDITIONS
*/

package groupprojectbinding_test

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/operator/common"
	kubermaticresources "k8c.io/kubermatic/v2/pkg/controller/operator/master/resources/kubermatic"
	kuberneteshelper "k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/test/fake"
	"k8c.io/kubermatic/v2/pkg/test/testenv"
	"k8c.io/kubermatic/v2/pkg/webhook/groupprojectbinding/validation"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

const (
	pollInterval = 100 * time.Millisecond
	pollTimeout  = 30 * time.Second

	testGroup = "devs"

	// cleanupFinalizer is the finalizer of the GroupProjectBinding sync controller.
	cleanupFinalizer = "kubermatic.k8c.io/cleanup-seed-group-project-bindings"
)

// TestWebhookWithDuplicateBindings sends requests through the API server to the real webhook.
// The pairs of duplicates stand for bindings from before the webhook refused duplicates.
func TestWebhookWithDuplicateBindings(t *testing.T) {
	ctx := t.Context()

	webhookConfig := genWebhookConfig(t)
	env := testenv.Start(t, testenv.WithValidatingWebhooks(webhookConfig))
	cachedClient := startWebhook(t, env)

	deleteBoth := []*kubermaticv1.GroupProjectBinding{
		genBinding("both-1", "delete-both", testGroup),
		genBinding("both-2", "delete-both", testGroup),
	}
	deleteOne := []*kubermaticv1.GroupProjectBinding{
		genBinding("one-1", "delete-one", testGroup),
		genBinding("one-2", "delete-one", testGroup),
	}
	changeRole := []*kubermaticv1.GroupProjectBinding{
		genBinding("role-1", "change-role", testGroup),
		genBinding("role-2", "change-role", testGroup),
	}
	duplicates := slices.Concat(deleteBoth, deleteOne, changeRole)
	createWithoutWebhook(t, env.Client, webhookConfig, duplicates...)
	waitForCache(t, cachedClient, duplicates...)

	t.Run("both duplicates can be deleted", func(t *testing.T) {
		for _, binding := range deleteBoth {
			if err := env.Client.Delete(ctx, binding); err != nil {
				t.Fatalf("failed to delete binding %s: %v", binding.Name, err)
			}
		}

		for _, binding := range deleteBoth {
			if err := env.Client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), binding); err != nil {
				t.Fatalf("binding %s must exist until its finalizer is removed: %v", binding.Name, err)
			}
			if binding.DeletionTimestamp == nil {
				t.Fatalf("binding %s has no deletionTimestamp", binding.Name)
			}
		}

		for _, binding := range deleteBoth {
			if err := kuberneteshelper.TryRemoveFinalizer(ctx, env.Client, binding, cleanupFinalizer); err != nil {
				t.Fatalf("failed to finish the deletion: %v", err)
			}
		}

		for _, binding := range deleteBoth {
			expectGone(t, env.Client, binding)
		}
	})

	t.Run("deleting one duplicate keeps the other", func(t *testing.T) {
		deleted, kept := deleteOne[0], deleteOne[1]

		if err := env.Client.Delete(ctx, deleted); err != nil {
			t.Fatalf("failed to delete binding: %v", err)
		}
		if err := kuberneteshelper.TryRemoveFinalizer(ctx, env.Client, deleted, cleanupFinalizer); err != nil {
			t.Fatalf("failed to finish the deletion: %v", err)
		}
		expectGone(t, env.Client, deleted)

		if err := env.Client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(kept), kept); err != nil {
			t.Fatalf("failed to get the other binding: %v", err)
		}
		if kept.DeletionTimestamp != nil {
			t.Fatal("the other binding is being deleted, too")
		}
	})

	t.Run("changing the role of a duplicate is refused", func(t *testing.T) {
		changed := changeRole[0]
		changed.Spec.Role = "viewers"
		if err := env.Client.Update(ctx, changed); !isDuplicateError(err, "change-role") {
			t.Fatalf("expected the role change to be refused, got: %v", err)
		}
	})

	t.Run("creating a duplicate is refused", func(t *testing.T) {
		existing := genBinding("create-1", "create", testGroup)
		if err := env.Client.Create(ctx, existing); err != nil {
			t.Fatalf("failed to create the first binding: %v", err)
		}
		waitForCache(t, cachedClient, existing)

		if err := env.Client.Create(ctx, genBinding("create-2", "create", testGroup)); !isDuplicateError(err, "create") {
			t.Fatalf("expected the duplicate to be refused, got: %v", err)
		}
	})

	t.Run("changing the group into a duplicate is refused", func(t *testing.T) {
		existing := genBinding("update-1", "update", testGroup)
		changed := genBinding("update-2", "update", "ops")
		for _, binding := range []*kubermaticv1.GroupProjectBinding{existing, changed} {
			if err := env.Client.Create(ctx, binding); err != nil {
				t.Fatalf("failed to create binding %s: %v", binding.Name, err)
			}
		}
		waitForCache(t, cachedClient, existing, changed)

		changed.Spec.Group = testGroup
		if err := env.Client.Update(ctx, changed); !isDuplicateError(err, "update") {
			t.Fatalf("expected the group change to be refused, got: %v", err)
		}
	})
}

// genWebhookConfig returns the configuration that the KKP operator installs.
func genWebhookConfig(t *testing.T) *admissionregistrationv1.ValidatingWebhookConfiguration {
	t.Helper()

	cfg := &kubermaticv1.KubermaticConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: "kubermatic", Namespace: "kubermatic"},
	}

	// envtest replaces the CA bundle, so the content does not matter
	caSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: common.WebhookServingCASecretName, Namespace: cfg.Namespace},
		Data:       map[string][]byte{resources.CACertSecretKey: []byte("dummy")},
	}
	client := fake.NewClientBuilder().WithObjects(caSecret).Build()

	name, reconciler := kubermaticresources.GroupProjectBindingValidatingWebhookConfigurationReconciler(t.Context(), cfg, client)()
	hook, err := reconciler(&admissionregistrationv1.ValidatingWebhookConfiguration{})
	if err != nil {
		t.Fatalf("failed to generate webhook configuration: %v", err)
	}
	hook.Name = name

	return hook
}

// startWebhook serves the webhook like cmd/kubermatic-webhook until the test ends. It returns
// the cached client that the validator uses.
func startWebhook(t *testing.T, env *testenv.Environment) ctrlruntimeclient.Client {
	t.Helper()

	mgr, err := ctrl.NewManager(env.Config, ctrl.Options{
		Scheme:        env.Scheme,
		Metrics:       metricsserver.Options{BindAddress: "0"},
		WebhookServer: webhook.NewServer(env.WebhookOptions),
	})
	if err != nil {
		t.Fatalf("failed to create manager: %v", err)
	}

	validator := validation.NewValidator(mgr.GetClient())
	if err := builder.WebhookManagedBy(mgr, &kubermaticv1.GroupProjectBinding{}).WithValidator(validator).Complete(); err != nil {
		t.Fatalf("failed to set up webhook: %v", err)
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

// createWithoutWebhook creates the bindings while the webhook configuration is deleted. It
// returns when the webhook refuses duplicates again.
func createWithoutWebhook(t *testing.T, client ctrlruntimeclient.Client, webhookConfig *admissionregistrationv1.ValidatingWebhookConfiguration, bindings ...*kubermaticv1.GroupProjectBinding) {
	t.Helper()
	ctx := t.Context()

	if err := client.Delete(ctx, webhookConfig); err != nil {
		t.Fatalf("failed to delete webhook configuration: %v", err)
	}

	// the API server needs a moment to notice that the configuration is gone or back
	for _, binding := range bindings {
		var lastErr error
		if err := wait.PollUntilContextTimeout(ctx, pollInterval, pollTimeout, true, func(ctx context.Context) (bool, error) {
			lastErr = client.Create(ctx, binding)
			return lastErr == nil, nil
		}); err != nil {
			t.Fatalf("failed to create binding %s without the webhook: %v", binding.Name, lastErr)
		}
	}

	webhookConfig.ResourceVersion = ""
	if err := client.Create(ctx, webhookConfig); err != nil {
		t.Fatalf("failed to create webhook configuration again: %v", err)
	}

	projectID := bindings[0].Spec.ProjectID
	var lastErr error
	if err := wait.PollUntilContextTimeout(ctx, pollInterval, pollTimeout, true, func(ctx context.Context) (bool, error) {
		lastErr = client.Create(ctx, genBinding("probe", projectID, testGroup), ctrlruntimeclient.DryRunAll)
		return isDuplicateError(lastErr, projectID), nil
	}); err != nil {
		t.Fatalf("webhook did not become active again, last create returned: %v", lastErr)
	}
}

// waitForCache waits until the validator can see the bindings.
func waitForCache(t *testing.T, cachedClient ctrlruntimeclient.Client, bindings ...*kubermaticv1.GroupProjectBinding) {
	t.Helper()

	for _, binding := range bindings {
		var lastErr error
		if err := wait.PollUntilContextTimeout(t.Context(), pollInterval, pollTimeout, true, func(ctx context.Context) (bool, error) {
			lastErr = cachedClient.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(binding), &kubermaticv1.GroupProjectBinding{})
			return lastErr == nil, nil
		}); err != nil {
			t.Fatalf("binding %s is not in the cache: %v", binding.Name, lastErr)
		}
	}
}

func expectGone(t *testing.T, client ctrlruntimeclient.Client, binding *kubermaticv1.GroupProjectBinding) {
	t.Helper()

	err := client.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(binding), &kubermaticv1.GroupProjectBinding{})
	if !apierrors.IsNotFound(err) {
		t.Fatalf("expected binding %s to be gone, got error: %v", binding.Name, err)
	}
}

// isDuplicateError checks the message, because an unreachable webhook refuses requests, too.
func isDuplicateError(err error, projectID string) bool {
	return err != nil && strings.Contains(err.Error(), fmt.Sprintf("group %q is already bound to project %q", testGroup, projectID))
}

func genBinding(name, projectID, group string) *kubermaticv1.GroupProjectBinding {
	return &kubermaticv1.GroupProjectBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Finalizers: []string{cleanupFinalizer},
		},
		Spec: kubermaticv1.GroupProjectBindingSpec{
			Group:     group,
			ProjectID: projectID,
			Role:      "editors",
		},
	}
}
