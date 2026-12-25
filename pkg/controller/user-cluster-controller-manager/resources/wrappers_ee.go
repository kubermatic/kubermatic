//go:build ee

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

package resources

import (
	"context"
	"crypto/x509"
	"fmt"

	kubelbresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources"
	kubelbuserclusterresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources/user-cluster"
	"k8c.io/reconciler/pkg/reconciling"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
)

// reconcileKubeLBWebhook registers the webhook of the KubeLB CCM as long as the KubeLB controller in the seed
// cluster provides a serving certificate for it, and removes the registration otherwise.
func (r *reconciler) reconcileKubeLBWebhook(ctx context.Context, caCert *x509.Certificate) error {
	servingCert := &corev1.Secret{}
	err := r.seedClient.Get(ctx, types.NamespacedName{Namespace: r.namespace, Name: kubelbresources.WebhookServingCertSecretName}, servingCert)
	if apierrors.IsNotFound(err) {
		return r.ensureKubeLBWebhookIsRemoved(ctx)
	}
	if err != nil {
		return fmt.Errorf("failed to get KubeLB webhook serving certificate: %w", err)
	}

	failurePolicy := admissionregistrationv1.Ignore
	if servingCert.Annotations[kubelbresources.WebhookFailurePolicyAnnotation] == string(admissionregistrationv1.Fail) {
		failurePolicy = admissionregistrationv1.Fail
	}

	creators := []reconciling.NamedValidatingWebhookConfigurationReconcilerFactory{
		kubelbuserclusterresources.ValidatingWebhookConfigurationReconciler(caCert, r.namespace, failurePolicy),
	}
	if err := reconciling.ReconcileValidatingWebhookConfigurations(ctx, creators, "", r); err != nil {
		return fmt.Errorf("failed to reconcile KubeLB ValidatingWebhookConfiguration: %w", err)
	}
	return nil
}

func (r *reconciler) ensureKubeLBWebhookIsRemoved(ctx context.Context) error {
	hook := &admissionregistrationv1.ValidatingWebhookConfiguration{}
	// check the cache first to avoid a DELETE on every reconcile.
	err := r.Get(ctx, types.NamespacedName{Name: kubelbuserclusterresources.WebhookConfigurationName}, hook)
	if err == nil {
		err = r.Delete(ctx, hook)
	}
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to ensure KubeLB ValidatingWebhookConfiguration is removed/not present: %w", err)
	}
	return nil
}
