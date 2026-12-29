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

package rbaccontroller

import (
	"slices"
	"testing"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestRoleWithMissingLocation(t *testing.T) {
	cbsl := &kubermaticv1.ClusterBackupStorageLocation{ObjectMeta: metav1.ObjectMeta{Name: "loc", Namespace: kkpNamespace}}
	cbsl.Spec.Credential = &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "creds"}}

	testcases := []struct {
		name       string
		cbslExists bool
		oldNames   []string
		expected   []string
	}{
		{"location exists", true, []string{"old-loc", "old-creds"}, []string{"loc", "creds"}},
		{"location never existed", false, nil, []string{"loc"}},
		{"location is gone", false, []string{"loc", "creds"}, []string{"loc", "creds"}},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &kubermaticv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "test"}}
			cluster.Status.NamespaceName = "cluster-test"
			cluster.Spec.BackupConfig = &kubermaticv1.BackupConfig{BackupStorageLocation: &corev1.LocalObjectReference{Name: "loc"}}

			role := &rbacv1.Role{ObjectMeta: metav1.ObjectMeta{Name: roleName(cluster), Namespace: kkpNamespace}}
			for _, name := range tc.oldNames {
				role.Rules = append(role.Rules, rbacv1.PolicyRule{ResourceNames: []string{name}})
			}

			builder := fake.NewClientBuilder().WithObjects(cluster, role)
			if tc.cbslExists {
				builder.WithObjects(cbsl)
			}
			r := &reconciler{seedClient: builder.Build(), log: zap.NewNop().Sugar()}

			_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: types.NamespacedName{Name: cluster.Name}})
			if (err == nil) != tc.cbslExists {
				t.Errorf("Expected an error only if the location is missing, got: %v", err)
			}

			if err := r.seedClient.Get(t.Context(), types.NamespacedName{Name: role.Name, Namespace: role.Namespace}, role); err != nil {
				t.Fatalf("Failed to get Role: %v", err)
			}
			names := []string{}
			for _, rule := range role.Rules {
				names = append(names, rule.ResourceNames...)
			}
			if !slices.Equal(names, tc.expected) {
				t.Errorf("Expected access to %v, got %v", tc.expected, names)
			}
		})
	}
}
