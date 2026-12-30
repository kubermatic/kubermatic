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
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chartutil"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func TestStatefulSetLifecycle(t *testing.T) {
	ctx := t.Context()
	f := newComponentTest(t)
	c := &f.r.components[0]
	c.MainContainer.Kind = appsv1.SchemeGroupVersion.WithKind("StatefulSet").GroupKind()
	ch, err := manifest.LoadChart("testdata/example")
	require.NoError(t, err)
	ch.Files = nil
	ch.Templates[0].Data = []byte(`apiVersion: apps/v1
kind: StatefulSet
metadata: {name: server}
spec:
  serviceName: server
  {{- with .Values.replicas }}
  replicas: {{ . }}
  {{- end }}
  {{- if .Values.release }}
  updateStrategy: {type: RollingUpdate, rollingUpdate: {partition: 0}}
  {{- end }}
  {{- if hasKey .Values "start" }}
  ordinals: {start: {{ .Values.start }}}
  {{- end }}
  selector: {matchLabels: {app: server}}
  template:
    metadata: {labels: {app: server}}
    spec:
      containers: [{name: main, image: example.com/server:{{ .Values.tag }}}]
`)
	f.r.chartsDirectory = t.TempDir()
	require.NoError(t, chartutil.SaveDir(ch, f.r.chartsDirectory))
	require.NoError(t, f.run(t))
	require.NoError(t, f.run(t))

	key := ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}
	server := &appsv1.StatefulSet{}
	get := func(t *testing.T) {
		t.Helper()
		require.NoError(t, f.cluster.Get(ctx, key, server))
	}
	for _, tc := range []struct {
		name           string
		partition      int32
		onDelete       bool
		observed       bool
		ready, updated int32
		current        string
		complete       bool
	}{
		{"unobserved", 0, false, false, 2, 2, "new", false},
		{"unavailable", 0, false, true, 1, 2, "new", false},
		{"old revision", 0, false, true, 2, 2, "old", false},
		{"rolling update", 0, false, true, 2, 2, "new", true},
		{"partition waiting", 1, false, true, 2, 0, "old", false},
		{"partition ready", 1, false, true, 2, 1, "old", true},
		{"manual update waiting", 0, true, true, 2, 1, "old", false},
		{"manually replaced", 0, true, true, 2, 2, "old", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			get(t)
			server.Spec.Replicas = ptr.To[int32](2)
			if tc.onDelete {
				server.Spec.UpdateStrategy = appsv1.StatefulSetUpdateStrategy{Type: appsv1.OnDeleteStatefulSetStrategyType}
			} else {
				server.Spec.UpdateStrategy.RollingUpdate.Partition = &tc.partition
			}
			require.NoError(t, f.cluster.Update(ctx, server))
			server.Status = appsv1.StatefulSetStatus{Replicas: 2, ReadyReplicas: tc.ready, AvailableReplicas: tc.ready, UpdatedReplicas: tc.updated, UpdateRevision: "new", CurrentRevision: tc.current}
			if tc.observed {
				server.Status.ObservedGeneration = server.Generation
			}
			require.NoError(t, f.cluster.Status().Update(ctx, server))
			require.NoError(t, f.run(t))
			ready := f.seed.Status.Conditions[c.ReadyCondition]
			if tc.complete {
				require.Equal(t, corev1.ConditionTrue, ready.Status, ready.Message)
			} else {
				require.Equal(t, ReasonNotRunning, ready.Reason)
			}
		})
	}

	get(t)
	server.Spec.Replicas = ptr.To[int32](0)
	require.NoError(t, f.cluster.Update(ctx, server))
	server.Status = appsv1.StatefulSetStatus{ObservedGeneration: server.Generation, UpdateRevision: "new", CurrentRevision: "new"}
	require.NoError(t, f.cluster.Status().Update(ctx, server))
	require.NoError(t, f.run(t))
	assert.Contains(t, f.seed.Status.Conditions[c.ReadyCondition].Message, "0 replicas")
	get(t)
	server.Spec.Replicas = ptr.To[int32](2)
	require.NoError(t, f.cluster.Update(ctx, server))

	original := f.seed.Status.Components[c.Name]
	desired := &manifest.Values{}
	upgrade := map[string]any{"tag": "v2.0.0"}
	c.Values = func(*Input) (*manifest.Values, error) { return desired, nil }
	busy := c.Busy
	c.Busy = func(context.Context, ctrlruntimeclient.Client) error {
		return &NotReadyError{Reason: "Busy", Message: "backup running"}
	}
	desired.Defaults = map[string]any{"release": true}
	for _, strategy := range []appsv1.StatefulSetUpdateStrategy{
		{Type: appsv1.RollingUpdateStatefulSetStrategyType, RollingUpdate: &appsv1.RollingUpdateStatefulSetStrategy{Partition: ptr.To[int32](1)}},
		{Type: appsv1.OnDeleteStatefulSetStrategyType},
	} {
		t.Run("release "+string(strategy.Type), func(t *testing.T) {
			get(t)
			server.Spec.UpdateStrategy = strategy
			require.NoError(t, f.cluster.Update(ctx, server))
			server.Status = appsv1.StatefulSetStatus{ObservedGeneration: server.Generation, Replicas: 2, UpdatedReplicas: 1, CurrentRevision: "old", UpdateRevision: "new"}
			require.NoError(t, f.cluster.Status().Update(ctx, server))
			before := server.Generation
			require.NoError(t, f.run(t))
			assert.Equal(t, "Busy", f.seed.Status.Conditions[c.ReadyCondition].Reason)
			get(t)
			assert.Equal(t, before, server.Generation)
		})
	}
	for _, tc := range []struct {
		name    string
		changes map[string]any
	}{
		{"scale down", map[string]any{"replicas": 1}},
		{"upgrade", upgrade},
		{"shift ordinals", map[string]any{"start": 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			get(t)
			before := server.Generation
			desired.Defaults = tc.changes
			require.NoError(t, f.run(t))
			assert.Equal(t, "Busy", f.seed.Status.Conditions[c.ReadyCondition].Reason)
			get(t)
			assert.Equal(t, before, server.Generation)
			assert.Equal(t, int32(2), *server.Spec.Replicas)
			assert.Equal(t, "example.com/server:v1.0.0", server.Spec.Template.Spec.Containers[0].Image)
		})
	}

	desired.Defaults = map[string]any{"start": 0}
	require.NoError(t, f.run(t))
	require.NotEqual(t, "Busy", f.seed.Status.Conditions[c.ReadyCondition].Reason)
	c.Busy = busy
	desired.Defaults = upgrade
	require.NoError(t, f.run(t))
	// simulate an interruption after applying the StatefulSet but before recording its version
	f.seed.Status.Components[c.Name] = original
	require.NoError(t, f.master.Status().Update(ctx, f.seed))
	desired.Defaults = nil
	require.NoError(t, f.run(t))
	assert.Equal(t, ReasonDowngradeRefused, f.seed.Status.Conditions[c.ReadyCondition].Reason)
	get(t)
	assert.Equal(t, "example.com/server:v2.0.0", server.Spec.Template.Spec.Containers[0].Image)
	delete(f.seed.Annotations, "example.com/enabled")
	require.NoError(t, f.master.Update(ctx, f.seed))
	require.NoError(t, f.run(t))
	require.True(t, apierrors.IsNotFound(f.cluster.Get(ctx, key, server)))
}

func TestBusyRolloutRelease(t *testing.T) {
	f := newComponentTest(t)
	ctx := t.Context()
	require.NoError(t, f.cluster.Create(ctx, exampleCRD(t)))
	deployment := strings.Replace(update, "spec:\n", "spec:\n  paused: true\n", 1)
	daemonSet := strings.Replace(update, "kind: Deployment", "kind: DaemonSet", 1)
	daemonSet = strings.Replace(daemonSet, "spec:\n", "spec:\n  updateStrategy: {type: OnDelete}\n", 1)
	c, input := componentWithManifest(t, f.master, "example", deployment+daemonSet)
	f.r.components[0] = c
	f.install(t)
	f.r.components[0].Busy = func(context.Context, ctrlruntimeclient.Client) error {
		return &NotReadyError{Reason: "Busy", Message: "backup running"}
	}
	key := ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}
	for _, tc := range []struct {
		object   ctrlruntimeclient.Object
		from, to string
	}{
		{&appsv1.Deployment{}, "paused: true", "paused: false"},
		{&appsv1.DaemonSet{}, "OnDelete", "RollingUpdate"},
	} {
		t.Run(fmt.Sprintf("%T", tc.object), func(t *testing.T) {
			require.NoError(t, f.cluster.Get(ctx, key, tc.object))
			switch w := tc.object.(type) {
			case *appsv1.Deployment:
				w.Status = appsv1.DeploymentStatus{ObservedGeneration: w.Generation, Replicas: 1, ReadyReplicas: 1, AvailableReplicas: 1}
			case *appsv1.DaemonSet:
				w.Status = appsv1.DaemonSetStatus{ObservedGeneration: w.Generation, DesiredNumberScheduled: 1, CurrentNumberScheduled: 1, NumberReady: 1, NumberAvailable: 1}
			}
			require.NoError(t, f.cluster.Status().Update(ctx, tc.object))
			before := tc.object.GetGeneration()
			input.Data[manifestsKey] = []byte(strings.Replace(deployment+daemonSet, tc.from, tc.to, 1))
			require.NoError(t, f.master.Update(ctx, input))
			require.NoError(t, f.run(t))
			assert.Equal(t, "Busy", f.seed.Status.Conditions[c.ReadyCondition].Reason)
			require.NoError(t, f.cluster.Get(ctx, key, tc.object))
			assert.Equal(t, before, tc.object.GetGeneration())
		})
	}
}

func TestWorkloadWatches(t *testing.T) {
	f := newComponentTest(t)
	ctx := t.Context()
	var content strings.Builder
	content.WriteString(strings.Replace(update, "kind: Deployment", "kind: DaemonSet", 1))
	for _, kind := range []string{"StatefulSet", "Deployment", "DaemonSet"} {
		auxiliary := strings.Replace(update, "kind: Deployment", "kind: "+kind, 1)
		content.WriteString(strings.Replace(auxiliary, "name: server", "name: helper, namespace: "+testNamespace, 1))
	}
	c, _ := componentWithManifest(t, f.master, "example", content.String())
	c.MainContainer.Kind = appsv1.SchemeGroupVersion.WithKind("DaemonSet").GroupKind()
	widget := &unstructured.Unstructured{}
	widget.SetAPIVersion("example.com/v1")
	widget.SetKind("Widget")
	widget.SetName("health")
	widget.SetNamespace(c.Namespace)
	health := ctrlruntimeclient.ObjectKeyFromObject(widget)
	c.WatchedKinds = []ctrlruntimeclient.Object{widget.DeepCopy()}
	c.Changed = func(old, current ctrlruntimeclient.Object) bool {
		return old.GetLabels()["ready"] != current.GetLabels()["ready"]
	}
	c.Usable = func(ctx context.Context, client ctrlruntimeclient.Client) error {
		obj := &unstructured.Unstructured{}
		obj.SetGroupVersionKind(c.WatchedKinds[0].GetObjectKind().GroupVersionKind())
		if err := client.Get(ctx, health, obj); err != nil && !meta.IsNoMatchError(err) && !apierrors.IsNotFound(err) {
			return err
		}
		if obj.GetLabels()["ready"] != "true" {
			return &NotReadyError{Reason: "NoWidget", Message: "widget is not ready"}
		}
		return nil
	}
	f.r.components[0] = c
	// the Master doubles as a second Seed without the Widget CRD
	second := &kubermaticv1.Seed{ObjectMeta: metav1.ObjectMeta{Name: "second", Namespace: testNamespace, Annotations: f.seed.Annotations}}
	require.NoError(t, f.master.Create(ctx, second))
	second.Status = f.seed.Status
	require.NoError(t, f.master.Status().Update(ctx, second))
	f.seedManagers[second.Name] = f.masterMgr
	f.start(t)
	f.waitForReady(t, corev1.ConditionFalse, ReasonCRDMissing)
	require.True(t, apierrors.IsNotFound(f.cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Name: c.Namespace}, &corev1.Namespace{})))
	require.NoError(t, f.cluster.Create(ctx, exampleCRD(t)))
	f.waitForReady(t, corev1.ConditionFalse, ReasonNotRunning)
	main := &appsv1.DaemonSet{}
	require.NoError(t, f.cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}, main))
	main.Status = appsv1.DaemonSetStatus{ObservedGeneration: main.Generation, DesiredNumberScheduled: 1, UpdatedNumberScheduled: 1, NumberReady: 1, NumberAvailable: 1}
	require.NoError(t, f.cluster.Status().Update(ctx, main))

	auxiliary := ctrlruntimeclient.ObjectKey{Namespace: testNamespace, Name: "helper"}
	workloads := []ctrlruntimeclient.Object{&appsv1.Deployment{}, &appsv1.DaemonSet{}, &appsv1.StatefulSet{}}
	setReady := func(t *testing.T, object ctrlruntimeclient.Object, available int32) {
		t.Helper()
		require.NoError(t, f.cluster.Get(ctx, auxiliary, object))
		switch w := object.(type) {
		case *appsv1.Deployment:
			w.Status = appsv1.DeploymentStatus{ObservedGeneration: w.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: available, AvailableReplicas: available}
		case *appsv1.DaemonSet:
			w.Status = appsv1.DaemonSetStatus{ObservedGeneration: w.Generation, DesiredNumberScheduled: 1, UpdatedNumberScheduled: 1, NumberReady: available, NumberAvailable: available}
		case *appsv1.StatefulSet:
			w.Status = appsv1.StatefulSetStatus{ObservedGeneration: w.Generation, Replicas: 1, UpdatedReplicas: 1, ReadyReplicas: available, AvailableReplicas: available, CurrentRevision: "one", UpdateRevision: "one"}
		}
		require.NoError(t, f.cluster.Status().Update(ctx, object))
	}
	for _, object := range workloads {
		setReady(t, object, 1)
	}
	f.waitForReady(t, corev1.ConditionTrue, "")
	t.Run("main DaemonSet without matching nodes", func(t *testing.T) {
		ready := main.Status
		main.Status = appsv1.DaemonSetStatus{ObservedGeneration: main.Generation}
		require.NoError(t, f.cluster.Status().Update(ctx, main))
		f.waitForReady(t, corev1.ConditionFalse, ReasonNotRunning)
		require.Contains(t, f.seed.Status.Conditions[c.ReadyCondition].Message, "no matching nodes")
		// the auxiliary DaemonSet can have no matching nodes
		helper := &appsv1.DaemonSet{}
		require.NoError(t, f.cluster.Get(ctx, auxiliary, helper))
		helper.Status = appsv1.DaemonSetStatus{ObservedGeneration: helper.Generation}
		require.NoError(t, f.cluster.Status().Update(ctx, helper))
		main.Status = ready
		require.NoError(t, f.cluster.Status().Update(ctx, main))
		f.waitForReady(t, corev1.ConditionTrue, "")
	})
	for _, object := range workloads {
		t.Run(fmt.Sprintf("%T", object), func(t *testing.T) {
			setReady(t, object, 0)
			f.waitForReady(t, corev1.ConditionFalse, ReasonNotRunning)
			require.Contains(t, f.seed.Status.Conditions[c.ReadyCondition].Message, "helper")
			setReady(t, object, 1)
			f.waitForReady(t, corev1.ConditionTrue, "")
		})
	}
	require.Equal(t, "NoWidget", f.seed.Status.Conditions[c.UsableCondition].Reason)
	require.NoError(t, f.cluster.Create(ctx, widget))
	for _, status := range []corev1.ConditionStatus{corev1.ConditionTrue, corev1.ConditionFalse} {
		widget.SetLabels(map[string]string{"ready": strings.ToLower(string(status))})
		require.NoError(t, f.cluster.Update(ctx, widget))
		require.NoError(t, wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
			if err := f.master.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(f.seed), f.seed); err != nil {
				return false, err
			}
			return f.seed.Status.Conditions[c.UsableCondition].Status == status, nil
		}))
	}
	require.NoError(t, f.master.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(second), second))
	require.Equal(t, ReasonCRDMissing, second.Status.Conditions[c.ReadyCondition].Reason)
}
