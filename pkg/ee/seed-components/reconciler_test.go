//go:build ee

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
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

// The Seed from the cache can be older than the last status. If the controller wrote the old values back, two
// values would replace each other forever, because each change of the Seed starts the next reconciliation.
func TestOldSeedDoesNotRestoreOldStatus(t *testing.T) {
	const componentName = "example"

	seed := &kubermaticv1.Seed{}
	seed.Name = "europe"
	seed.Namespace = "kubermatic"
	seed.Finalizers = []string{CleanupFinalizer}
	seed.Status.Components = map[kubermaticv1.SeedComponentName]kubermaticv1.SeedComponentStatus{
		componentName: {ManifestSecretName: "old", Version: "v1.0.0"},
	}

	current := seed.DeepCopy()
	current.Status.Components[componentName] = kubermaticv1.SeedComponentStatus{ManifestSecretName: "new", Version: "v2.0.0"}
	masterClient := fake.NewClientBuilder().WithObjects(current).Build()

	secret, err := manifest.NewSecret(componentName, seed.Namespace, []*unstructured.Unstructured{newNamespace(componentName)})
	if err != nil {
		t.Fatalf("Failed to create Secret: %v", err)
	}
	cluster := &seedCluster{
		client:  fake.NewClientBuilder().WithObjects(secret).Build(),
		watched: map[kubermaticv1.SeedComponentName]struct{}{},
	}

	waiting := &NotReadyError{Reason: "Waiting", Message: "waiting"}
	component := Component{
		Name:            componentName,
		Enabled:         func(*kubermaticv1.Seed) bool { return false },
		Busy:            func(context.Context, ctrlruntimeclient.Client) error { return waiting },
		ReadyCondition:  "ExampleReady",
		UsableCondition: "ExampleUsable",
		Usable:          func(context.Context, ctrlruntimeclient.Client) error { return nil },
	}

	r := &reconciler{masterClient: masterClient, components: []Component{component}}
	if err := r.reconcile(t.Context(), zap.NewNop().Sugar(), seed, cluster); err != nil {
		t.Fatalf("Failed to reconcile: %v", err)
	}

	if err := masterClient.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(seed), current); err != nil {
		t.Fatalf("Failed to get Seed: %v", err)
	}
	if reason := current.Status.Conditions[component.ReadyCondition].Reason; reason != waiting.Reason {
		t.Errorf("Expected the condition to be updated, but got reason %q", reason)
	}
	if status := current.Status.Components[component.Name]; status.ManifestSecretName != "new" || status.Version != "v2.0.0" {
		t.Errorf("Expected the current status to stay, but got %+v", status)
	}
}

func TestSeedDeletedBeforeFinalizer(t *testing.T) {
	seed := &kubermaticv1.Seed{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: "kubermatic", Finalizers: []string{"example.org/other"}}}
	client := fake.NewClientBuilder().WithObjects(seed).Build()
	if err := client.Delete(t.Context(), seed.DeepCopy()); err != nil {
		t.Fatal(err)
	}
	component := Component{Name: "test", Enabled: func(*kubermaticv1.Seed) bool { return true }}
	component.SecretNames = func(*kubermaticv1.Seed) []string {
		t.Fatal("Started installing a component without the finalizer")
		return nil
	}
	r := reconciler{masterClient: client, components: []Component{component}}
	cluster := &seedCluster{client: fake.NewClientBuilder().Build(), watched: map[kubermaticv1.SeedComponentName]struct{}{}}
	if err := r.reconcile(t.Context(), zap.NewNop().Sugar(), seed, cluster); err != nil {
		t.Fatal(err)
	}
}

func TestRemoveTerminatingManifest(t *testing.T) {
	ctx := t.Context()
	objects, err := manifest.Parse([]byte(`apiVersion: v1
kind: ConfigMap
metadata: {name: owned, namespace: server}
`))
	require.NoError(t, err)
	secret, err := manifest.NewSecret("server", "kubermatic", objects)
	require.NoError(t, err)
	client := ctrlruntimefakeclient.NewClientBuilder().WithReturnManagedFields().WithObjects(secret).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
			return errors.New("admission refused creation")
		},
	}).Build()
	_, err = manifest.Owner("server").Apply(ctx, client, objects)
	require.NoError(t, err)
	require.NoError(t, client.Delete(ctx, secret))
	seed := &kubermaticv1.Seed{ObjectMeta: metav1.ObjectMeta{Name: "test", Namespace: secret.Namespace, Finalizers: []string{CleanupFinalizer}}}
	component := Component{Name: "server", Enabled: func(*kubermaticv1.Seed) bool { return false }, Busy: func(context.Context, ctrlruntimeclient.Client) error { return nil }}
	r := &reconciler{masterClient: fake.NewClientBuilder().WithObjects(seed).Build(), components: []Component{component}}
	cluster := &seedCluster{client: client, watched: map[kubermaticv1.SeedComponentName]struct{}{}}
	require.NoError(t, r.reconcile(ctx, zap.NewNop().Sugar(), seed, cluster))
	require.True(t, apierrors.IsNotFound(client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(objects[0]), &corev1.ConfigMap{})))
	require.True(t, apierrors.IsNotFound(client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(secret), &corev1.Secret{})))
}
