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

package clusterdeletion

import (
	"context"
	"testing"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	kuberneteshelper "k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/test/fake"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/events"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// keepFinalizer keeps the Cluster object, so that the test can read it after the cleanup.
const keepFinalizer = "test.k8c.io/keep"

func getDeletedCluster(namespace string, finalizers ...string) *kubermaticv1.Cluster {
	cluster := getClusterWithFinalizer("cluster", append(finalizers, keepFinalizer)...)
	now := metav1.NewTime(time.Now().Truncate(time.Second))
	cluster.DeletionTimestamp = &now
	cluster.Status.NamespaceName = namespace

	return cluster
}

func TestCleanupClusterWithRetainedPVFinalizer(t *testing.T) {
	testCases := []struct {
		name       string
		finalizers []string
		policy     corev1.PersistentVolumeReclaimPolicy
	}{
		{
			name:       "only the retained PV finalizer, PV with Retain",
			finalizers: []string{kubermaticv1.InClusterRetainedPVCleanupFinalizer},
			policy:     corev1.PersistentVolumeReclaimRetain,
		},
		{
			name:       "both PV finalizers, PV with Delete",
			finalizers: []string{kubermaticv1.InClusterPVCleanupFinalizer, kubermaticv1.InClusterRetainedPVCleanupFinalizer},
			policy:     corev1.PersistentVolumeReclaimDelete,
		},
		{
			name:       "both PV finalizers, PV with Retain",
			finalizers: []string{kubermaticv1.InClusterPVCleanupFinalizer, kubermaticv1.InClusterRetainedPVCleanupFinalizer},
			policy:     corev1.PersistentVolumeReclaimRetain,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			cluster := getDeletedCluster(testNS, append(tc.finalizers, kubermaticv1.NodeDeletionFinalizer)...)
			seedClient := fake.NewClientBuilder().WithObjects(cluster).Build()

			pv := getPV("pv", true, tc.policy, corev1.VolumeReleased)
			userClusterClient := fake.
				NewClientBuilder().
				WithScheme(testScheme).
				WithObjects(pv, &clusterv1alpha1.Machine{
					ObjectMeta: metav1.ObjectMeta{Namespace: metav1.NamespaceSystem, Name: "machine"},
				}).
				Build()

			d := New(seedClient, &events.FakeRecorder{}, func() (ctrlruntimeclient.Client, error) {
				return userClusterClient, nil
			})

			// cleanup runs one reconcile and returns the Cluster and the number of Machines after it.
			cleanup := func() (*kubermaticv1.Cluster, int) {
				t.Helper()

				current := &kubermaticv1.Cluster{}
				if err := seedClient.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(cluster), current); err != nil {
					t.Fatalf("failed to get Cluster: %v", err)
				}
				if err := d.CleanupCluster(ctx, zap.NewNop().Sugar(), current); err != nil {
					t.Fatalf("CleanupCluster failed: %v", err)
				}
				if err := seedClient.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(cluster), current); err != nil {
					t.Fatalf("failed to get Cluster: %v", err)
				}

				machines := &clusterv1alpha1.MachineList{}
				if err := userClusterClient.List(ctx, machines); err != nil {
					t.Fatalf("failed to list Machines: %v", err)
				}

				return current, len(machines.Items)
			}

			// while the PV exists, no reconcile may touch the finalizers or the Machine
			for range 2 {
				current, machines := cleanup()

				if !kuberneteshelper.HasFinalizer(current, tc.finalizers...) {
					t.Errorf("expected finalizers %v to stay while the PV exists, got %v", tc.finalizers, current.Finalizers)
				}
				if machines != 1 {
					t.Error("Machine was deleted while the PV still exists")
				}

				if err := userClusterClient.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(pv), pv); err != nil {
					t.Fatalf("failed to get PV: %v", err)
				}
				if policy := pv.Spec.PersistentVolumeReclaimPolicy; policy != corev1.PersistentVolumeReclaimDelete {
					t.Errorf("expected PV to have reclaim policy Delete, got %s", policy)
				}
			}

			// stands for the provisioner, which removes the PV together with its disk
			if err := userClusterClient.Delete(ctx, pv); err != nil {
				t.Fatalf("failed to delete PV: %v", err)
			}

			current, machines := cleanup()
			if kuberneteshelper.HasAnyFinalizer(current, tc.finalizers...) {
				t.Errorf("expected finalizers %v to be removed after the PV is gone, got %v", tc.finalizers, current.Finalizers)
			}
			if machines != 0 {
				t.Error("expected Machine to be deleted after the PV is gone")
			}

			current, _ = cleanup()
			if kuberneteshelper.HasFinalizer(current, kubermaticv1.NodeDeletionFinalizer) {
				t.Errorf("expected node finalizer to be removed after the Machine is gone, got %v", current.Finalizers)
			}
		})
	}
}
