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

package machine

import (
	"crypto/x509"
	"fmt"

	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"
	"k8c.io/reconciler/pkg/reconciling"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

// SecureBootWebhookName is the name of the validating and mutating MachineDeployment Secure Boot
// webhook configurations. It sorts before the machine-controller configuration, so the API server
// calls the KKP defaulting first and machine-controller validates the defaulted bootMode.
const SecureBootWebhookName = "kubermatic-machinedeployment-secure-boot"

func secureBootWebhookURL(namespace, path string) string {
	return fmt.Sprintf("https://%s.%s.svc.cluster.local.:%d%s",
		resources.UserClusterWebhookServiceName,
		namespace,
		resources.UserClusterWebhookUserListenPort,
		path,
	)
}

func secureBootRules(operations ...admissionregistrationv1.OperationType) []admissionregistrationv1.RuleWithOperations {
	scope := admissionregistrationv1.NamespacedScope

	// only the main resource: /scale and /status requests never reach the webhook
	return []admissionregistrationv1.RuleWithOperations{{
		Rule: admissionregistrationv1.Rule{
			APIGroups:   []string{clusterv1alpha1.SchemeGroupVersion.Group},
			APIVersions: []string{clusterv1alpha1.SchemeGroupVersion.Version},
			Resources:   []string{"machinedeployments"},
			Scope:       &scope,
		},
		Operations: operations,
	}}
}

// SecureBootMutatingWebhookConfigurationReconciler returns the MachineDeployment Secure Boot defaulting webhook configuration.
func SecureBootMutatingWebhookConfigurationReconciler(caCert *x509.Certificate, namespace string) reconciling.NamedMutatingWebhookConfigurationReconcilerFactory {
	return func() (string, reconciling.MutatingWebhookConfigurationReconciler) {
		return SecureBootWebhookName, func(hook *admissionregistrationv1.MutatingWebhookConfiguration) (*admissionregistrationv1.MutatingWebhookConfiguration, error) {
			url := secureBootWebhookURL(namespace, resources.MachineDeploymentSecureBootMutatingWebhookPath)

			hook.Webhooks = []admissionregistrationv1.MutatingWebhook{{
				Name:                    "secure-boot.machinedeployments.cluster.k8c.io",
				AdmissionReviewVersions: []string{admissionregistrationv1.SchemeGroupVersion.Version},
				MatchPolicy:             ptr.To(admissionregistrationv1.Exact),
				FailurePolicy:           ptr.To(admissionregistrationv1.Fail),
				ReinvocationPolicy:      ptr.To(admissionregistrationv1.IfNeededReinvocationPolicy),
				SideEffects:             ptr.To(admissionregistrationv1.SideEffectClassNone),
				TimeoutSeconds:          ptr.To[int32](3),
				ClientConfig: admissionregistrationv1.WebhookClientConfig{
					CABundle: triple.EncodeCertPEM(caCert),
					URL:      &url,
				},
				ObjectSelector:    &metav1.LabelSelector{},
				NamespaceSelector: &metav1.LabelSelector{},
				Rules:             secureBootRules(admissionregistrationv1.Create),
			}}

			return hook, nil
		}
	}
}

// SecureBootValidatingWebhookConfigurationReconciler returns the MachineDeployment Secure Boot validation webhook configuration.
func SecureBootValidatingWebhookConfigurationReconciler(caCert *x509.Certificate, namespace string) reconciling.NamedValidatingWebhookConfigurationReconcilerFactory {
	return func() (string, reconciling.ValidatingWebhookConfigurationReconciler) {
		return SecureBootWebhookName, func(hook *admissionregistrationv1.ValidatingWebhookConfiguration) (*admissionregistrationv1.ValidatingWebhookConfiguration, error) {
			url := secureBootWebhookURL(namespace, resources.MachineDeploymentSecureBootValidatingWebhookPath)

			hook.Webhooks = []admissionregistrationv1.ValidatingWebhook{{
				Name:                    "secure-boot.machinedeployments.cluster.k8c.io",
				AdmissionReviewVersions: []string{admissionregistrationv1.SchemeGroupVersion.Version},
				MatchPolicy:             ptr.To(admissionregistrationv1.Exact),
				FailurePolicy:           ptr.To(admissionregistrationv1.Fail),
				SideEffects:             ptr.To(admissionregistrationv1.SideEffectClassNone),
				TimeoutSeconds:          ptr.To[int32](3),
				ClientConfig: admissionregistrationv1.WebhookClientConfig{
					CABundle: triple.EncodeCertPEM(caCert),
					URL:      &url,
				},
				ObjectSelector:    &metav1.LabelSelector{},
				NamespaceSelector: &metav1.LabelSelector{},
				Rules:             secureBootRules(admissionregistrationv1.Create, admissionregistrationv1.Update),
				// skip updates that leave the template alone (scaling, annotations, finalizers);
				// the has() guards keep a malformed object from failing the CEL evaluation
				MatchConditions: []admissionregistrationv1.MatchCondition{{
					Name: "template-changed",
					Expression: "request.operation != 'UPDATE' || " +
						"!has(object.spec) || !has(oldObject.spec) || " +
						"!has(object.spec.template) || !has(oldObject.spec.template) || " +
						"object.spec.template != oldObject.spec.template",
				}},
			}}

			return hook, nil
		}
	}
}
