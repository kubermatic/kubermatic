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
	"fmt"
	"time"

	"github.com/sirupsen/logrus"

	"k8c.io/kubermatic/v2/pkg/install/util"
	"k8c.io/kubermatic/v2/pkg/util/podexec"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/rest"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	// legacyLokiChartLabelValue is the app.kubernetes.io/name label of all workloads created by the
	// deprecated loki-distributed Helm chart. The loki chart that replaced it uses "loki".
	legacyLokiChartLabelValue = "loki-distributed"

	// lokiWorkloadDeletionTimeout is how long to wait for the old Pods to be gone, so that the new
	// workloads can mount the retained volumes.
	lokiWorkloadDeletionTimeout = 5 * time.Minute
)

// ingesterFlusher makes a (legacy) ingester write all in-memory chunks to the object store.
type ingesterFlusher func(ctx context.Context, pod types.NamespacedName) error

// newIngesterFlusher returns a flusher that executes the flush API call inside the ingester container.
func newIngesterFlusher(restConfig *rest.Config) ingesterFlusher {
	return func(ctx context.Context, pod types.NamespacedName) error {
		// flush_shutdown flushes all chunks, even if the ingester is configured otherwise, and
		// cleans up the WAL; the Pod is deleted right afterwards anyway.
		_, stderr, err := podexec.ExecuteCommand(ctx, restConfig, pod, "ingester",
			"wget", "-q", "-O", "-", "--post-data=flush", "http://localhost:3100/ingester/flush_shutdown")
		if err != nil {
			return fmt.Errorf("%w: %s", err, stderr)
		}

		return nil
	}
}

// migrateLegacyLokiWorkloads prepares an existing release of the deprecated loki-distributed chart
// for the upgrade to the loki chart. The new chart uses different (immutable) selector labels and
// StatefulSet/Deployment kinds, so Helm cannot patch the existing workloads in place. The workloads
// are backed up, the ingesters are flushed and the workloads are deleted. All PersistentVolumeClaims
// and the data in the object store are kept; the new workloads re-use the claims by name.
//
// It reports whether any workload was migrated. It is safe to call repeatedly, workloads created by
// the new chart are never touched.
func migrateLegacyLokiWorkloads(
	ctx context.Context,
	logger logrus.FieldLogger,
	client ctrlruntimeclient.Client,
	flush ingesterFlusher,
	backupFile string,
) (bool, error) {
	legacy := ctrlruntimeclient.MatchingLabels{
		"app.kubernetes.io/name":     legacyLokiChartLabelValue,
		"app.kubernetes.io/instance": LokiReleaseName,
	}

	statefulSets := appsv1.StatefulSetList{}
	if err := client.List(ctx, &statefulSets, ctrlruntimeclient.InNamespace(LokiNamespace), legacy); err != nil {
		return false, fmt.Errorf("failed to list legacy Loki StatefulSets: %w", err)
	}

	deployments := appsv1.DeploymentList{}
	if err := client.List(ctx, &deployments, ctrlruntimeclient.InNamespace(LokiNamespace), legacy); err != nil {
		return false, fmt.Errorf("failed to list legacy Loki Deployments: %w", err)
	}

	if len(statefulSets.Items)+len(deployments.Items) == 0 {
		return false, nil
	}

	// Deleting a StatefulSet must never take its volumes with it, the chunks and index files that
	// were not uploaded yet live on them.
	for _, sts := range statefulSets.Items {
		policy := sts.Spec.PersistentVolumeClaimRetentionPolicy
		if policy != nil && policy.WhenDeleted == appsv1.DeletePersistentVolumeClaimRetentionPolicyType {
			return false, fmt.Errorf("StatefulSet %s/%s is configured to delete its PersistentVolumeClaims when it is deleted; refusing to migrate, please set persistentVolumeClaimRetentionPolicy.whenDeleted to Retain first", sts.Namespace, sts.Name)
		}
	}

	logger.Warnf("Found Loki workloads of the deprecated loki-distributed chart (%d StatefulSets, %d Deployments).", len(statefulSets.Items), len(deployments.Items))
	logger.Warn("They cannot be upgraded in place and will be replaced; PersistentVolumeClaims and stored logs are kept. Log ingestion and queries are interrupted until the new workloads are ready.")

	// 1: back up everything that is about to be deleted
	backup := []unstructured.Unstructured{}
	for i := range statefulSets.Items {
		backup = append(backup, toBackupObject(&statefulSets.Items[i], "StatefulSet"))
	}
	for i := range deployments.Items {
		backup = append(backup, toBackupObject(&deployments.Items[i], "Deployment"))
	}

	logger.Infof("Storing the old workloads in file: %s", backupFile)
	if err := util.DumpResources(ctx, backupFile, backup); err != nil {
		return false, fmt.Errorf("failed to back up the Loki workloads, nothing was removed: %w", err)
	}

	// 2: flush the ingesters, so that no recent logs depend on a WAL replay by the new version
	if err := flushLegacyIngesters(ctx, logger, client, legacy, flush); err != nil {
		return false, err
	}

	// 3: delete the workloads, waiting for their Pods to terminate
	logger.Info("Deleting the old Loki workloads…")
	foreground := ctrlruntimeclient.PropagationPolicy(metav1.DeletePropagationForeground)

	objects := []ctrlruntimeclient.Object{}
	for i := range statefulSets.Items {
		objects = append(objects, &statefulSets.Items[i])
	}
	for i := range deployments.Items {
		objects = append(objects, &deployments.Items[i])
	}

	for _, obj := range objects {
		if err := client.Delete(ctx, obj, foreground); ctrlruntimeclient.IgnoreNotFound(err) != nil {
			return false, fmt.Errorf("failed to delete %T %s/%s: %w\n\nuse the backup file %s to check the changes and restore if needed", obj, obj.GetNamespace(), obj.GetName(), err, backupFile)
		}
	}

	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, lokiWorkloadDeletionTimeout, true, func(ctx context.Context) (bool, error) {
		for _, obj := range objects {
			err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(obj), obj.DeepCopyObject().(ctrlruntimeclient.Object))
			if err == nil {
				return false, nil
			}
			if !apierrors.IsNotFound(err) {
				return false, err
			}
		}

		return true, nil
	})
	if err != nil {
		return false, fmt.Errorf("old Loki workloads did not terminate in time: %w", err)
	}

	return true, nil
}

func flushLegacyIngesters(ctx context.Context, logger logrus.FieldLogger, client ctrlruntimeclient.Client, legacy ctrlruntimeclient.MatchingLabels, flush ingesterFlusher) error {
	pods := corev1.PodList{}
	selector := ctrlruntimeclient.MatchingLabels{"app.kubernetes.io/component": "ingester"}
	for k, v := range legacy {
		selector[k] = v
	}

	if err := client.List(ctx, &pods, ctrlruntimeclient.InNamespace(LokiNamespace), selector); err != nil {
		return fmt.Errorf("failed to list legacy Loki ingester Pods: %w", err)
	}

	for _, pod := range pods.Items {
		if pod.DeletionTimestamp != nil || pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded {
			continue
		}

		logger.Infof("Flushing ingester %s…", pod.Name)

		// This is best effort: with the WAL enabled, unflushed data on the retained volume is
		// replayed by the new ingester, so a failure here is not a reason to abort.
		if err := flush(ctx, ctrlruntimeclient.ObjectKeyFromObject(&pod)); err != nil {
			logger.Warnf("Failed to flush ingester %s, relying on the WAL on its volume: %v", pod.Name, err)
		}
	}

	return nil
}

func toBackupObject(obj ctrlruntimeclient.Object, kind string) unstructured.Unstructured {
	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		// converting a well-formed typed object cannot fail; fall back to the bare identity
		content = map[string]any{}
	}

	u := unstructured.Unstructured{Object: content}
	u.SetAPIVersion("apps/v1")
	u.SetKind(kind)
	u.SetManagedFields(nil)
	u.SetResourceVersion("")
	u.SetUID("")

	return u
}
