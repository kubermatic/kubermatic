//go:build ee && integration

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
	"context"
	"testing"
	"time"

	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	"k8c.io/kubermatic/v2/pkg/test/fake"
	"k8c.io/reconciler/pkg/reconciling"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
)

// No CCM runs here and the host in the webhook URL does not exist, so each request that reaches the webhook
// shows what users see while the CCM is down.
func TestWebhookWithoutCCMIntegration(t *testing.T) {
	env := &envtest.Environment{}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("start API server: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("stop API server: %v", err)
		}
	})
	client, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: fake.NewScheme()})
	if err != nil {
		t.Fatal(err)
	}
	ca, err := triple.NewCA("root-ca")
	if err != nil {
		t.Fatal(err)
	}

	ctx := context.Background()
	register := func(t *testing.T, policy admissionregistrationv1.FailurePolicyType) string {
		t.Helper()
		if err := reconciling.ReconcileValidatingWebhookConfigurations(ctx, []reconciling.NamedValidatingWebhookConfigurationReconcilerFactory{
			ValidatingWebhookConfigurationReconciler(ca.Cert, "cluster-test", policy),
		}, "", client); err != nil {
			t.Fatal(err)
		}
		hook := &admissionregistrationv1.ValidatingWebhookConfiguration{}
		if err := client.Get(ctx, ctrlruntimeclient.ObjectKey{Name: WebhookConfigurationName}, hook); err != nil {
			t.Fatal(err)
		}
		return hook.ResourceVersion
	}
	create := func(obj ctrlruntimeclient.Object) error {
		return client.Create(ctx, obj)
	}

	// created before the webhook, to test the removal of a finalizer.
	inDeletion := webhookTestService("default", corev1.ServiceTypeLoadBalancer)
	inDeletion.Finalizers = []string{"example.com/test"}
	if err := create(inDeletion); err != nil {
		t.Fatal(err)
	}
	if err := client.Delete(ctx, inDeletion); err != nil {
		t.Fatal(err)
	}

	t.Run("Fail", func(t *testing.T) {
		if first, second := register(t, admissionregistrationv1.Fail), register(t, admissionregistrationv1.Fail); first != second {
			t.Errorf("reconciling an up-to-date registration changed resourceVersion %s to %s", first, second)
		}

		// the API server needs a moment to load the registration.
		if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 30*time.Second, true, func(context.Context) (bool, error) {
			return create(webhookTestService("default", corev1.ServiceTypeLoadBalancer)) != nil, nil
		}); err != nil {
			t.Fatalf("LoadBalancer Service was never refused: %v", err)
		}
		if err := create(webhookTestIngress()); err == nil {
			t.Error("Ingress must be refused")
		}

		if err := create(webhookTestService("default", corev1.ServiceTypeClusterIP)); err != nil {
			t.Errorf("ClusterIP Service must pass: %v", err)
		}
		if err := create(webhookTestService(metav1.NamespaceSystem, corev1.ServiceTypeLoadBalancer)); err != nil {
			t.Errorf("LoadBalancer Service in kube-system must pass: %v", err)
		}
		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(inDeletion), inDeletion); err != nil {
			t.Fatal(err)
		}
		inDeletion.Finalizers = nil
		if err := client.Update(ctx, inDeletion); err != nil {
			t.Errorf("removal of a finalizer must pass: %v", err)
		}
	})

	t.Run("Ignore", func(t *testing.T) {
		if first, second := register(t, admissionregistrationv1.Ignore), register(t, admissionregistrationv1.Ignore); first != second {
			t.Errorf("reconciling an up-to-date registration changed resourceVersion %s to %s", first, second)
		}
		if err := wait.PollUntilContextTimeout(ctx, 100*time.Millisecond, 30*time.Second, true, func(context.Context) (bool, error) {
			return create(webhookTestService("default", corev1.ServiceTypeLoadBalancer)) == nil, nil
		}); err != nil {
			t.Fatalf("LoadBalancer Service was never accepted: %v", err)
		}
		if err := create(webhookTestIngress()); err != nil {
			t.Errorf("Ingress must pass: %v", err)
		}
	})
}

func webhookTestService(namespace string, serviceType corev1.ServiceType) *corev1.Service {
	return &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "test-", Namespace: namespace},
		Spec:       corev1.ServiceSpec{Type: serviceType, Ports: []corev1.ServicePort{{Port: 80}}},
	}
}

func webhookTestIngress() *networkingv1.Ingress {
	return &networkingv1.Ingress{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "test-", Namespace: "default"},
		Spec: networkingv1.IngressSpec{
			IngressClassName: ptr.To("kubelb"),
			DefaultBackend:   &networkingv1.IngressBackend{Service: &networkingv1.IngressServiceBackend{Name: "test", Port: networkingv1.ServiceBackendPort{Number: 80}}},
		},
	}
}
