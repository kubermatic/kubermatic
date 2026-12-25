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
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"reflect"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	kubelbresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/utils/ptr"
)

func TestWebhookServingCertSecret(t *testing.T) {
	cluster := &kubermaticv1.Cluster{Status: kubermaticv1.ClusterStatus{NamespaceName: "cluster-test"}}
	reconcile := func(ca *triple.KeyPair, policy admissionregistrationv1.FailurePolicyType, existing *corev1.Secret) *corev1.Secret {
		t.Helper()
		caGetter := func() (*triple.KeyPair, error) { return ca, nil }
		_, reconcile := WebhookServingCertSecretReconciler(cluster, caGetter, policy)()
		secret, err := reconcile(existing.DeepCopy())
		if err != nil {
			t.Fatal(err)
		}
		if got := secret.Annotations[kubelbresources.WebhookFailurePolicyAnnotation]; got != string(policy) {
			t.Errorf("failure policy annotation = %q, want %q", got, policy)
		}

		// tls.crt and tls.key are the file names that the CCM reads.
		pair, err := tls.X509KeyPair(secret.Data["tls.crt"], secret.Data["tls.key"])
		if err != nil {
			t.Fatal(err)
		}
		roots := x509.NewCertPool()
		roots.AddCert(ca.Cert)
		if _, err := pair.Leaf.Verify(x509.VerifyOptions{
			// the host in the webhook URL has a trailing dot.
			DNSName: resources.GetAbsoluteServiceDNSName(kubelbresources.WebhookServiceName, "cluster-test"),
			Roots:   roots,
		}); err != nil {
			t.Errorf("certificate is not valid for the webhook URL: %v", err)
		}
		if !reflect.DeepEqual(pair.Leaf.ExtKeyUsage, []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth}) {
			t.Errorf("certificate usages = %v, want server authentication only", pair.Leaf.ExtKeyUsage)
		}
		return secret
	}

	newCA := func() *triple.KeyPair {
		ca, err := triple.NewCA("root-ca")
		if err != nil {
			t.Fatal(err)
		}
		return ca
	}
	ca := newCA()

	first := reconcile(ca, admissionregistrationv1.Ignore, &corev1.Secret{})
	second := reconcile(ca, admissionregistrationv1.Fail, first)
	if !bytes.Equal(first.Data["tls.crt"], second.Data["tls.crt"]) {
		t.Error("a new failure policy must not issue a new certificate")
	}
	third := reconcile(newCA(), admissionregistrationv1.Fail, second)
	if bytes.Equal(second.Data["tls.crt"], third.Data["tls.crt"]) {
		t.Error("a new CA must issue a new certificate")
	}
}

func TestWebhookNetworkPolicy(t *testing.T) {
	_, reconcile := WebhookNetworkPolicyReconciler()()
	np, err := reconcile(&networkingv1.NetworkPolicy{})
	if err != nil {
		t.Fatal(err)
	}

	port := func(number int32) networkingv1.NetworkPolicyPort {
		return networkingv1.NetworkPolicyPort{Protocol: ptr.To(corev1.ProtocolTCP), Port: ptr.To(intstr.FromInt32(number))}
	}
	want := networkingv1.NetworkPolicySpec{
		PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
		PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "kubelb-ccm"}},
		Ingress: []networkingv1.NetworkPolicyIngressRule{
			{
				From:  []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "apiserver"}}}},
				Ports: []networkingv1.NetworkPolicyPort{port(9443)},
			},
			{Ports: []networkingv1.NetworkPolicyPort{port(8082), port(8085)}},
		},
	}
	if !reflect.DeepEqual(np.Spec, want) {
		t.Errorf("policy = %+v, want %+v", np.Spec, want)
	}
}

func TestWebhookService(t *testing.T) {
	name, reconcile := WebhookServiceReconciler()()
	service, err := reconcile(&corev1.Service{})
	if err != nil {
		t.Fatal(err)
	}
	if name != "kubelb-ccm-webhook" || !reflect.DeepEqual(service.Spec.Selector, map[string]string{"app": "kubelb-ccm"}) {
		t.Errorf("service %q selects %v", name, service.Spec.Selector)
	}
	// 443 is the port in the webhook URL, 9443 the port of the CCM.
	if len(service.Spec.Ports) != 1 || service.Spec.Ports[0].Port != 443 || service.Spec.Ports[0].TargetPort != intstr.FromInt32(9443) {
		t.Errorf("service ports = %v, want 443 to 9443", service.Spec.Ports)
	}
}
