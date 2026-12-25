//go:build ee

/*
                  Kubermatic Enterprise Read-Only License
                         Version 1.0 ("KERO-1.0”)
                     Copyright © 2021 Kubermatic GmbH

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

package resources

import (
	"crypto/x509"

	kubelbresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	"k8c.io/reconciler/pkg/reconciling"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

// WebhookConfigurationName must differ from "kubelb-ccm", the name that the KubeLB CCM Helm chart uses for its
// own webhook. KKP deletes the object with this name in clusters without the webhook.
const WebhookConfigurationName = "kubermatic-kubelb-ccm"

// ValidatingWebhookConfigurationReconciler registers the webhook of the CCM, which runs in the seed cluster.
// The rules are those of the KubeLB CCM Helm chart.
func ValidatingWebhookConfigurationReconciler(caCert *x509.Certificate, namespace string, failurePolicy admissionregistrationv1.FailurePolicyType) reconciling.NamedValidatingWebhookConfigurationReconcilerFactory {
	return func() (string, reconciling.ValidatingWebhookConfigurationReconciler) {
		return WebhookConfigurationName, func(hook *admissionregistrationv1.ValidatingWebhookConfiguration) (*admissionregistrationv1.ValidatingWebhookConfiguration, error) {
			hook.Labels = resources.BaseAppLabels(resources.KubeLBAppName, nil)

			// all fields that the API server defaults are set, or each reconciliation would update the object.
			hook.Webhooks = []admissionregistrationv1.ValidatingWebhook{
				{
					Name:                    "validate.ccm.kubelb.k8c.io",
					AdmissionReviewVersions: []string{"v1"},
					MatchPolicy:             ptr.To(admissionregistrationv1.Equivalent),
					FailurePolicy:           &failurePolicy,
					SideEffects:             ptr.To(admissionregistrationv1.SideEffectClassNone),
					TimeoutSeconds:          ptr.To[int32](5),
					ClientConfig: admissionregistrationv1.WebhookClientConfig{
						CABundle: triple.EncodeCertPEM(caCert),
						URL:      ptr.To("https://" + resources.GetAbsoluteServiceDNSName(kubelbresources.WebhookServiceName, namespace) + "/validate"),
					},
					ObjectSelector: &metav1.LabelSelector{},
					NamespaceSelector: &metav1.LabelSelector{
						MatchExpressions: []metav1.LabelSelectorRequirement{{
							Key:      corev1.LabelMetadataName,
							Operator: metav1.LabelSelectorOpNotIn,
							Values:   []string{metav1.NamespaceSystem},
						}},
					},
					// The API server evaluates these conditions itself. With the failure policy Fail and a CCM that is
					// down, KKP and users can still write other Services, and controllers can still remove finalizers.
					MatchConditions: []admissionregistrationv1.MatchCondition{
						{
							Name:       "only-load-balancer-services",
							Expression: "request.resource.resource != 'services' || object.spec.type == 'LoadBalancer'",
						},
						{
							Name:       "not-in-deletion",
							Expression: "!has(object.metadata.deletionTimestamp)",
						},
					},
					Rules: []admissionregistrationv1.RuleWithOperations{
						webhookRule("", "v1", "services"),
						webhookRule("networking.k8s.io", "v1", "ingresses"),
						webhookRule("gateway.networking.k8s.io", "*", "gateways", "httproutes", "grpcroutes", "tlsroutes", "tcproutes", "udproutes"),
					},
				},
			}

			return hook, nil
		}
	}
}

func webhookRule(apiGroup, apiVersion string, resources ...string) admissionregistrationv1.RuleWithOperations {
	return admissionregistrationv1.RuleWithOperations{
		Operations: []admissionregistrationv1.OperationType{
			admissionregistrationv1.Create,
			admissionregistrationv1.Update,
		},
		Rule: admissionregistrationv1.Rule{
			APIGroups:   []string{apiGroup},
			APIVersions: []string{apiVersion},
			Resources:   resources,
			Scope:       ptr.To(admissionregistrationv1.AllScopes),
		},
	}
}
