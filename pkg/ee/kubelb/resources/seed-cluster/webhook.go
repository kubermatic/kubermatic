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
	"strings"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	kubelbresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources"
	"k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/servingcerthelper"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	"k8c.io/reconciler/pkg/reconciling"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
)

const (
	webhookCertDir           = "/etc/kubernetes/webhook-serving-cert"
	webhookNetworkPolicyName = "kubelb-ccm-ingress"

	metricsPort = 8082
	healthPort  = 8085
)

// WebhookServiceReconciler returns the Service through which the apiserver reaches the CCM webhook.
func WebhookServiceReconciler() reconciling.NamedServiceReconcilerFactory {
	return func() (string, reconciling.ServiceReconciler) {
		return kubelbresources.WebhookServiceName, func(se *corev1.Service) (*corev1.Service, error) {
			baseLabels := resources.BaseAppLabels(resources.KubeLBDeploymentName, nil)
			kubernetes.EnsureLabels(se, baseLabels)

			se.Spec.Type = corev1.ServiceTypeClusterIP
			se.Spec.Selector = baseLabels
			se.Spec.Ports = []corev1.ServicePort{
				{
					Name:       "webhook-server",
					Port:       443,
					Protocol:   corev1.ProtocolTCP,
					TargetPort: intstr.FromInt32(resources.KubeLBWebhookListenPort),
				},
			}

			return se, nil
		}
	}
}

// WebhookServingCertSecretReconciler returns the serving certificate of the CCM webhook, together with the
// failure policy for the user-cluster-controller-manager.
func WebhookServingCertSecretReconciler(cluster *kubermaticv1.Cluster, caGetter servingcerthelper.CAGetter, failurePolicy admissionregistrationv1.FailurePolicyType) reconciling.NamedSecretReconcilerFactory {
	// names in certificates have no trailing dot, clients ignore the one in the webhook URL.
	dnsName := strings.TrimSuffix(resources.GetAbsoluteServiceDNSName(kubelbresources.WebhookServiceName, cluster.Status.NamespaceName), ".")
	keyConfigGetter := func() (triple.KeyConfig, error) {
		return certificates.CertificateKeyConfig(cluster)
	}

	name, reconcileCert := servingcerthelper.ServingCertSecretReconciler(caGetter, kubelbresources.WebhookServingCertSecretName,
		dnsName, []string{dnsName}, nil, keyConfigGetter)()

	return func() (string, reconciling.SecretReconciler) {
		return name, func(s *corev1.Secret) (*corev1.Secret, error) {
			kubernetes.EnsureAnnotations(s, map[string]string{
				kubelbresources.WebhookFailurePolicyAnnotation: string(failurePolicy),
			})
			return reconcileCert(s)
		}
	}
}

// WebhookNetworkPolicyReconciler ensures that only the apiserver of the same user cluster reaches the CCM
// webhook. The metrics and health ports stay open.
func WebhookNetworkPolicyReconciler() reconciling.NamedNetworkPolicyReconcilerFactory {
	return func() (string, reconciling.NetworkPolicyReconciler) {
		return webhookNetworkPolicyName, func(np *networkingv1.NetworkPolicy) (*networkingv1.NetworkPolicy, error) {
			np.Spec = networkingv1.NetworkPolicySpec{
				PolicyTypes: []networkingv1.PolicyType{
					networkingv1.PolicyTypeIngress,
				},
				PodSelector: metav1.LabelSelector{
					MatchLabels: resources.BaseAppLabels(resources.KubeLBDeploymentName, nil),
				},
				Ingress: []networkingv1.NetworkPolicyIngressRule{
					{
						From: []networkingv1.NetworkPolicyPeer{
							{
								PodSelector: &metav1.LabelSelector{
									MatchLabels: resources.BaseAppLabels(resources.ApiserverDeploymentName, nil),
								},
							},
						},
						Ports: []networkingv1.NetworkPolicyPort{tcpPort(resources.KubeLBWebhookListenPort)},
					},
					{
						Ports: []networkingv1.NetworkPolicyPort{tcpPort(metricsPort), tcpPort(healthPort)},
					},
				},
			}

			return np, nil
		}
	}
}

func tcpPort(port int32) networkingv1.NetworkPolicyPort {
	return networkingv1.NetworkPolicyPort{
		Protocol: ptr.To(corev1.ProtocolTCP),
		Port:     ptr.To(intstr.FromInt32(port)),
	}
}
