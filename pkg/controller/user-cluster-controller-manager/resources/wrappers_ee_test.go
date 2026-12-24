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
	"errors"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	kubelbresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/keyutil"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestReconcileKubeLBWebhook(t *testing.T) {
	ctx := context.Background()
	const namespace = "cluster-test"
	key := types.NamespacedName{Name: "kubermatic-kubelb-ccm"}

	ca, err := triple.NewCA("root-ca")
	if err != nil {
		t.Fatal(err)
	}
	servingCert := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: kubelbresources.WebhookServingCertSecretName, Namespace: namespace}}
	// the KubeLB CCM Helm chart uses this name, KKP must never touch it.
	helmHook := &admissionregistrationv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: "kubelb-ccm"}}

	r := &reconciler{
		Client:     fake.NewClientBuilder().WithObjects(helmHook).Build(),
		seedClient: fake.NewClientBuilder().WithObjects(servingCert).Build(),
		namespace:  namespace,
	}
	reconcile := func() {
		t.Helper()
		if err := r.reconcileKubeLBWebhook(ctx, ca.Cert); err != nil {
			t.Fatal(err)
		}
		if err := r.Get(ctx, types.NamespacedName{Name: helmHook.Name}, &admissionregistrationv1.ValidatingWebhookConfiguration{}); err != nil {
			t.Fatalf("webhook of the Helm chart must survive: %v", err)
		}
	}
	assertPolicy := func(want admissionregistrationv1.FailurePolicyType) *admissionregistrationv1.ValidatingWebhookConfiguration {
		t.Helper()
		hook := &admissionregistrationv1.ValidatingWebhookConfiguration{}
		if err := r.Get(ctx, key, hook); err != nil {
			t.Fatal(err)
		}
		if len(hook.Webhooks) != 1 || *hook.Webhooks[0].FailurePolicy != want {
			t.Fatalf("webhooks = %v, want one with failure policy %s", hook.Webhooks, want)
		}
		if url := hook.Webhooks[0].ClientConfig.URL; url == nil || *url != "https://kubelb-ccm-webhook.cluster-test.svc.cluster.local./validate" {
			t.Fatalf("webhook URL = %v", ptr.Deref(url, "<nil>"))
		}
		return hook
	}

	for value, want := range map[string]admissionregistrationv1.FailurePolicyType{
		"": admissionregistrationv1.Ignore, "unknown": admissionregistrationv1.Ignore,
		"Ignore": admissionregistrationv1.Ignore, "Fail": admissionregistrationv1.Fail,
	} {
		servingCert.Annotations = map[string]string{kubelbresources.WebhookFailurePolicyAnnotation: value}
		if err := r.seedClient.Update(ctx, servingCert); err != nil {
			t.Fatal(err)
		}
		reconcile()
		assertPolicy(want)
	}

	// changes and deletions by users are reverted.
	hook := &admissionregistrationv1.ValidatingWebhookConfiguration{}
	if err := r.Get(ctx, key, hook); err != nil {
		t.Fatal(err)
	}
	want := *hook.Webhooks[0].FailurePolicy
	hook.Webhooks = nil
	if err := r.Update(ctx, hook); err != nil {
		t.Fatal(err)
	}
	reconcile()
	if err := r.Delete(ctx, assertPolicy(want)); err != nil {
		t.Fatal(err)
	}
	reconcile()
	assertPolicy(want)

	if err := r.seedClient.Delete(ctx, servingCert); err != nil {
		t.Fatal(err)
	}
	reconcile()
	assertNotFound(t, r.Client, key, &admissionregistrationv1.ValidatingWebhookConfiguration{})
	reconcile()
}

// A registration with the failure policy Fail must go away even if the rest of the loop cannot make progress.
func TestKubeLBWebhookIsRemovedBeforeOtherSteps(t *testing.T) {
	ctx := context.Background()
	const namespace = "cluster-test"

	ca, err := triple.NewCA("root-ca")
	if err != nil {
		t.Fatal(err)
	}
	caKey, err := keyutil.MarshalPrivateKeyToPEM(ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	cluster := &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Spec: kubermaticv1.ClusterSpec{ClusterNetwork: kubermaticv1.ClusterNetworkingConfig{
			Services: kubermaticv1.NetworkRanges{CIDRBlocks: []string{"10.240.16.0/20"}},
		}},
		Status: kubermaticv1.ClusterStatus{NamespaceName: namespace},
	}
	caSecret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: resources.CASecretName, Namespace: namespace},
		Data:       map[string][]byte{resources.CACertSecretKey: triple.EncodeCertPEM(ca.Cert), resources.CAKeySecretKey: caKey},
	}
	hook := &admissionregistrationv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: "kubermatic-kubelb-ccm"}}

	errStep := errors.New("APIServices are not available")
	r := &reconciler{
		// APIServices are the first objects that the loop reconciles after the registration.
		Client: fake.NewClientBuilder().WithObjects(hook).WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, client ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
				if _, ok := obj.(*apiregistrationv1.APIService); ok {
					return errStep
				}
				return client.Get(ctx, key, obj, opts...)
			},
		}).Build(),
		seedClient:            fake.NewClientBuilder().WithObjects(cluster, caSecret).Build(),
		namespace:             namespace,
		isKonnectivityEnabled: true,
	}

	if err := r.reconcile(ctx); !errors.Is(err, errStep) {
		t.Fatalf("reconcile error = %v, want %v", err, errStep)
	}
	assertNotFound(t, r.Client, ctrlruntimeclient.ObjectKeyFromObject(hook), &admissionregistrationv1.ValidatingWebhookConfiguration{})
}
