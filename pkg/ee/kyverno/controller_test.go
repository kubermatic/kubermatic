//go:build ee

/*
                  Kubermatic Enterprise Read-Only License
                         Version 1.0 ("KERO-1.0”)
                     Copyright © 2026 Kubermatic GmbH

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

package kyverno

import (
	"context"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/ee/kyverno/resources/seed-cluster/common"
	kubermaticlog "k8c.io/kubermatic/v2/pkg/log"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/util/keyutil"
)

func TestDeploymentsRestartWhenKubeconfigChanges(t *testing.T) {
	const namespace = "cluster-test"
	ctx := context.Background()

	ca, err := triple.NewCA("test-ca")
	if err != nil {
		t.Fatal(err)
	}
	caKey, err := keyutil.MarshalPrivateKeyToPEM(ca.Key)
	if err != nil {
		t.Fatal(err)
	}

	cluster := &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test"},
		Status: kubermaticv1.ClusterStatus{
			NamespaceName: namespace,
			Address:       kubermaticv1.ClusterAddress{InternalName: "apiserver-external." + namespace + ".svc.cluster.local."},
		},
	}
	client := fake.NewClientBuilder().WithScheme(fake.NewScheme()).WithObjects(
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: resources.CASecretName, Namespace: namespace},
			Data: map[string][]byte{
				resources.CACertSecretKey: triple.EncodeCertPEM(ca.Cert),
				resources.CAKeySecretKey:  caKey,
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: resources.InternalUserClusterAdminKubeconfigSecretName, Namespace: namespace},
			Data:       map[string][]byte{resources.KubeconfigSecretKey: []byte("old")},
		},
	).Build()
	r := &reconciler{Client: client, log: kubermaticlog.Logger}

	deployments := map[string]string{
		common.KyvernoAdmissionControllerDeploymentName:  common.KyvernoAdmissionControllerKubeconfigSecretName,
		common.KyvernoBackgroundControllerDeploymentName: common.KyvernoBackgroundControllerKubeconfigSecretName,
		common.KyvernoCleanupControllerDeploymentName:    resources.InternalUserClusterAdminKubeconfigSecretName,
		common.KyvernoReportsControllerDeploymentName:    resources.InternalUserClusterAdminKubeconfigSecretName,
	}
	reconcileTemplates := func() map[string]corev1.PodTemplateSpec {
		t.Helper()
		if err := r.ensureSeedClusterNamespaceResources(ctx, cluster); err != nil {
			t.Fatal(err)
		}
		templates := map[string]corev1.PodTemplateSpec{}
		for name := range deployments {
			deployment := &appsv1.Deployment{}
			if err := client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, deployment); err != nil {
				t.Fatal(err)
			}
			templates[name] = deployment.Spec.Template
		}
		return templates
	}

	initial := reconcileTemplates()
	unchanged := reconcileTemplates()
	for name := range deployments {
		if !equality.Semantic.DeepEqual(initial[name], unchanged[name]) {
			t.Errorf("%s restarts although no kubeconfig changed", name)
		}
	}

	for _, secretName := range deployments {
		secret := &corev1.Secret{}
		if err := client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: secretName}, secret); err != nil {
			t.Fatal(err)
		}
		// an unreadable kubeconfig is regenerated the same way as an expiring one
		secret.Data[resources.KubeconfigSecretKey] = append(secret.Data[resources.KubeconfigSecretKey], []byte("\ninvalid")...)
		if err := client.Update(ctx, secret); err != nil {
			t.Fatal(err)
		}
	}

	renewed := reconcileTemplates()
	for name := range deployments {
		if equality.Semantic.DeepEqual(unchanged[name], renewed[name]) {
			t.Errorf("%s does not restart after its kubeconfig changed", name)
		}
	}
}
