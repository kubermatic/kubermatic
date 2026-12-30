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

package seedcomponents

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func dropInventory(t *testing.T, client ctrlruntimeclient.Client, secret *corev1.Secret) {
	t.Helper()
	secret = secret.DeepCopy()
	secret.Finalizers = nil
	require.NoError(t, client.Update(t.Context(), secret))
	require.NoError(t, client.Delete(t.Context(), secret))
}

func (f *componentTest) install(t *testing.T) {
	t.Helper()
	require.NoError(t, wait.PollUntilContextTimeout(t.Context(), 50*time.Millisecond, 20*time.Second, true, func(context.Context) (bool, error) {
		err := f.run(t)
		return f.seed.Status.Components[f.r.components[0].Name].ManifestSecretName != "", err
	}))
}

func TestInventoryRecovery(t *testing.T) {
	f := newComponentTest(t)
	f.install(t)
	remote := f.r.seeds[f.seed.Name]
	for _, tc := range []struct {
		name        string
		lost, valid bool
	}{
		{name: "intact"},
		{name: "lost", lost: true},
		{name: "rollback", lost: true, valid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			key := ctrlruntimeclient.ObjectKey{Name: tc.name}
			shared := strings.Replace(sharedRole, "name: shared", "name: "+key.Name, 1)
			a, source := componentWithManifest(t, f.master, tc.name+"-alpha", update)
			b, input := componentWithManifest(t, f.master, tc.name+"-beta", update)
			f.r.components = []Component{a, b}
			require.NoError(t, f.run(t))
			first := f.seed.Status.Components[a.Name].ManifestSecretName
			previous := f.seed.Status.Components[b.Name]
			source.Data[manifestsKey] = []byte(shared + badService + update)
			require.NoError(t, f.master.Update(ctx, source))
			require.ErrorContains(t, f.run(t), "invalid")
			role := &rbacv1.ClusterRole{}
			require.NoError(t, f.cluster.Get(ctx, key, role))
			uid := role.UID
			revisions, err := manifest.List(ctx, f.cluster, string(a.Name), testNamespace, false)
			require.NoError(t, err)
			require.Len(t, revisions, 2)
			if tc.lost {
				idx := slices.IndexFunc(revisions, func(s manifest.Saved) bool { return s.Secret.Name != first })
				require.NotEqual(t, -1, idx)
				secret := revisions[idx].Secret
				dropInventory(t, f.cluster, secret)
				require.NoError(t, f.cluster.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secret.Name, Namespace: testNamespace, Labels: secret.Labels}}))
				remote.client = testSeedClient{Client: f.cluster, denySecret: secret.Name}
				err = f.run(t)
				remote.client = f.cluster
				require.ErrorContains(t, err, "admission refused creation")
				remaining, err := manifest.List(ctx, f.cluster, string(a.Name), testNamespace, false)
				require.NoError(t, err)
				require.Len(t, remaining, 1)
				require.Equal(t, first, remaining[0].Secret.Name)
			}
			if tc.valid {
				source.Data[manifestsKey] = []byte(update)
				require.NoError(t, f.master.Update(ctx, source))
			} else {
				require.NoError(t, f.master.Delete(ctx, source))
			}
			input.Data[manifestsKey] = []byte(shared + update)
			require.NoError(t, f.master.Update(ctx, input))
			for range 2 {
				slices.Reverse(f.r.components)
				require.NoError(t, f.run(t))
				require.Equal(t, ReasonResourceOwnershipConflict, f.seed.Status.Conditions[b.ReadyCondition].Reason)
				require.Equal(t, previous, f.seed.Status.Components[b.Name])
			}
			f.r.components[1].Enabled = func(*kubermaticv1.Seed) bool { return false }
			require.NoError(t, f.run(t))
			require.NoError(t, f.cluster.Get(ctx, key, role))
			require.Equal(t, uid, role.UID)
		})
	}

	t.Run("failed cleanup", func(t *testing.T) {
		ctx := t.Context()
		a, _ := componentWithManifest(t, f.master, "broken", update)
		g, _ := componentWithManifest(t, f.master, "independent", update)
		f.r.components = []Component{a, g}
		damaged, err := manifest.NewSecret(string(a.Name), testNamespace, nil)
		require.NoError(t, err)
		damaged.Data[manifestsKey] = []byte("damaged")
		require.NoError(t, f.cluster.Create(ctx, damaged))
		require.NoError(t, f.cluster.Delete(ctx, damaged))
		remote.client = testSeedClient{Client: f.cluster, denyPatch: damaged.Name}
		err = f.run(t)
		remote.client = f.cluster
		require.ErrorContains(t, err, "admission refused finalizer removal")
		require.Equal(t, ReasonReconcilingFailed, f.seed.Status.Conditions[a.ReadyCondition].Reason)
		require.NoError(t, f.cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: g.Namespace, Name: g.MainContainer.Name}, &appsv1.Deployment{}))
		require.NoError(t, f.run(t))
		require.True(t, apierrors.IsNotFound(f.cluster.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(damaged), damaged)))
	})
}

func TestInventoryRepair(t *testing.T) {
	f := newComponentTest(t)
	ctx := t.Context()
	component := f.r.components[0]
	f.install(t)
	remote := f.r.seeds[f.seed.Name]
	key := ctrlruntimeclient.ObjectKey{Name: f.seed.Status.Components[component.Name].ManifestSecretName, Namespace: testNamespace}

	for _, tc := range []struct {
		name  string
		stale bool
	}{
		{name: "deleted with stale cache", stale: true},
		{name: "mutable with matching data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			saved := &corev1.Secret{}
			require.NoError(t, f.cluster.Get(ctx, key, saved))
			dropInventory(t, f.cluster, saved)
			if tc.stale {
				remote.client = testSeedClient{Client: f.cluster, staleSecret: saved}
			} else {
				require.NoError(t, f.cluster.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace}, Data: saved.Data}))
			}
			err := f.run(t)
			remote.client = f.cluster
			require.NoError(t, err)
			actual := &corev1.Secret{}
			require.NoError(t, f.cluster.Get(ctx, key, actual))
			require.NotEqual(t, saved.UID, actual.UID)
			require.Equal(t, saved.Data, actual.Data)
			actual.Data[manifestsKey] = []byte("edited")
			require.True(t, apierrors.IsInvalid(f.cluster.Update(ctx, actual)))
		})
	}

	for _, suffix := range []string{"", "-recovery"} {
		t.Run("longer component name"+suffix, func(t *testing.T) {
			other, err := manifest.NewSecret(string(component.Name)+"-manifest-beta", testNamespace, nil)
			require.NoError(t, err)
			other.Name += suffix
			other.Labels = nil
			require.NoError(t, f.cluster.Create(ctx, other))
			require.NoError(t, f.cluster.Delete(ctx, other))
			require.NoError(t, f.run(t))
			require.NoError(t, f.cluster.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(other), other))
			require.NotEmpty(t, other.Finalizers)
		})
	}
}

func TestSeedCleanupAfterLostAccess(t *testing.T) {
	f := newComponentTest(t)
	ctx := t.Context()
	component := &f.r.components[0]
	f.seed.Finalizers = []string{"example.com/other"}
	require.NoError(t, f.master.Update(ctx, f.seed))
	f.install(t)
	cluster := f.r.seeds[f.seed.Name]
	server := ctrlruntimeclient.ObjectKey{Namespace: component.Namespace, Name: component.MainContainer.Name}
	saved := ctrlruntimeclient.ObjectKey{Namespace: testNamespace, Name: f.seed.Status.Components[component.Name].ManifestSecretName}
	require.NoError(t, f.master.Delete(ctx, f.seed))
	for _, tc := range []struct {
		name      string
		connected bool
		cause     string
	}{
		{name: "manager missing", cause: "kubeconfig"},
		{name: "API offline", connected: true, cause: "API access"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			delete(f.r.seeds, f.seed.Name)
			if tc.connected {
				cluster.client = testSeedClient{Client: f.cluster, offline: true}
				f.r.seeds[f.seed.Name] = cluster
			}
			err := f.run(t)
			if tc.connected {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
			}
			require.Contains(t, f.seed.Finalizers, CleanupFinalizer)
			require.NoError(t, f.cluster.Get(ctx, server, &appsv1.Deployment{}))
			require.NoError(t, f.cluster.Get(ctx, saved, &corev1.Secret{}))
			ready := f.seed.Status.Conditions[component.ReadyCondition]
			require.Equal(t, corev1.ConditionFalse, ready.Status)
			require.Equal(t, ReasonReconcilingFailed, ready.Reason)
			require.Contains(t, ready.Message, "cleanup")
			require.Contains(t, ready.Message, tc.cause)
		})
	}
	current := &appsv1.Deployment{}
	require.NoError(t, f.cluster.Get(ctx, server, current))
	uid := current.UID
	component.Busy = func(ctx context.Context, client ctrlruntimeclient.Client) error {
		serverState := &appsv1.Deployment{}
		if err := client.Get(ctx, server, serverState); err != nil {
			return err
		}
		if serverState.Annotations["example.com/idle"] != "true" {
			return &NotReadyError{Reason: "Busy", Message: "backup running"}
		}
		return nil
	}
	// the lifecycle controller starts a new manager when the kubeconfig returns
	f.start(t)
	f.waitForReady(t, corev1.ConditionFalse, "Busy")
	require.Contains(t, f.seed.Finalizers, CleanupFinalizer)
	require.NoError(t, f.cluster.Get(ctx, saved, &corev1.Secret{}))
	require.NoError(t, f.cluster.Get(ctx, server, current))
	require.Equal(t, uid, current.UID)
	current.Annotations = map[string]string{"example.com/idle": "true"}
	require.NoError(t, f.cluster.Update(ctx, current))
	key := ctrlruntimeclient.ObjectKeyFromObject(f.seed)
	require.NoError(t, wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 20*time.Second, true, func(ctx context.Context) (bool, error) {
		err := f.master.Get(ctx, key, f.seed)
		return slices.Equal(f.seed.Finalizers, []string{"example.com/other"}), err
	}))
	require.True(t, apierrors.IsNotFound(f.cluster.Get(ctx, server, &appsv1.Deployment{})))
	require.True(t, apierrors.IsNotFound(f.cluster.Get(ctx, saved, &corev1.Secret{})))
	require.NotContains(t, f.seed.Status.Components, component.Name)
}
