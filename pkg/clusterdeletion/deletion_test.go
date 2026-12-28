/*
Copyright 2020 The Kubermatic Kubernetes Platform contributors.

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

package clusterdeletion

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	kubermaticlog "k8c.io/kubermatic/v2/pkg/log"
	kubernetesprovider "k8c.io/kubermatic/v2/pkg/provider/kubernetes"
	"k8c.io/kubermatic/v2/pkg/test/fake"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

var testScheme = fake.NewScheme()

func init() {
	if err := clusterv1alpha1.SchemeBuilder.AddToScheme(testScheme); err != nil {
		panic(fmt.Sprintf("failed to add clusterv1alpha1 to scheme: %v", err))
	}
}

const testNS = "test-ns"

func getPod(ownerRefKind, ownerRefName string, hasPV bool) *corev1.Pod {
	p := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: testNS,
			Name:      "my-pod",
		},
	}

	if ownerRefKind != "" {
		p.OwnerReferences = []metav1.OwnerReference{{Kind: ownerRefKind, Name: ownerRefName}}
	}

	if hasPV {
		p.Spec.Volumes = []corev1.Volume{
			{
				Name: "my-vol",
				VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{},
				},
			},
		}
	}

	return p
}

func TestCleanupPVUsingWorkloads(t *testing.T) {
	testCases := []struct {
		name                string
		objects             []ctrlruntimeclient.Object
		errExpected         bool
		objDeletionExpected bool
	}{
		{
			name:                "Delete Pod",
			objects:             []ctrlruntimeclient.Object{getPod("", "", true)},
			objDeletionExpected: true,
		},
		{
			name:    "Dont delete pod without PV",
			objects: []ctrlruntimeclient.Object{getPod("", "", false)},
		},
	}

	log := zap.NewNop().Sugar()

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.
				NewClientBuilder().
				WithScheme(testScheme).
				WithObjects(tc.objects...).
				Build()

			d := &Deletion{}
			ctx := context.Background()

			if err := d.cleanupPVCUsingPods(ctx, log, client); (err != nil) != tc.errExpected {
				t.Fatalf("Expected err=%v, got err=%v", tc.errExpected, err)
			}
			if tc.errExpected {
				return
			}

			for _, object := range tc.objects {
				metav1Object := object.(metav1.Object)
				nn := types.NamespacedName{
					Namespace: metav1Object.GetNamespace(),
					Name:      metav1Object.GetName(),
				}

				objCopy := object.DeepCopyObject().(ctrlruntimeclient.Object)

				err := client.Get(ctx, nn, objCopy)
				if apierrors.IsNotFound(err) != tc.objDeletionExpected {
					t.Errorf("Expected object %q to be deleted=%t", nn.String(), tc.objDeletionExpected)
				}
			}
		})
	}
}

func TestNodesRemainUntilInClusterResourcesAreGone(t *testing.T) {
	const clusterName = "cluster"
	testCases := []struct {
		name    string
		cluster *kubermaticv1.Cluster
		objects []ctrlruntimeclient.Object
	}{
		{
			name:    "Nodes remain because LB finalizer exists",
			cluster: getClusterWithFinalizer(clusterName, kubermaticv1.InClusterLBCleanupFinalizer),
			objects: []ctrlruntimeclient.Object{&corev1.Service{
				Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer},
			}},
		},
		{
			name:    "Nodes remain because PV finalizer exists",
			cluster: getClusterWithFinalizer(clusterName, kubermaticv1.InClusterPVCleanupFinalizer),
			objects: []ctrlruntimeclient.Object{&corev1.PersistentVolume{}},
		},
		{
			name:    "Nodes remain because retained PV finalizer exists",
			cluster: getClusterWithFinalizer(clusterName, kubermaticv1.InClusterRetainedPVCleanupFinalizer),
			objects: []ctrlruntimeclient.Object{&corev1.PersistentVolume{}},
		},
	}

	for idx := range testCases {
		tc := testCases[idx]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			m := &clusterv1alpha1.Machine{}
			tc.objects = append(tc.objects, m)

			userClusterClient := fake.
				NewClientBuilder().
				WithScheme(testScheme).
				WithObjects(tc.objects...).
				Build()

			userClusterClientGetter := func() (ctrlruntimeclient.Client, error) {
				return userClusterClient, nil
			}
			seedClient := fake.NewClientBuilder().WithObjects(tc.cluster).Build()

			ctx := context.Background()
			deletion := &Deletion{
				seedClient:              seedClient,
				recorder:                &events.FakeRecorder{},
				userClusterClientGetter: userClusterClientGetter,
			}

			if err := deletion.CleanupCluster(ctx, kubermaticlog.Logger, tc.cluster); err != nil {
				t.Fatalf("Deletion failed: %v", err)
			}

			resultingMachines := &clusterv1alpha1.MachineList{}
			if err := userClusterClient.List(ctx, resultingMachines); err != nil {
				t.Fatalf("failed to list machines: %v", err)
			}
			if len(resultingMachines.Items) < 1 {
				t.Errorf("machines got deleted before in-cluster cleanup was done")
			}
		})
	}
}

func getPV(name string, dynamicallyProvisioned bool, policy corev1.PersistentVolumeReclaimPolicy, phase corev1.PersistentVolumePhase) *corev1.PersistentVolume {
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
		},
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeReclaimPolicy: policy,
		},
		Status: corev1.PersistentVolumeStatus{
			Phase: phase,
		},
	}

	if dynamicallyProvisioned {
		pv.Annotations = map[string]string{AnnDynamicallyProvisioned: "pd.csi.storage.gke.io"}
	}

	return pv
}

// relatedRecorder records events like events.FakeRecorder, and appends the name of the related object,
// so tests can check that an event points to the right object.
type relatedRecorder struct {
	events.FakeRecorder
}

func (r *relatedRecorder) Eventf(regarding runtime.Object, related runtime.Object, eventtype, reason, action, note string, args ...interface{}) {
	msg := fmt.Sprintf(eventtype+" "+reason+" "+note, args...)
	if obj, ok := related.(metav1.Object); ok {
		msg += " related=" + obj.GetName()
	}
	r.Events <- msg
}

func TestCleanupVolumesRetainedPVs(t *testing.T) {
	testCases := []struct {
		name              string
		deleteRetainedPVs bool
		objects           []ctrlruntimeclient.Object
		// expectedPolicies maps PV names to their expected reclaim policy after the cleanup.
		expectedPolicies    map[string]corev1.PersistentVolumeReclaimPolicy
		expectedRequeue     bool
		expectedDeletedPVCs bool
		// expectedEvents lists substrings that must each appear in one of the recorded events.
		expectedEvents []string
	}{
		{
			name:              "retained PVs are left alone without the retained PV finalizer",
			deleteRetainedPVs: false,
			objects: []ctrlruntimeclient.Object{
				getPV("dynamic-retain-released", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeReleased),
			},
			expectedPolicies: map[string]corev1.PersistentVolumeReclaimPolicy{
				"dynamic-retain-released": corev1.PersistentVolumeReclaimRetain,
			},
			expectedRequeue: false,
		},
		{
			name:              "dynamically provisioned retained PVs are switched to Delete",
			deleteRetainedPVs: true,
			objects: []ctrlruntimeclient.Object{
				getPV("dynamic-retain-bound", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeBound),
				getPV("dynamic-retain-released", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeReleased),
				getPV("dynamic-delete", true, corev1.PersistentVolumeReclaimDelete, corev1.VolumeBound),
				getPV("static-retain", false, corev1.PersistentVolumeReclaimRetain, corev1.VolumeReleased),
			},
			expectedPolicies: map[string]corev1.PersistentVolumeReclaimPolicy{
				"dynamic-retain-bound":    corev1.PersistentVolumeReclaimDelete,
				"dynamic-retain-released": corev1.PersistentVolumeReclaimDelete,
				"dynamic-delete":          corev1.PersistentVolumeReclaimDelete,
				"static-retain":           corev1.PersistentVolumeReclaimRetain,
			},
			expectedRequeue: true,
			// One event per PV, each with the PV as related object, so they are not merged into one.
			expectedEvents: []string{
				"Normal ClusterCleanup Changed reclaim policy of PersistentVolume dynamic-retain-bound from Retain to Delete. related=dynamic-retain-bound",
				"Normal ClusterCleanup Changed reclaim policy of PersistentVolume dynamic-retain-released from Retain to Delete. related=dynamic-retain-released",
				// The PVs KKP waits for are named, each in its own event.
				"Normal ClusterCleanupWaiting Waiting for provisioner pd.csi.storage.gke.io to delete PersistentVolume dynamic-retain-bound (phase Bound). related=dynamic-retain-bound",
				"Normal ClusterCleanupWaiting Waiting for provisioner pd.csi.storage.gke.io to delete PersistentVolume dynamic-delete (phase Bound). related=dynamic-delete",
			},
		},
		{
			name:              "already released retained PV without any PVC is switched to Delete",
			deleteRetainedPVs: true,
			objects: []ctrlruntimeclient.Object{
				getPV("dynamic-retain-released", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeReleased),
			},
			expectedPolicies: map[string]corev1.PersistentVolumeReclaimPolicy{
				"dynamic-retain-released": corev1.PersistentVolumeReclaimDelete,
			},
			expectedRequeue: true,
		},
		{
			name:              "PVCs are deleted together with switching retained PVs",
			deleteRetainedPVs: true,
			objects: []ctrlruntimeclient.Object{
				&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Namespace: testNS, Name: "my-pvc"}},
				getPV("dynamic-retain-bound", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeBound),
			},
			expectedPolicies: map[string]corev1.PersistentVolumeReclaimPolicy{
				"dynamic-retain-bound": corev1.PersistentVolumeReclaimDelete,
			},
			expectedRequeue:     true,
			expectedDeletedPVCs: true,
		},
		{
			name:              "available retained PV is kept and does not block the deletion",
			deleteRetainedPVs: true,
			objects: []ctrlruntimeclient.Object{
				getPV("dynamic-retain-available", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeAvailable),
			},
			expectedPolicies: map[string]corev1.PersistentVolumeReclaimPolicy{
				"dynamic-retain-available": corev1.PersistentVolumeReclaimRetain,
			},
			expectedRequeue: false,
			expectedEvents:  []string{"Warning RetainedVolumeKept PersistentVolume dynamic-retain-available is Available"},
		},
		{
			name:              "available retained PV is kept while released ones are switched",
			deleteRetainedPVs: true,
			objects: []ctrlruntimeclient.Object{
				getPV("dynamic-retain-available", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeAvailable),
				getPV("dynamic-retain-released", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeReleased),
			},
			expectedPolicies: map[string]corev1.PersistentVolumeReclaimPolicy{
				"dynamic-retain-available": corev1.PersistentVolumeReclaimRetain,
				"dynamic-retain-released":  corev1.PersistentVolumeReclaimDelete,
			},
			expectedRequeue: true,
			expectedEvents:  []string{"Warning RetainedVolumeKept PersistentVolume dynamic-retain-available is Available"},
		},
		{
			name:              "retained PV that is already being deleted is kept and does not block the deletion",
			deleteRetainedPVs: true,
			objects: []ctrlruntimeclient.Object{
				func() *corev1.PersistentVolume {
					pv := getPV("dynamic-retain-terminating", true, corev1.PersistentVolumeReclaimRetain, corev1.VolumeBound)
					pv.DeletionTimestamp = &metav1.Time{Time: time.Now()}
					pv.Finalizers = []string{"kubernetes.io/pv-protection"}
					return pv
				}(),
			},
			expectedPolicies: map[string]corev1.PersistentVolumeReclaimPolicy{
				"dynamic-retain-terminating": corev1.PersistentVolumeReclaimRetain,
			},
			expectedRequeue: false,
			expectedEvents:  []string{"Warning RetainedVolumeKept PersistentVolume dynamic-retain-terminating was already being deleted"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			userClusterClient := fake.
				NewClientBuilder().
				WithScheme(testScheme).
				WithObjects(tc.objects...).
				Build()

			recorder := &relatedRecorder{FakeRecorder: events.FakeRecorder{Events: make(chan string, 100)}}
			d := &Deletion{
				recorder: recorder,
				userClusterClientGetter: func() (ctrlruntimeclient.Client, error) {
					return userClusterClient, nil
				},
			}

			cluster := getClusterWithFinalizer("cluster")

			requeue, err := d.cleanupVolumes(ctx, zap.NewNop().Sugar(), cluster, tc.deleteRetainedPVs)
			if err != nil {
				t.Fatalf("cleanupVolumes failed: %v", err)
			}

			if requeue != tc.expectedRequeue {
				t.Errorf("expected requeue=%v, got %v", tc.expectedRequeue, requeue)
			}

			for name, expected := range tc.expectedPolicies {
				pv := &corev1.PersistentVolume{}
				if err := userClusterClient.Get(ctx, types.NamespacedName{Name: name}, pv); err != nil {
					t.Fatalf("failed to get PV %s: %v", name, err)
				}

				if pv.Spec.PersistentVolumeReclaimPolicy != expected {
					t.Errorf("expected PV %s to have reclaim policy %s, got %s", name, expected, pv.Spec.PersistentVolumeReclaimPolicy)
				}
			}

			pvcs := &corev1.PersistentVolumeClaimList{}
			if err := userClusterClient.List(ctx, pvcs); err != nil {
				t.Fatalf("failed to list PVCs: %v", err)
			}

			if deleted := len(pvcs.Items) == 0; tc.expectedDeletedPVCs && !deleted {
				t.Errorf("expected PVCs to be deleted, but %d remain", len(pvcs.Items))
			}

			close(recorder.Events)
			var recorded []string
			for event := range recorder.Events {
				recorded = append(recorded, event)
			}

			for _, expected := range tc.expectedEvents {
				if !slices.ContainsFunc(recorded, func(event string) bool { return strings.Contains(event, expected) }) {
					t.Errorf("expected an event containing %q, got %v", expected, recorded)
				}
			}
		})
	}
}

func TestCleanupPolicyBindingsRemovesCleanupFinalizer(t *testing.T) {
	ctx := context.Background()

	cluster := &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster",
		},
		Status: kubermaticv1.ClusterStatus{
			NamespaceName: testNS,
		},
	}
	policyBinding := &kubermaticv1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "policy-binding",
			Namespace:  testNS,
			Finalizers: []string{kubermaticv1.PolicyBindingCleanupFinalizer},
		},
		Spec: kubermaticv1.PolicyBindingSpec{
			PolicyTemplateRef: corev1.ObjectReference{
				Name: "policy-template",
			},
		},
	}

	seedClient := fake.
		NewClientBuilder().
		WithScheme(testScheme).
		WithObjects(policyBinding).
		Build()

	deletion := &Deletion{
		seedClient: seedClient,
		recorder:   &events.FakeRecorder{},
	}

	if err := deletion.cleanupPolicyBindings(ctx, zap.NewNop().Sugar(), cluster); err != nil {
		t.Fatalf("cleanupPolicyBindings failed: %v", err)
	}

	updatedPolicyBinding := &kubermaticv1.PolicyBinding{}
	err := seedClient.Get(ctx, types.NamespacedName{Name: policyBinding.Name, Namespace: policyBinding.Namespace}, updatedPolicyBinding)
	if apierrors.IsNotFound(err) {
		return
	}
	if err != nil {
		t.Fatalf("failed to get PolicyBinding: %v", err)
	}
	for _, finalizer := range updatedPolicyBinding.Finalizers {
		if finalizer == kubermaticv1.PolicyBindingCleanupFinalizer {
			t.Fatalf("expected PolicyBinding cleanup finalizer to be removed, got %v", updatedPolicyBinding.Finalizers)
		}
	}
}

func TestCleanupPolicyBindingsUsesFallbackNamespace(t *testing.T) {
	ctx := context.Background()

	cluster := &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster",
		},
	}
	clusterNamespace := kubernetesprovider.NamespaceName(cluster.Name)
	policyBinding := &kubermaticv1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "policy-binding",
			Namespace:  clusterNamespace,
			Finalizers: []string{kubermaticv1.PolicyBindingCleanupFinalizer},
		},
		Spec: kubermaticv1.PolicyBindingSpec{
			PolicyTemplateRef: corev1.ObjectReference{
				Name: "policy-template",
			},
		},
	}

	seedClient := fake.
		NewClientBuilder().
		WithScheme(testScheme).
		WithObjects(policyBinding).
		Build()

	deletion := &Deletion{
		seedClient: seedClient,
		recorder:   &events.FakeRecorder{},
	}

	if err := deletion.cleanupPolicyBindings(ctx, zap.NewNop().Sugar(), cluster); err != nil {
		t.Fatalf("cleanupPolicyBindings failed: %v", err)
	}

	updatedPolicyBinding := &kubermaticv1.PolicyBinding{}
	err := seedClient.Get(ctx, types.NamespacedName{Name: policyBinding.Name, Namespace: policyBinding.Namespace}, updatedPolicyBinding)
	if apierrors.IsNotFound(err) {
		return
	}
	if err != nil {
		t.Fatalf("failed to get PolicyBinding: %v", err)
	}
	for _, finalizer := range updatedPolicyBinding.Finalizers {
		if finalizer == kubermaticv1.PolicyBindingCleanupFinalizer {
			t.Fatalf("expected PolicyBinding cleanup finalizer to be removed from fallback namespace, got %v", updatedPolicyBinding.Finalizers)
		}
	}
}

func TestCleanupClusterRemovesPolicyBindingFinalizersBeforeFinalizerGate(t *testing.T) {
	ctx := context.Background()

	cluster := &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "cluster",
			Finalizers: []string{
				kubermaticv1.NodeDeletionFinalizer,
			},
		},
		Status: kubermaticv1.ClusterStatus{
			NamespaceName: testNS,
		},
	}
	policyBinding := &kubermaticv1.PolicyBinding{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "policy-binding",
			Namespace:  testNS,
			Finalizers: []string{kubermaticv1.PolicyBindingCleanupFinalizer},
		},
		Spec: kubermaticv1.PolicyBindingSpec{
			PolicyTemplateRef: corev1.ObjectReference{
				Name: "policy-template",
			},
		},
	}

	seedClient := fake.
		NewClientBuilder().
		WithScheme(testScheme).
		WithObjects(cluster, policyBinding).
		Build()

	deletion := &Deletion{
		seedClient: seedClient,
		recorder:   &events.FakeRecorder{},
		userClusterClientGetter: func() (ctrlruntimeclient.Client, error) {
			return nil, fmt.Errorf("node cleanup blocked")
		},
	}

	if err := deletion.CleanupCluster(ctx, zap.NewNop().Sugar(), cluster); err == nil {
		t.Fatal("expected CleanupCluster to return node cleanup error")
	}

	updatedPolicyBinding := &kubermaticv1.PolicyBinding{}
	err := seedClient.Get(ctx, types.NamespacedName{Name: policyBinding.Name, Namespace: policyBinding.Namespace}, updatedPolicyBinding)
	if apierrors.IsNotFound(err) {
		return
	}
	if err != nil {
		t.Fatalf("failed to get PolicyBinding: %v", err)
	}
	for _, finalizer := range updatedPolicyBinding.Finalizers {
		if finalizer == kubermaticv1.PolicyBindingCleanupFinalizer {
			t.Fatalf("expected PolicyBinding cleanup finalizer to be removed before finalizer gate, got %v", updatedPolicyBinding.Finalizers)
		}
	}
}

func getClusterWithFinalizer(name string, finalizers ...string) *kubermaticv1.Cluster {
	return &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:       name,
			Finalizers: finalizers,
		},
	}
}

// Short circuit linter, we want to use this once https://github.com/kubernetes-sigs/controller-runtime/issues/702
// is resolved and we can enable all tests.
var _ = unstructuredWithAPIVersionAndKind

func unstructuredWithAPIVersionAndKind(apiVersion, kind string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetAPIVersion(apiVersion)
	u.SetKind(kind)
	return u
}
