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
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/util"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimeconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const testNamespace = "kubermatic"

func newTestCluster(t *testing.T, crds ...string) (manager.Manager, ctrlruntimeclient.Client) {
	t.Helper()
	env := &envtest.Environment{CRDDirectoryPaths: crds, ErrorIfCRDPathMissing: true}
	cfg, err := env.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, env.Stop()) })

	s := runtime.NewScheme()
	require.NoError(t, scheme.AddToScheme(s))
	require.NoError(t, kubermaticv1.AddToScheme(s))
	require.NoError(t, apiextensionsv1.AddToScheme(s))
	mgr, err := manager.New(cfg, manager.Options{
		Scheme:     s,
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Controller: ctrlruntimeconfig.Controller{SkipNameValidation: ptr.To(true)},
	})
	require.NoError(t, err)
	client, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: s})
	require.NoError(t, err)
	require.NoError(t, client.Create(t.Context(), newNamespace(testNamespace)))
	return mgr, client
}

func exampleComponent() Component {
	return Component{
		Name: "example", Namespace: "example", Chart: "example", VersionValue: "tag",
		MainContainer: manifest.ContainerRef{Kind: appsv1.SchemeGroupVersion.WithKind("Deployment").GroupKind(), Name: "server", Container: "main"},
		Enabled:       func(seed *kubermaticv1.Seed) bool { return seed.Annotations["example.com/enabled"] == "true" },
		Customization: func(seed *kubermaticv1.Seed) kubermaticv1.ComponentCustomization {
			var custom kubermaticv1.ComponentCustomization
			if name := seed.Annotations["example.com/manifest"]; name != "" {
				custom.ManifestsSecretRef = &kubermaticv1.SecretNameReference{Name: name}
			}
			return custom
		},
		SecretNames:    func(*kubermaticv1.Seed) []string { return nil },
		Values:         func(*Input) (*manifest.Values, error) { return &manifest.Values{}, nil },
		PodSettings:    func(*kubermaticv1.Seed) []manifest.PodSettings { return nil },
		Objects:        func(*Input) ([]ctrlruntimeclient.Object, error) { return nil, nil },
		Busy:           func(context.Context, ctrlruntimeclient.Client) error { return nil },
		Usable:         func(context.Context, ctrlruntimeclient.Client) error { return nil },
		ReadyCondition: "ExampleReady", UsableCondition: "ExampleUsable",
	}
}

func TestSeedComponentLifecycle(t *testing.T) {
	ctx := t.Context()
	masterMgr, master := newTestCluster(t, "../../crd/k8c.io/kubermatic.k8c.io_seeds.yaml", "../../crd/k8c.io/kubermatic.k8c.io_kubermaticconfigurations.yaml")
	seedMgr, cluster := newTestCluster(t)
	require.NoError(t, masterMgr.Add(seedMgr))
	config := &kubermaticv1.KubermaticConfiguration{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace}}
	config.Spec.CABundle.Name = "ca-bundle"
	require.NoError(t, master.Create(ctx, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: config.Spec.CABundle.Name},
		Data:       map[string]string{resources.CABundleConfigMapKey: certificates.NewFakeCABundle().String()},
	}))
	getConfig := func(context.Context) (*kubermaticv1.KubermaticConfiguration, error) { return config, nil }
	seed := &kubermaticv1.Seed{ObjectMeta: metav1.ObjectMeta{Name: "europe", Namespace: testNamespace, Annotations: map[string]string{"example.com/enabled": "true"}}}
	require.NoError(t, master.Create(ctx, seed))
	util.SetSeedCondition(seed, kubermaticv1.SeedConditionClusterInitialized, corev1.ConditionTrue, "", "")
	require.NoError(t, master.Status().Update(ctx, seed))
	key := ctrlruntimeclient.ObjectKeyFromObject(seed)
	component := exampleComponent()
	log := zap.NewNop().Sugar()
	require.NoError(t, Add(masterMgr, masterMgr, map[string]manager.Manager{seed.Name: seedMgr}, log, testNamespace, "testdata", getConfig, 1, "", component))

	managerCtx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- masterMgr.Start(managerCtx) }()
	stop := sync.OnceFunc(func() {
		cancel()
		select {
		case err := <-done:
			require.NoError(t, err)
		case <-time.After(10 * time.Second):
			t.Fatal("manager did not stop")
		}
	})
	t.Cleanup(stop)

	waitForReady := func(status corev1.ConditionStatus, reason string) {
		t.Helper()
		err := wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 20*time.Second, true, func(ctx context.Context) (bool, error) {
			if err := master.Get(ctx, key, seed); err != nil {
				return false, err
			}
			condition := seed.Status.Conditions[component.ReadyCondition]
			return condition.Status == status && condition.Reason == reason, nil
		})
		require.NoError(t, err, "last status: %+v", seed.Status)
	}
	waitForReady(corev1.ConditionFalse, ReasonNotRunning)
	server := &appsv1.Deployment{}
	serverKey := ctrlruntimeclient.ObjectKey{Namespace: component.Namespace, Name: component.MainContainer.Name}
	require.NoError(t, cluster.Get(ctx, serverKey, server))
	require.Equal(t, "example.com/server:v1.0.0", server.Spec.Template.Spec.Containers[0].Image)
	// envtest has no Deployment controller
	finishRollout := func() {
		t.Helper()
		n := ptr.Deref(server.Spec.Replicas, 1)
		server.Status = appsv1.DeploymentStatus{ObservedGeneration: server.Generation, Replicas: n, UpdatedReplicas: n, ReadyReplicas: n, AvailableReplicas: n}
		require.NoError(t, cluster.Status().Update(ctx, server))
	}
	finishRollout()
	waitForReady(corev1.ConditionTrue, "")
	stop()

	// reconcile synchronously so the next resource versions cover exactly one pass
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(seedMgr.GetConfig())
	require.NoError(t, err)
	r := reconciler{
		log: log, masterClient: master, configGetter: getConfig, chartsDirectory: "testdata", components: []Component{component},
		seeds: map[string]*seedCluster{seed.Name: {
			manager: seedMgr, client: cluster, discovery: discoveryClient, watched: map[kubermaticv1.SeedComponentName]struct{}{},
		}},
	}
	run := func() error {
		t.Helper()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		require.NoError(t, master.Get(ctx, key, seed))
		return err
	}
	installed := seed.Status.Components[component.Name]
	require.Equal(t, "v1.0.0", installed.Version)
	saved := &corev1.Secret{}
	savedKey := ctrlruntimeclient.ObjectKey{Namespace: testNamespace, Name: installed.ManifestSecretName}
	require.NoError(t, cluster.Get(ctx, savedKey, saved))
	require.True(t, ptr.Deref(saved.Immutable, false))
	seedVersion, serverVersion, secretVersion := seed.ResourceVersion, server.ResourceVersion, saved.ResourceVersion
	require.NoError(t, run())
	require.NoError(t, cluster.Get(ctx, serverKey, server))
	require.NoError(t, cluster.Get(ctx, savedKey, saved))
	require.Equal(t, seedVersion, seed.ResourceVersion)
	require.Equal(t, serverVersion, server.ResourceVersion)
	require.Equal(t, secretVersion, saved.ResourceVersion)

	t.Run("chart without the server container", func(t *testing.T) {
		r.components[0].MainContainer.Container = "missing"
		defer func() { r.components[0] = component }()

		require.ErrorContains(t, run(), "container missing")
		require.Equal(t, corev1.ConditionFalse, seed.Status.Conditions[component.ReadyCondition].Status)
		require.Equal(t, installed, seed.Status.Components[component.Name])
		require.NoError(t, cluster.Get(ctx, serverKey, server))
		require.Equal(t, serverVersion, server.ResourceVersion)
	})

	// the manifest leaves the replica count to another controller
	server.Spec.Replicas = ptr.To[int32](0)
	require.NoError(t, cluster.Update(ctx, server))
	finishRollout()
	require.NoError(t, run())
	require.Equal(t, ReasonNotRunning, seed.Status.Conditions[component.ReadyCondition].Reason)
	require.NoError(t, cluster.Get(ctx, serverKey, server))
	server.Spec.Replicas = ptr.To[int32](1)
	require.NoError(t, cluster.Update(ctx, server))
	finishRollout()
	require.NoError(t, run())
	require.Equal(t, corev1.ConditionTrue, seed.Status.Conditions[component.ReadyCondition].Status)

	testComponentUpgrade(t, master, r.seeds[seed.Name], seed, component, run)

	require.NoError(t, cluster.Get(ctx, savedKey, saved))
	delete(saved.Labels, manifest.ComponentLabel)
	require.NoError(t, cluster.Update(ctx, saved))
	delete(seed.Annotations, "example.com/enabled")
	seed.Annotations["example.com/manifest"] = "override"
	require.NoError(t, master.Update(ctx, seed))
	require.NoError(t, run())
	require.NotContains(t, seed.Finalizers, CleanupFinalizer)
	require.NotContains(t, seed.Status.Components, component.Name)
	require.NotContains(t, seed.Status.Conditions, component.ReadyCondition)
	require.True(t, apierrors.IsNotFound(cluster.Get(ctx, serverKey, server)))
	require.True(t, apierrors.IsNotFound(cluster.Get(ctx, savedKey, saved)))
	require.NoError(t, cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Name: component.Namespace}, &corev1.Namespace{}))
	require.NoError(t, cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Name: "widgets.example.com"}, &apiextensionsv1.CustomResourceDefinition{}))
}

type staleServerClient struct {
	ctrlruntimeclient.Client
	cached *appsv1.Deployment
}

func (c staleServerClient) Get(ctx context.Context, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
	if server, ok := obj.(*appsv1.Deployment); ok && key == ctrlruntimeclient.ObjectKeyFromObject(c.cached) {
		c.cached.DeepCopyInto(server)
		return nil
	}
	return c.Client.Get(ctx, key, obj, opts...)
}

func testComponentUpgrade(t *testing.T, master ctrlruntimeclient.Client, remote *seedCluster, seed *kubermaticv1.Seed, component Component, run func() error) {
	t.Helper()
	const badService = `---
apiVersion: v1
kind: Service
metadata: {name: invalid}
spec: {ports: [{port: -1}]}
`
	const helper = `---
apiVersion: apps/v1
kind: Deployment
metadata: {name: helper}
spec:
  selector: {matchLabels: {app: helper}}
  template:
    metadata: {labels: {app: helper}}
    spec:
      containers: [{name: main, image: example.com/helper:v1}]
---
apiVersion: v1
kind: ConfigMap
metadata: {name: empty}
`
	const untouched = `---
apiVersion: v1
kind: ConfigMap
metadata: {name: existing}
data: {mode: changed}
`
	const otherRole = `---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: other}
rules: []
`
	const update = `---
apiVersion: apps/v1
kind: Deployment
metadata: {name: server}
spec:
  selector: {matchLabels: {app: server}}
  template:
    metadata: {labels: {app: server}}
    spec:
      containers: [{name: main, image: example.com/server:v2.0.0}]
`
	ctx := t.Context()
	cluster := remote.client
	existing := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "existing", Namespace: component.Namespace}}
	require.NoError(t, cluster.Create(ctx, existing))
	role, err := manifest.Parse([]byte(otherRole))
	require.NoError(t, err)
	applied, err := manifest.Owner("other").Apply(ctx, cluster, role)
	require.NoError(t, err)
	custom := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "override", Namespace: seed.Namespace},
		Data:       map[string][]byte{manifestsKey: []byte(helper + badService + untouched + otherRole + update)},
	}
	require.NoError(t, master.Create(ctx, custom))
	seed.Annotations["example.com/manifest"] = custom.Name
	require.NoError(t, master.Update(ctx, seed))
	require.ErrorContains(t, run(), "Service example/invalid")
	require.Equal(t, "v1.0.0", seed.Status.Components[component.Name].Version)
	empty := ctrlruntimeclient.ObjectKey{Namespace: component.Namespace, Name: "empty"}
	require.NoError(t, cluster.Get(ctx, empty, &corev1.ConfigMap{}))
	delete(seed.Annotations, "example.com/manifest")
	require.NoError(t, master.Update(ctx, seed))
	require.NoError(t, run())
	require.Equal(t, corev1.ConditionTrue, seed.Status.Conditions[component.ReadyCondition].Status)
	require.True(t, apierrors.IsNotFound(cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: component.Namespace, Name: "helper"}, &appsv1.Deployment{})))
	require.True(t, apierrors.IsNotFound(cluster.Get(ctx, empty, &corev1.ConfigMap{})), "rollback left the empty ConfigMap behind")
	current := &corev1.ConfigMap{}
	require.NoError(t, cluster.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(existing), current))
	require.Equal(t, existing.ResourceVersion, current.ResourceVersion)
	require.NoError(t, cluster.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(role[0]), role[0]))
	require.Equal(t, applied[0].GetResourceVersion(), role[0].GetResourceVersion())

	// the same error after the server update must not allow an automatic downgrade
	serverKey := ctrlruntimeclient.ObjectKey{Namespace: component.Namespace, Name: "server"}
	cached := &appsv1.Deployment{}
	require.NoError(t, cluster.Get(ctx, serverKey, cached))
	previous := seed.Status.Components[component.Name]
	custom.Data[manifestsKey] = []byte(update + badService)
	require.NoError(t, master.Update(ctx, custom))
	seed.Annotations["example.com/manifest"] = custom.Name
	require.NoError(t, master.Update(ctx, seed))
	require.ErrorContains(t, run(), "Service example/invalid")
	require.Equal(t, "v2.0.0", seed.Status.Components[component.Name].Version)
	delete(seed.Annotations, "example.com/manifest")
	require.NoError(t, master.Update(ctx, seed))
	require.NoError(t, run())
	require.Equal(t, ReasonDowngradeRefused, seed.Status.Conditions[component.ReadyCondition].Reason)
	server := &appsv1.Deployment{}
	require.NoError(t, cluster.Get(ctx, serverKey, server))
	require.Equal(t, "example.com/server:v2.0.0", server.Spec.Template.Spec.Containers[0].Image)
	// an interruption after apply can leave both status and the Deployment cache at v1
	seed.Status.Components[component.Name] = previous
	require.NoError(t, master.Status().Update(ctx, seed))
	remote.client = staleServerClient{Client: cluster, cached: cached}
	require.NoError(t, run())
	remote.client = cluster
	require.NoError(t, cluster.Get(ctx, serverKey, server))
	require.Equal(t, "example.com/server:v2.0.0", server.Spec.Template.Spec.Containers[0].Image)
	require.Equal(t, ReasonDowngradeRefused, seed.Status.Conditions[component.ReadyCondition].Reason)

	seed.Annotations[kubermaticv1.SeedComponentDowngradeAnnotation] = string(component.Name)
	require.NoError(t, master.Update(ctx, seed))
	require.NoError(t, run())
	require.Equal(t, "v1.0.0", seed.Status.Components[component.Name].Version)
	require.NoError(t, master.Delete(ctx, custom))
}
