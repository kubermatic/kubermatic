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

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/reconciler/pkg/reconciling"

	corev1 "k8s.io/api/core/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	annotationKeyDescription = "description"

	// AnnDynamicallyProvisioned is added to a PV that is dynamically provisioned by kubernetes
	// Because the annotation is defined only at k8s.io/kubernetes, copying the content instead of vendoring
	// https://github.com/kubernetes/kubernetes/blob/v1.21.0/pkg/controller/volume/persistentvolume/util/util.go#L65
	AnnDynamicallyProvisioned = "pv.kubernetes.io/provisioned-by"
)

func (d *Deletion) cleanupVolumes(ctx context.Context, log *zap.SugaredLogger, cluster *kubermaticv1.Cluster, deleteRetainedPVs bool) (deletedSomeResource bool, err error) {
	userClusterClient, err := d.userClusterClientGetter()
	if err != nil {
		return false, err
	}

	// We disable the PV & PVC creation so nothing creates new PV's while we delete them
	if err := d.disablePVCreation(ctx, userClusterClient); err != nil {
		return false, fmt.Errorf("failed to disable future PV & PVC creation: %w", err)
	}

	pvcList := &corev1.PersistentVolumeClaimList{}
	if err := userClusterClient.List(ctx, pvcList); err != nil {
		return false, fmt.Errorf("failed to list PVCs from user cluster: %w", err)
	}

	allPVList := &corev1.PersistentVolumeList{}
	if err := userClusterClient.List(ctx, allPVList); err != nil {
		return false, fmt.Errorf("failed to list PVs from user cluster: %w", err)
	}

	// Switch dynamically provisioned PVs with reclaim policy Retain to Delete, so that the provisioner
	// removes their backing storage once they are released. This has to happen before the early
	// return below, because already released PVs have no PVC anymore. The PVs are updated in place,
	// so the filter below waits for them like for any other PV with reclaim policy Delete.
	if deleteRetainedPVs {
		for i := range allPVList.Items {
			pv := &allPVList.Items[i]
			if pv.Annotations[AnnDynamicallyProvisioned] == "" || pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimRetain {
				continue
			}

			// A PV that is already being deleted keeps its disk: the provisioner treats it as deleted and does not
			// add its finalizer anymore, so switching the reclaim policy would not help. Keep it and tell the user.
			if pv.DeletionTimestamp != nil {
				log.Infow("Keeping PV with reclaim policy Retain that is already being deleted, its disk will not be deleted", "pv", pv.Name)
				d.recorder.Eventf(cluster, pv, corev1.EventTypeWarning, "RetainedVolumeKept", "Reconciling", "PersistentVolume %s was already being deleted with reclaim policy Retain, so its disk is kept. Delete the disk manually if it is no longer needed.", pv.Name)
				continue
			}

			// Provisioners only delete released PVs. An available PV has no PVC that could be deleted,
			// so it would never be released and would block the cluster deletion forever. Keep it and its disk.
			if pv.Status.Phase == corev1.VolumeAvailable {
				log.Infow("Keeping available PV with reclaim policy Retain, its disk will not be deleted", "pv", pv.Name)
				d.recorder.Eventf(cluster, pv, corev1.EventTypeWarning, "RetainedVolumeKept", "Reconciling", "PersistentVolume %s is Available and not used by any PVC, so it and its disk are kept. Delete the disk manually if it is no longer needed.", pv.Name)
				continue
			}

			log.Infow("Changing reclaim policy of PV to Delete...", "pv", pv.Name)

			oldPV := pv.DeepCopy()
			pv.Spec.PersistentVolumeReclaimPolicy = corev1.PersistentVolumeReclaimDelete
			if err := userClusterClient.Patch(ctx, pv, ctrlruntimeclient.MergeFrom(oldPV)); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				return false, fmt.Errorf("failed to change reclaim policy of PV %s: %w", pv.Name, err)
			}

			d.recorder.Eventf(cluster, pv, corev1.EventTypeNormal, "ClusterCleanup", "Reconciling", "Changed reclaim policy of PersistentVolume %s from Retain to Delete.", pv.Name)
		}
	}

	pvList := &corev1.PersistentVolumeList{}
	for _, pv := range allPVList.Items {
		// Check only dynamically provisioned PVs with delete reclaim policy to verify provisioner has done the cleanup
		// this filters out everything else because we leave those be
		if pv.Annotations[AnnDynamicallyProvisioned] != "" && pv.Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimDelete {
			pvList.Items = append(pvList.Items, pv)
		}
	}

	// Do not attempt to delete any pods when there are no PVs and PVCs
	if len(pvcList.Items) == 0 && len(pvList.Items) == 0 {
		return deletedSomeResource, nil
	}

	// Delete all Pods that use PVs. We must keep the remaining pods, otherwise
	// we end up in a deadlock when CSI is used
	if err := d.cleanupPVCUsingPods(ctx, log, userClusterClient); err != nil {
		return false, fmt.Errorf("failed to clean up PV using pod from user cluster: %w", err)
	}

	// Delete PVC's
	for _, pvc := range pvcList.Items {
		if pvc.DeletionTimestamp == nil {
			identifier := fmt.Sprintf("%s/%s", pvc.Namespace, pvc.Name)
			log.Infow("Deleting PVC...", "pvc", identifier)

			if err := userClusterClient.Delete(ctx, &pvc); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				return deletedSomeResource, fmt.Errorf("failed to delete PVC from user cluster: %w", err)
			}
			deletedSomeResource = true
		}
	}

	if len(pvList.Items) > 0 {
		// We don't delete PVs but we want to wait for provisioners to cleanup dynamically provisioned PVs
		// pretend we need to requeue to avoid removing finalizer prematurely
		deletedSomeResource = true

		// Name each PV we wait for, so the user can find a PV that blocks the deletion, e.g. because
		// its provisioner was removed. The PV is the related object, so each PV gets its own event.
		for i := range pvList.Items {
			pv := &pvList.Items[i]
			d.recorder.Eventf(cluster, pv, corev1.EventTypeNormal, "ClusterCleanupWaiting", "Reconciling", "Waiting for provisioner %s to delete PersistentVolume %s (phase %s).", pv.Annotations[AnnDynamicallyProvisioned], pv.Name, pv.Status.Phase)
		}
	}

	return deletedSomeResource, nil
}

func (d *Deletion) disablePVCreation(ctx context.Context, userClusterClient ctrlruntimeclient.Client) error {
	// Prevent re-creation of PVs and PVCs by using an intentionally defunct admissionWebhook
	creatorGetters := []reconciling.NamedValidatingWebhookConfigurationReconcilerFactory{
		creationPreventingWebhook("", []string{"persistentvolumes", "persistentvolumeclaims"}),
	}
	if err := reconciling.ReconcileValidatingWebhookConfigurations(ctx, creatorGetters, "", userClusterClient); err != nil {
		return fmt.Errorf("failed to create ValidatingWebhookConfiguration to prevent creation of PVs/PVCs: %w", err)
	}

	return nil
}

func (d *Deletion) cleanupPVCUsingPods(ctx context.Context, log *zap.SugaredLogger, userClusterClient ctrlruntimeclient.Client) error {
	podList := &corev1.PodList{}
	if err := userClusterClient.List(ctx, podList); err != nil {
		return fmt.Errorf("failed to list Pods from user cluster: %w", err)
	}

	pvUsingPods := []*corev1.Pod{}
	for idx := range podList.Items {
		pod := &podList.Items[idx]
		if podUsesPV(pod) {
			pvUsingPods = append(pvUsingPods, pod)
		}
	}

	for _, pod := range pvUsingPods {
		if pod.DeletionTimestamp == nil {
			identifier := fmt.Sprintf("%s/%s", pod.Namespace, pod.Name)
			log.Infow("Deleting Pod...", "pod", identifier)

			if err := userClusterClient.Delete(ctx, pod); ctrlruntimeclient.IgnoreNotFound(err) != nil {
				return fmt.Errorf("failed to delete Pod: %w", err)
			}
		}
	}

	return nil
}

func podUsesPV(p *corev1.Pod) bool {
	for _, volume := range p.Spec.Volumes {
		if volume.PersistentVolumeClaim != nil {
			return true
		}
	}
	return false
}
