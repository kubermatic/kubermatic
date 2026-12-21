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

package userclustermla

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sirupsen/logrus"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	fakectrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func legacyLokiLabels(component string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":      "loki-distributed",
		"app.kubernetes.io/instance":  LokiReleaseName,
		"app.kubernetes.io/component": component,
	}
}

func newLokiStatefulSet(name string, labels map[string]string) *appsv1.StatefulSet {
	return &appsv1.StatefulSet{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: LokiNamespace, Labels: labels}}
}

func newLokiDeployment(name string, labels map[string]string) *appsv1.Deployment {
	return &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: LokiNamespace, Labels: labels}}
}

func newLokiPod(name string, labels map[string]string) *corev1.Pod {
	return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: LokiNamespace, Labels: labels}}
}

func exists(t *testing.T, c ctrlruntimeclient.Client, obj ctrlruntimeclient.Object) bool {
	t.Helper()

	err := c.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(obj), obj)
	if err == nil {
		return true
	}
	if apierrors.IsNotFound(err) {
		return false
	}
	t.Fatalf("unexpected error: %v", err)

	return false
}

func TestMigrateLegacyLokiWorkloads(t *testing.T) {
	logger := logrus.NewEntry(logrus.New())

	t.Run("nothing to do on a fresh install or an already migrated release", func(t *testing.T) {
		// workloads of the new chart carry name=loki and must never be touched
		newIngester := newLokiStatefulSet("loki-distributed-ingester", map[string]string{
			"app.kubernetes.io/name": "loki", "app.kubernetes.io/instance": LokiReleaseName, "app.kubernetes.io/component": "ingester",
		})
		client := fakectrlruntimeclient.NewClientBuilder().WithObjects(newIngester).Build()
		backup := filepath.Join(t.TempDir(), "backup.yaml")

		flushed := 0
		migrated, err := migrateLegacyLokiWorkloads(context.Background(), logger, client, func(context.Context, types.NamespacedName) error {
			flushed++
			return nil
		}, backup)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if migrated {
			t.Error("expected no migration")
		}
		if flushed != 0 {
			t.Errorf("expected no flush, got %d", flushed)
		}
		if !exists(t, client, newLokiStatefulSet(newIngester.Name, nil)) {
			t.Error("workload of the new chart was deleted")
		}
		if _, err := os.Stat(backup); err == nil {
			t.Error("no backup should be written when there is nothing to migrate")
		}
	})

	t.Run("deletes legacy workloads, keeps volumes and foreign workloads, flushes ingesters, writes backup", func(t *testing.T) {
		client := fakectrlruntimeclient.NewClientBuilder().WithObjects(
			newLokiStatefulSet("loki-distributed-ingester", legacyLokiLabels("ingester")),
			newLokiStatefulSet("loki-distributed-compactor", legacyLokiLabels("compactor")),
			newLokiStatefulSet("loki-distributed-querier", legacyLokiLabels("querier")),
			newLokiDeployment("loki-distributed-distributor", legacyLokiLabels("distributor")),
			newLokiDeployment("loki-distributed-table-manager", legacyLokiLabels("table-manager")),
			newLokiPod("loki-distributed-ingester-0", legacyLokiLabels("ingester")),
			newLokiPod("loki-distributed-ingester-1", legacyLokiLabels("ingester")),
			newLokiPod("loki-distributed-querier-0", legacyLokiLabels("querier")),
			&corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-loki-distributed-ingester-0", Namespace: LokiNamespace}},
			// not part of the Loki release
			newLokiStatefulSet("cortex-ingester", map[string]string{"app.kubernetes.io/name": "cortex", "app.kubernetes.io/instance": "cortex"}),
		).Build()
		backup := filepath.Join(t.TempDir(), "backup.yaml")

		var flushedPods []string
		migrated, err := migrateLegacyLokiWorkloads(context.Background(), logger, client, func(_ context.Context, pod types.NamespacedName) error {
			flushedPods = append(flushedPods, pod.Name)
			return nil
		}, backup)
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if !migrated {
			t.Error("expected a migration")
		}

		for _, name := range []string{"loki-distributed-ingester", "loki-distributed-compactor", "loki-distributed-querier"} {
			if exists(t, client, newLokiStatefulSet(name, nil)) {
				t.Errorf("legacy StatefulSet %s still exists", name)
			}
		}
		for _, name := range []string{"loki-distributed-distributor", "loki-distributed-table-manager"} {
			if exists(t, client, newLokiDeployment(name, nil)) {
				t.Errorf("legacy Deployment %s still exists", name)
			}
		}
		if !exists(t, client, newLokiStatefulSet("cortex-ingester", nil)) {
			t.Error("a workload outside of the Loki release was deleted")
		}
		if !exists(t, client, &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: "data-loki-distributed-ingester-0", Namespace: LokiNamespace}}) {
			t.Error("PersistentVolumeClaim was deleted")
		}

		if len(flushedPods) != 2 {
			t.Errorf("expected both ingester pods to be flushed, got %v", flushedPods)
		}

		content, err := os.ReadFile(backup)
		if err != nil {
			t.Fatalf("backup was not written: %v", err)
		}
		for _, want := range []string{"loki-distributed-ingester", "loki-distributed-distributor", "loki-distributed-querier"} {
			if !strings.Contains(string(content), want) {
				t.Errorf("backup does not contain %s", want)
			}
		}

		// second run is a no-op
		migrated, err = migrateLegacyLokiWorkloads(context.Background(), logger, client, func(context.Context, types.NamespacedName) error {
			t.Error("flush must not run again")
			return nil
		}, filepath.Join(t.TempDir(), "second.yaml"))
		if err != nil || migrated {
			t.Errorf("second run: migrated=%v err=%v, want false/nil", migrated, err)
		}
	})

	t.Run("a failing flush does not block the migration", func(t *testing.T) {
		client := fakectrlruntimeclient.NewClientBuilder().WithObjects(
			newLokiStatefulSet("loki-distributed-ingester", legacyLokiLabels("ingester")),
			newLokiPod("loki-distributed-ingester-0", legacyLokiLabels("ingester")),
		).Build()

		migrated, err := migrateLegacyLokiWorkloads(context.Background(), logger, client, func(context.Context, types.NamespacedName) error {
			return errors.New("exec failed")
		}, filepath.Join(t.TempDir(), "backup.yaml"))
		if err != nil || !migrated {
			t.Fatalf("migrated=%v err=%v, want true/nil", migrated, err)
		}
		if exists(t, client, newLokiStatefulSet("loki-distributed-ingester", nil)) {
			t.Error("legacy StatefulSet still exists")
		}
	})

	t.Run("refuses to run when deleting the StatefulSet would delete its volumes", func(t *testing.T) {
		sts := newLokiStatefulSet("loki-distributed-ingester", legacyLokiLabels("ingester"))
		sts.Spec.PersistentVolumeClaimRetentionPolicy = &appsv1.StatefulSetPersistentVolumeClaimRetentionPolicy{
			WhenDeleted: appsv1.DeletePersistentVolumeClaimRetentionPolicyType,
			WhenScaled:  appsv1.RetainPersistentVolumeClaimRetentionPolicyType,
		}
		client := fakectrlruntimeclient.NewClientBuilder().WithObjects(sts).Build()

		migrated, err := migrateLegacyLokiWorkloads(context.Background(), logger, client, func(context.Context, types.NamespacedName) error {
			t.Error("flush must not run")
			return nil
		}, filepath.Join(t.TempDir(), "backup.yaml"))
		if err == nil || migrated {
			t.Fatalf("migrated=%v err=%v, want false/error", migrated, err)
		}
		if !exists(t, client, newLokiStatefulSet("loki-distributed-ingester", nil)) {
			t.Error("StatefulSet must be left untouched")
		}
	})
}
