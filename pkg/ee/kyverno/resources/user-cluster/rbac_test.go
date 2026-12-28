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

package userclusterresources

import (
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	admissioncontroller "k8c.io/kubermatic/v2/pkg/ee/kyverno/resources/seed-cluster/admission-controller"
	backgroundcontroller "k8c.io/kubermatic/v2/pkg/ee/kyverno/resources/seed-cluster/background-controller"
	commonseedresources "k8c.io/kubermatic/v2/pkg/ee/kyverno/resources/seed-cluster/common"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apiserver/pkg/authentication/serviceaccount"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func TestClusterRoleBindingAndCleanup(t *testing.T) {
	const namespace = "cluster-test"
	cluster := &kubermaticv1.Cluster{Status: kubermaticv1.ClusterStatus{NamespaceName: namespace}}

	name, reconciler := ClusterRoleBindingReconciler(cluster)()
	crb, err := reconciler(&rbacv1.ClusterRoleBinding{})
	if err != nil {
		t.Fatal(err)
	}
	if name != commonseedresources.KyvernoControllersClusterRoleBindingName {
		t.Fatalf("unexpected binding name %q", name)
	}
	if crb.RoleRef.Kind != "ClusterRole" || crb.RoleRef.Name != "cluster-admin" {
		t.Fatalf("unexpected roleRef %+v", crb.RoleRef)
	}

	// the subjects must match the user names that the controller kubeconfigs and Kyverno flags use
	subjects := map[string]bool{}
	for _, s := range crb.Subjects {
		subjects[serviceaccount.MakeUsername(s.Namespace, s.Name)] = true
	}
	for _, sa := range []string{
		commonseedresources.KyvernoAdmissionControllerServiceAccountName,
		commonseedresources.KyvernoBackgroundControllerServiceAccountName,
		commonseedresources.KyvernoCleanupControllerServiceAccountName,
	} {
		if user := serviceaccount.MakeUsername(namespace, sa); !subjects[user] {
			t.Errorf("binding has no subject for %s", user)
		}
	}

	resources := ResourcesForDeletion(cluster)
	bindingIndex := -1
	for i, o := range resources {
		if _, ok := o.(*rbacv1.ClusterRoleBinding); ok && o.GetName() == commonseedresources.KyvernoControllersClusterRoleBindingName {
			bindingIndex = i
		}
	}
	if bindingIndex < 0 || bindingIndex >= len(resources)-1 {
		t.Fatalf("binding must be deleted before the namespace, got index %d of %d", bindingIndex, len(resources))
	}

	hasSecret := func(list []ctrlruntimeclient.Object, secretName string) bool {
		for _, o := range list {
			if _, ok := o.(*corev1.Secret); ok && o.GetName() == secretName && o.GetNamespace() == namespace {
				return true
			}
		}
		return false
	}
	if !hasSecret(admissioncontroller.ResourcesForDeletion(cluster), commonseedresources.KyvernoAdmissionControllerKubeconfigSecretName) {
		t.Error("admission controller kubeconfig Secret is not deleted")
	}
	if !hasSecret(backgroundcontroller.ResourcesForDeletion(cluster), commonseedresources.KyvernoBackgroundControllerKubeconfigSecretName) {
		t.Error("background controller kubeconfig Secret is not deleted")
	}
}
