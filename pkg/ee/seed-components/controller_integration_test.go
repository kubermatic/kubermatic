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
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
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
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	ctrlruntimeconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/yaml"
)

const (
	testNamespace        = "kubermatic"
	exampleDocumentation = "https://example.com/component/versions"
)

func newTestCluster(t *testing.T, crds ...string) (manager.Manager, ctrlruntimeclient.WithWatch) {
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
	client, err := ctrlruntimeclient.NewWithWatch(cfg, ctrlruntimeclient.Options{Scheme: s})
	require.NoError(t, err)
	require.NoError(t, client.Create(t.Context(), newNamespace(testNamespace)))
	return mgr, client
}

func exampleComponent() Component {
	return Component{
		Name: "example", Namespace: "example", Chart: "example", VersionValue: "tag",
		Documentation: exampleDocumentation,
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

type componentTest struct {
	masterMgr       manager.Manager
	seedManagers    map[string]manager.Manager
	master, cluster ctrlruntimeclient.WithWatch
	seed            *kubermaticv1.Seed
	r               *reconciler
}

func newComponentTest(t *testing.T) *componentTest {
	t.Helper()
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
	component := exampleComponent()
	log := zap.NewNop().Sugar()
	discoveryClient, err := discovery.NewDiscoveryClientForConfig(seedMgr.GetConfig())
	require.NoError(t, err)
	r := reconciler{
		log: log, masterClient: master, configGetter: getConfig, chartsDirectory: "testdata", components: []Component{component},
		seeds: map[string]*seedCluster{seed.Name: {
			manager: seedMgr, client: cluster, discovery: discoveryClient, watched: map[kubermaticv1.SeedComponentName]struct{}{},
		}},
	}
	return &componentTest{
		masterMgr: masterMgr, seedManagers: map[string]manager.Manager{seed.Name: seedMgr},
		master: master, cluster: cluster, seed: seed, r: &r,
	}
}

func (f *componentTest) run(t *testing.T) error {
	t.Helper()
	ctx := t.Context()
	key := ctrlruntimeclient.ObjectKeyFromObject(f.seed)
	_, err := f.r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	require.NoError(t, f.master.Get(ctx, key, f.seed))
	return err
}

func (f *componentTest) start(t *testing.T) func() {
	t.Helper()
	require.NoError(t, Add(f.masterMgr, f.masterMgr, f.seedManagers, f.r.log, testNamespace, f.r.chartsDirectory, f.r.configGetter, 1, "", f.r.components...))
	managerCtx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- f.masterMgr.Start(managerCtx) }()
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

	return stop
}

func (f *componentTest) waitForReady(t *testing.T, status corev1.ConditionStatus, reason string) {
	t.Helper()
	ctx := t.Context()
	key := ctrlruntimeclient.ObjectKeyFromObject(f.seed)
	err := wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 20*time.Second, true, func(ctx context.Context) (bool, error) {
		if err := f.master.Get(ctx, key, f.seed); err != nil {
			return false, err
		}
		condition := f.seed.Status.Conditions[f.r.components[0].ReadyCondition]
		return condition.Status == status && condition.Reason == reason, nil
	})
	require.NoError(t, err, "last status: %+v", f.seed.Status)
}

func TestSeedComponentLifecycle(t *testing.T) {
	ctx := t.Context()
	f := newComponentTest(t)
	master, cluster, seed, r := f.master, f.cluster, f.seed, f.r
	component := r.components[0]
	stop := f.start(t)

	f.waitForReady(t, corev1.ConditionFalse, ReasonNotRunning)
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
	f.waitForReady(t, corev1.ConditionTrue, "")
	uid := server.UID
	require.NoError(t, cluster.Delete(ctx, server))
	f.waitForReady(t, corev1.ConditionFalse, ReasonNotRunning)
	require.NoError(t, cluster.Get(ctx, serverKey, server))
	require.NotEqual(t, uid, server.UID)
	require.Equal(t, "example.com/server:v1.0.0", server.Spec.Template.Spec.Containers[0].Image)
	finishRollout()
	f.waitForReady(t, corev1.ConditionTrue, "")

	installed := seed.Status.Components[component.Name]
	require.Equal(t, "v1.0.0", installed.Version)
	saved := &corev1.Secret{}
	savedKey := ctrlruntimeclient.ObjectKey{Namespace: testNamespace, Name: installed.ManifestSecretName}
	require.NoError(t, cluster.Get(ctx, savedKey, saved))
	original := saved.DeepCopy()
	require.NoError(t, cluster.Delete(ctx, saved))
	require.NoError(t, wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 20*time.Second, true, func(ctx context.Context) (bool, error) {
		if err := cluster.Get(ctx, savedKey, saved); err != nil {
			return false, ctrlruntimeclient.IgnoreNotFound(err)
		}
		return saved.UID != original.UID, nil
	}))
	require.Equal(t, original.Data, saved.Data)
	require.True(t, ptr.Deref(saved.Immutable, false))
	stop()

	// reconcile synchronously so the next resource versions cover exactly one pass
	run := func() error { return f.run(t) }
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

	testComponentUpgrade(t, r, seed, run)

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

	t.Run("ownership", func(t *testing.T) {
		testComponentOwnership(t, r, seed, run)
	})
}

type testSeedClient struct {
	ctrlruntimeclient.Client
	cached           *appsv1.Deployment
	missingConfigMap ctrlruntimeclient.ObjectKey
	denySecret       string
	denyPatch        string
	staleSecret      *corev1.Secret
	offline          bool
}

func (c testSeedClient) Get(ctx context.Context, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
	if _, ok := obj.(*corev1.ConfigMap); ok && key == c.missingConfigMap {
		return apierrors.NewNotFound(corev1.Resource("configmaps"), key.Name)
	}
	if server, ok := obj.(*appsv1.Deployment); ok && c.cached != nil && key == ctrlruntimeclient.ObjectKeyFromObject(c.cached) {
		c.cached.DeepCopyInto(server)
		return nil
	}
	err := c.Client.Get(ctx, key, obj, opts...)
	if secret, ok := obj.(*corev1.Secret); ok && c.staleSecret != nil && key == ctrlruntimeclient.ObjectKeyFromObject(c.staleSecret) && apierrors.IsNotFound(err) {
		c.staleSecret.DeepCopyInto(secret)
		return nil
	}
	return err
}

func (c testSeedClient) Create(ctx context.Context, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
	if _, ok := obj.(*corev1.Secret); ok && obj.GetName() == c.denySecret {
		return errors.New("admission refused creation")
	}
	return c.Client.Create(ctx, obj, opts...)
}

func (c testSeedClient) Patch(ctx context.Context, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.PatchOption) error {
	if _, ok := obj.(*corev1.Secret); ok && obj.GetName() == c.denyPatch && obj.GetDeletionTimestamp() != nil {
		return errors.New("admission refused finalizer removal")
	}
	return c.Client.Patch(ctx, obj, patch, opts...)
}

func (c testSeedClient) List(ctx context.Context, list ctrlruntimeclient.ObjectList, opts ...ctrlruntimeclient.ListOption) error {
	if c.offline {
		return errors.New("Seed API unavailable")
	}
	return c.Client.List(ctx, list, opts...)
}

const badService = `---
apiVersion: v1
kind: Service
metadata: {name: invalid}
spec: {ports: [{port: -1}]}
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

func testComponentUpgrade(t *testing.T, r *reconciler, seed *kubermaticv1.Seed, run func() error) {
	t.Helper()
	master, remote, component := r.masterClient, r.seeds[seed.Name], &r.components[0]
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

	// until the next rollout starts, the version warning still describes the installed workload
	warnings := seed.Status.Components[component.Name].Warnings
	require.NotEmpty(t, warnings)
	require.Contains(t, warnings[len(warnings)-1].Message, "v2.0.0")
	custom.Data[manifestsKey] = []byte(strings.Replace(update, "v2.0.0", "v3.0.0", 1))
	require.NoError(t, master.Update(ctx, custom))
	idle := component.Busy
	component.Busy = func(context.Context, ctrlruntimeclient.Client) error {
		return &NotReadyError{Reason: "Busy", Message: "busy"}
	}
	require.NoError(t, run())
	require.Equal(t, "Busy", seed.Status.Conditions[component.ReadyCondition].Reason)
	require.Equal(t, warnings, seed.Status.Components[component.Name].Warnings)

	original := r.chartsDirectory
	r.chartsDirectory = t.TempDir()
	require.NoError(t, os.CopyFS(r.chartsDirectory, os.DirFS(original)))
	require.NoError(t, os.WriteFile(filepath.Join(r.chartsDirectory, component.Chart, "values.yaml"), []byte("tag: v2.0.0\n"), 0o600))
	require.NoError(t, run())
	r.chartsDirectory = original
	component.Busy = idle
	require.Equal(t, "Busy", seed.Status.Conditions[component.ReadyCondition].Reason)
	installed := seed.Status.Components[component.Name]
	require.Equal(t, "v2.0.0", installed.Version)
	require.Equal(t, installed.Version, installed.ShippedVersion)
	require.Equal(t, warnings[:len(warnings)-1], installed.Warnings)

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
	remote.client = testSeedClient{Client: cluster, cached: cached}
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

const sharedRole = `---
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata: {name: shared, annotations: {note: private-value}}
rules: []
`

func componentWithManifest(t *testing.T, master ctrlruntimeclient.Client, name, content string) (Component, *corev1.Secret) {
	t.Helper()
	c := exampleComponent()
	c.Name, c.Namespace = kubermaticv1.SeedComponentName(name), name
	c.ReadyCondition = kubermaticv1.SeedConditionType(name + "Ready")
	c.UsableCondition = kubermaticv1.SeedConditionType(name + "Usable")
	c.Customization = func(*kubermaticv1.Seed) kubermaticv1.ComponentCustomization {
		return kubermaticv1.ComponentCustomization{ManifestsSecretRef: &kubermaticv1.SecretNameReference{Name: name}}
	}
	input := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: testNamespace}, Data: map[string][]byte{manifestsKey: []byte(content)}}
	require.NoError(t, master.Create(t.Context(), input))
	return c, input
}

func TestSeedComponentSwitch(t *testing.T) {
	for _, first := range []string{"beta", "alpha"} {
		t.Run(first+" first", func(t *testing.T) {
			ctx := t.Context()
			f := newComponentTest(t)
			require.NoError(t, f.cluster.Create(ctx, exampleCRD(t)))
			alpha, _ := componentWithManifest(t, f.master, "alpha", update)
			beta, input := componentWithManifest(t, f.master, "beta", update)
			alpha.Enabled = func(s *kubermaticv1.Seed) bool { return s.Annotations["switch"] != "beta" }
			beta.Enabled = func(s *kubermaticv1.Seed) bool { return s.Annotations["switch"] == "beta" }
			f.r.components = []Component{alpha, beta}
			f.install(t)
			require.Len(t, f.seed.Status.Components, 1)
			f.seed.Annotations["switch"] = "beta"
			require.NoError(t, f.master.Update(ctx, f.seed))
			if first == "beta" {
				slices.Reverse(f.r.components)
			}

			patches := 0
			f.r.masterClient = interceptor.NewClient(f.master, interceptor.Funcs{
				Get: func(ctx context.Context, c ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
					if seed, ok := obj.(*kubermaticv1.Seed); ok {
						// f.run refreshes the snapshot from the API server only after Reconcile returns.
						f.seed.DeepCopyInto(seed)
						return nil
					}
					return c.Get(ctx, key, obj, opts...)
				},
				SubResourcePatch: func(ctx context.Context, c ctrlruntimeclient.Client, sub string, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.SubResourcePatchOption) error {
					patches++
					return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			})
			require.NoError(t, f.run(t))
			saved, err := manifest.List(ctx, f.cluster, string(beta.Name), testNamespace, false)
			require.NoError(t, err)
			require.Len(t, saved, 1)
			require.NoError(t, f.cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: beta.Namespace, Name: "server"}, &appsv1.Deployment{}))
			require.NotContains(t, f.seed.Status.Components, alpha.Name)
			require.NotContains(t, f.seed.Status.Conditions, alpha.ReadyCondition)
			require.NotContains(t, f.seed.Status.Conditions, alpha.UsableCondition)
			installed := f.seed.Status.Components[beta.Name]
			require.Equal(t, "v2.0.0", installed.Version)
			require.Equal(t, saved[0].Secret.Name, installed.ManifestSecretName)
			require.Equal(t, kubermaticv1.SeedComponentManifestCustom, installed.ManifestSource)
			require.Equal(t, f.seed.Generation, installed.ObservedGeneration)
			require.NotEmpty(t, installed.Warnings)
			require.Equal(t, ReasonNotRunning, f.seed.Status.Conditions[beta.ReadyCondition].Reason)
			require.Equal(t, corev1.ConditionTrue, f.seed.Status.Conditions[beta.UsableCondition].Status)
			require.Equal(t, 1, patches)

			require.NoError(t, f.master.Delete(ctx, input))
			require.NoError(t, f.run(t))
			require.Equal(t, ReasonSecretInvalid, f.seed.Status.Conditions[beta.ReadyCondition].Reason)
			require.Equal(t, installed, f.seed.Status.Components[beta.Name])
			require.NoError(t, f.run(t))
			require.Equal(t, 2, patches)
		})
	}
}

func TestSeedComponentStatusConflict(t *testing.T) {
	f := newComponentTest(t)
	require.NoError(t, f.run(t)) // add the finalizer

	patches := 0
	f.r.masterClient = interceptor.NewClient(f.master, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c ctrlruntimeclient.Client, sub string, obj ctrlruntimeclient.Object, patch ctrlruntimeclient.Patch, opts ...ctrlruntimeclient.SubResourcePatchOption) error {
			patches++
			if patches == 1 {
				f.seed.Status.Components = map[kubermaticv1.SeedComponentName]kubermaticv1.SeedComponentStatus{
					"other": {Version: "v3.0.0"},
				}
				util.SetSeedCondition(f.seed, "OtherReady", corev1.ConditionTrue, "", "")
				require.NoError(t, f.master.Status().Update(ctx, f.seed))
			}
			return c.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})

	err := f.run(t)
	require.True(t, apierrors.IsConflict(err), "expected a status conflict, got %v", err)
	require.Equal(t, 1, patches)
	require.NotContains(t, f.seed.Status.Components, "example")
	require.Equal(t, "v3.0.0", f.seed.Status.Components["other"].Version)
	require.NoError(t, f.run(t))
	require.Equal(t, "v1.0.0", f.seed.Status.Components["example"].Version)
	require.Equal(t, "v3.0.0", f.seed.Status.Components["other"].Version)
	require.Equal(t, corev1.ConditionTrue, f.seed.Status.Conditions["OtherReady"].Status)
}

func TestInvalidCustomManifest(t *testing.T) {
	const widget = `---
apiVersion: example.com/v1
kind: Widget
metadata: {name: kept}
`
	f := newComponentTest(t)
	crd := exampleCRD(t)
	crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties = map[string]apiextensionsv1.JSONSchemaProps{
		"items": {Type: "array", Items: &apiextensionsv1.JSONSchemaPropsOrArray{Schema: &apiextensionsv1.JSONSchemaProps{Type: "string"}}},
	}
	raw, err := yaml.Marshal(crd)
	require.NoError(t, err)
	content := string(raw) + update + widget
	c, input := componentWithManifest(t, f.master, "example", content)
	f.r.components[0] = c
	f.install(t)
	installed := f.seed.Status.Components[c.Name]
	server := &appsv1.Deployment{}
	serverKey := ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}
	require.NoError(t, f.cluster.Get(t.Context(), serverKey, server))
	kept := &unstructured.Unstructured{}
	kept.SetAPIVersion("example.com/v1")
	kept.SetKind("Widget")
	widgetKey := ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: "kept"}
	require.NoError(t, f.cluster.Get(t.Context(), widgetKey, kept))
	serverVersion, widgetVersion := server.ResourceVersion, kept.GetResourceVersion()

	duplicate := strings.Replace(update, "name: server", "name: server, namespace: example", 1)
	for _, tc := range []struct {
		name, extra, reason string
	}{
		{"duplicate Deployment", strings.Replace(duplicate, "v2.0.0", "v3.0.0", 1), ReasonResourceOwnershipConflict},
		{"named Widget with items", "items: []\n", ReasonSecretInvalid},
		{"named Widget inside a List", `---
apiVersion: v1
kind: List
items:
- {apiVersion: example.com/v1, kind: Widget, metadata: {name: other}, items: []}
`, ReasonSecretInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			input.Data[manifestsKey] = []byte(content + tc.extra)
			require.NoError(t, f.master.Update(ctx, input))
			runErr := f.run(t)
			saved, err := manifest.List(ctx, f.cluster, string(c.Name), testNamespace, false)
			require.NoError(t, err)
			require.Len(t, saved, 1)
			require.Equal(t, installed.ManifestSecretName, saved[0].Secret.Name)
			require.NoError(t, runErr)
			require.NoError(t, f.cluster.Get(ctx, widgetKey, kept))
			require.Equal(t, widgetVersion, kept.GetResourceVersion())
			require.NoError(t, f.cluster.Get(ctx, serverKey, server))
			require.Equal(t, serverVersion, server.ResourceVersion)
			require.Equal(t, tc.reason, f.seed.Status.Conditions[c.ReadyCondition].Reason)
			require.Equal(t, installed, f.seed.Status.Components[c.Name])
		})
	}
}

func testComponentOwnership(t *testing.T, r *reconciler, seed *kubermaticv1.Seed, run func() error) {
	const shared = sharedRole
	ctx := t.Context()
	cluster := r.seeds[seed.Name].client
	seed.Annotations = map[string]string{"example.com/enabled": "true"}
	require.NoError(t, r.masterClient.Update(ctx, seed))
	a, source := componentWithManifest(t, r.masterClient, "alpha", shared+update)
	b, input := componentWithManifest(t, r.masterClient, "beta", shared+update)
	b.Keep = []schema.GroupKind{{Kind: "Secret"}}
	enabled := true
	b.Enabled = func(*kubermaticv1.Seed) bool { return enabled }
	b.KeepWhenDisabled = []schema.GroupKind{{Kind: "ConfigMap"}}
	r.components = append(r.components, a, b)
	role := &rbacv1.ClusterRole{}
	key := ctrlruntimeclient.ObjectKey{Name: "shared"}
	server := &appsv1.Deployment{}
	serverKey := ctrlruntimeclient.ObjectKey{Namespace: b.Namespace, Name: b.MainContainer.Name}
	conflict := func(c, peer Component) {
		t.Helper()
		condition := seed.Status.Conditions[c.ReadyCondition]
		require.Equal(t, corev1.ConditionFalse, condition.Status)
		require.Equal(t, ReasonResourceOwnershipConflict, condition.Reason)
		require.Contains(t, condition.Message, "ClusterRole shared")
		require.Contains(t, condition.Message, string(peer.Name))
		require.NotContains(t, condition.Message, "private-value")
	}
	inventory := func(c Component) []manifest.Saved {
		t.Helper()
		saved, err := manifest.List(ctx, cluster, string(c.Name), seed.Namespace, false)
		require.NoError(t, err)
		return saved
	}
	require.NoError(t, run()) // add the Seed finalizer

	for range 2 {
		slices.Reverse(r.components)
		require.NoError(t, run())
		conflict(a, b)
		conflict(b, a)
		require.True(t, apierrors.IsNotFound(cluster.Get(ctx, key, role)))
		require.True(t, apierrors.IsNotFound(cluster.Get(ctx, serverKey, server)))
		require.Empty(t, inventory(a))
		require.Empty(t, inventory(b))
		require.Len(t, inventory(exampleComponent()), 1)
	}

	setManifest := func(input *corev1.Secret, content string) {
		t.Helper()
		input.Data[manifestsKey] = []byte(content)
		require.NoError(t, r.masterClient.Update(ctx, input))
	}
	// stop after applying the role but before the workload or status can identify its owner
	setManifest(source, shared+badService+update)
	setManifest(input, update)
	require.ErrorContains(t, run(), "Service alpha/invalid")
	require.Empty(t, seed.Status.Components[a.Name].ManifestSecretName)
	require.NoError(t, cluster.Get(ctx, key, role))
	original := role.DeepCopy()
	require.NoError(t, r.masterClient.Delete(ctx, source))
	setManifest(input, shared+update)
	require.NoError(t, run())
	require.Equal(t, ReasonSecretInvalid, seed.Status.Conditions[a.ReadyCondition].Reason)
	conflict(b, a)

	restoreSource := func() {
		t.Helper()
		source.ResourceVersion = ""
		source.Data[manifestsKey] = []byte(shared + update)
		require.NoError(t, r.masterClient.Create(ctx, source))
	}
	restoreSource()
	setManifest(input, update)
	require.NoError(t, run())
	require.NoError(t, cluster.Get(ctx, serverKey, server))
	installed := seed.Status.Components[b.Name]
	require.NotEmpty(t, installed.ManifestSecretName)
	require.Equal(t, kubermaticv1.SeedComponentManifestCustom, installed.ManifestSource)
	require.Equal(t, "v1.0.0", installed.ShippedVersion)
	require.Equal(t, "v2.0.0", installed.Version)
	require.Equal(t, "example.com/server:"+installed.Version, server.Spec.Template.Spec.Containers[0].Image)
	version := server.ResourceVersion
	wrongNamespace := strings.Replace(shared, "name: shared", "name: shared, namespace: beta", 1)
	setManifest(input, strings.Replace(update, "v2.0.0", "v3.0.0", 1)+wrongNamespace)
	for range 2 {
		slices.Reverse(r.components)
		require.NoError(t, run())
		conflict(b, a)
		require.Equal(t, installed, seed.Status.Components[b.Name])
		saved := inventory(b)
		require.Len(t, saved, 1)
		require.Equal(t, installed.ManifestSecretName, saved[0].Secret.Name)
		require.NoError(t, cluster.Get(ctx, serverKey, server))
		require.Equal(t, version, server.ResourceVersion)
		require.NoError(t, cluster.Get(ctx, key, role))
		require.Equal(t, original, role)
	}
	seedVersion := seed.ResourceVersion
	setManifest(input, shared+badService+update)
	require.NoError(t, run())
	require.Equal(t, seedVersion, seed.ResourceVersion)
	const permanent = `---
apiVersion: v1
kind: Secret
metadata: {name: retained, namespace: beta}
`
	const temporary = `---
apiVersion: v1
kind: ConfigMap
metadata: {name: retained, namespace: beta}
`
	setManifest(input, update+permanent+temporary)
	require.NoError(t, run())
	require.Equal(t, ReasonNotRunning, seed.Status.Conditions[b.ReadyCondition].Reason)
	require.NoError(t, cluster.Get(ctx, key, role))
	require.Equal(t, original.UID, role.UID)
	setManifest(input, shared+update)
	require.NoError(t, run())
	conflict(b, a)
	enabled = false
	require.NoError(t, run())
	require.Empty(t, inventory(b))
	require.NoError(t, cluster.Get(ctx, key, role))
	require.Equal(t, original.UID, role.UID)

	retained := ctrlruntimeclient.ObjectKey{Name: "retained", Namespace: b.Namespace}
	cm := &corev1.ConfigMap{}
	require.NoError(t, cluster.Get(ctx, retained, cm))
	uid := cm.UID
	remote := r.seeds[seed.Name]
	remote.client = testSeedClient{Client: cluster, missingConfigMap: retained}
	require.True(t, apierrors.IsNotFound(remote.client.Get(ctx, retained, &corev1.ConfigMap{})))
	// the inventory is gone, but beta still owns both retained objects
	for _, kept := range []string{permanent, temporary} {
		setManifest(source, shared+update+kept)
		require.NoError(t, run())
		require.Equal(t, ReasonResourceOwnershipConflict, seed.Status.Conditions[a.ReadyCondition].Reason)
	}
	remote.client = cluster
	require.NoError(t, cluster.Get(ctx, retained, cm))
	require.Equal(t, uid, cm.UID)
	enabled = true
	setManifest(input, update+temporary)
	require.NoError(t, run())
	require.Equal(t, ReasonNotRunning, seed.Status.Conditions[b.ReadyCondition].Reason)
	require.Equal(t, ReasonResourceOwnershipConflict, seed.Status.Conditions[a.ReadyCondition].Reason)

	for range 2 {
		slices.Reverse(r.components)
		enabled = false
		require.NoError(t, run())
		require.Empty(t, inventory(b))

		// beta drops its retained ConfigMap. Alpha can claim it on the following pass.
		enabled = true
		setManifest(input, update)
		setManifest(source, shared+update+temporary)
		require.NoError(t, run())
		require.Equal(t, ReasonResourceOwnershipConflict, seed.Status.Conditions[a.ReadyCondition].Reason)
		require.True(t, apierrors.IsNotFound(cluster.Get(ctx, retained, cm)))
		require.NoError(t, run())
		require.Equal(t, ReasonNotRunning, seed.Status.Conditions[a.ReadyCondition].Reason)
		require.NoError(t, cluster.Get(ctx, retained, cm))

		setManifest(source, shared+update)
		require.NoError(t, run())
		setManifest(input, update+temporary)
		require.NoError(t, run())
	}
	require.NoError(t, cluster.Get(ctx, retained, &corev1.Secret{}))

	// a failed restore leaves a recovery copy and must only stop alpha
	alphaSecret := inventory(a)[0].Secret
	require.NoError(t, cluster.Delete(ctx, alphaSecret))
	gamma, _ := componentWithManifest(t, r.masterClient, "gamma", update)
	r.components = append(r.components, gamma)
	setManifest(input, shared+update)
	remote.client = testSeedClient{Client: cluster, denySecret: alphaSecret.Name}
	require.ErrorContains(t, run(), "admission refused creation")
	remote.client = cluster
	recovery := inventory(a)
	require.Len(t, recovery, 1)
	require.NotEqual(t, alphaSecret.Name, recovery[0].Secret.Name)
	require.NoError(t, recovery[0].Err)
	require.Equal(t, ReasonReconcilingFailed, seed.Status.Conditions[a.ReadyCondition].Reason)
	require.Len(t, inventory(gamma), 1)
	conflict(b, a)
	setManifest(input, update+temporary)
	require.NoError(t, run())

	// both components need Save to repair their immutable inventory Secrets
	for _, c := range []Component{a, b} {
		saved := inventory(c)
		require.Len(t, saved, 1)
		secret := saved[0].Secret
		dropInventory(t, cluster, secret)
		require.NoError(t, cluster.Create(ctx, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: secret.Name, Namespace: secret.Namespace, Labels: secret.Labels}}))
	}
	// replacing a damaged Secret can fail after deleting it, leaving no inventory
	remote.client = testSeedClient{Client: cluster, denySecret: alphaSecret.Name}
	require.ErrorContains(t, run(), "admission refused creation")
	remote.client = cluster
	require.Empty(t, inventory(a))
	repaired := inventory(b)
	require.Len(t, repaired, 1)
	require.NoError(t, repaired[0].Err)
	require.NoError(t, r.masterClient.Delete(ctx, source))
	delete(seed.Status.Components, a.Name)
	require.NoError(t, r.masterClient.Status().Update(ctx, seed))
	setManifest(input, shared+update)
	require.NoError(t, run())
	conflict(b, a)
	enabled = false
	require.NoError(t, run())
	require.NoError(t, cluster.Get(ctx, key, role))
	require.Equal(t, original.UID, role.UID)

	restoreSource()
	enabled = true
	require.NoError(t, run())
	conflict(b, a)
	repaired = inventory(a)
	require.Len(t, repaired, 1)
	require.NoError(t, repaired[0].Err)
	require.NoError(t, cluster.Get(ctx, key, role))
	require.Equal(t, original.UID, role.UID)
	enabled = false
	delete(seed.Annotations, "example.com/enabled")
	require.NoError(t, r.masterClient.Update(ctx, seed))
	require.NoError(t, run())
	require.True(t, apierrors.IsNotFound(cluster.Get(ctx, key, role)))
	require.NotContains(t, seed.Finalizers, CleanupFinalizer)

	seed.Annotations = map[string]string{"example.com/enabled": "true"}
	require.NoError(t, r.masterClient.Update(ctx, seed))
	require.NoError(t, run())
	require.NoError(t, run())
	enabled = true
	setManifest(input, shared+update)
	require.NoError(t, run())
	conflict(b, a)
	require.NoError(t, cluster.Get(ctx, key, role))
	require.NoError(t, r.masterClient.Delete(ctx, seed))
	seedKey := ctrlruntimeclient.ObjectKeyFromObject(seed)
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: seedKey})
	require.NoError(t, err)
	require.True(t, apierrors.IsNotFound(r.masterClient.Get(ctx, seedKey, seed)))
	require.True(t, apierrors.IsNotFound(cluster.Get(ctx, key, role)))
	require.Empty(t, inventory(a))
}
