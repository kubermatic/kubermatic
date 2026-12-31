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

// Package kubeconfigusers contains the user cluster resources backing the admin and viewer
// kubeconfigs that users can download. Each kubeconfig is backed by a ServiceAccount token, which is
// requested using the TokenRequest API and stored only in the kubeconfig Secret on the seed.
//
// To revoke a kubeconfig, delete its ServiceAccount. The ServiceAccount is then recreated with a new
// UID and a new token is issued automatically. Deleting only the kubeconfig Secret on the seed issues
// a new token as well, but does not revoke the old one.
package kubeconfigusers

import (
	userclusterrbac "k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager/rbac"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/reconciler/pkg/reconciling"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const clusterAdminClusterRoleName = "cluster-admin"

// ServiceAccountReconcilers returns the ServiceAccounts for the admin and viewer kubeconfigs.
// They must be reconciled in the kube-system namespace.
func ServiceAccountReconcilers() []reconciling.NamedServiceAccountReconcilerFactory {
	return []reconciling.NamedServiceAccountReconcilerFactory{
		serviceAccountReconciler(resources.AdminKubeconfigServiceAccountName),
		serviceAccountReconciler(resources.ViewerKubeconfigServiceAccountName),
	}
}

func serviceAccountReconciler(name string) reconciling.NamedServiceAccountReconcilerFactory {
	return func() (string, reconciling.ServiceAccountReconciler) {
		return name, func(sa *corev1.ServiceAccount) (*corev1.ServiceAccount, error) {
			return sa, nil
		}
	}
}

// ClusterRoleBindingReconcilers returns the ClusterRoleBindings granting cluster-admin to the admin
// ServiceAccount and the KKP viewer ClusterRole to the viewer ServiceAccount.
func ClusterRoleBindingReconcilers() []reconciling.NamedClusterRoleBindingReconcilerFactory {
	return []reconciling.NamedClusterRoleBindingReconcilerFactory{
		clusterRoleBindingReconciler(resources.AdminKubeconfigClusterRoleBindingName, clusterAdminClusterRoleName, resources.AdminKubeconfigServiceAccountName),
		clusterRoleBindingReconciler(resources.ViewerKubeconfigClusterRoleBindingName, userclusterrbac.ResourceViewerName, resources.ViewerKubeconfigServiceAccountName),
	}
}

func clusterRoleBindingReconciler(name, clusterRole, serviceAccount string) reconciling.NamedClusterRoleBindingReconcilerFactory {
	return func() (string, reconciling.ClusterRoleBindingReconciler) {
		return name, func(crb *rbacv1.ClusterRoleBinding) (*rbacv1.ClusterRoleBinding, error) {
			crb.RoleRef = rbacv1.RoleRef{
				Name:     clusterRole,
				Kind:     "ClusterRole",
				APIGroup: rbacv1.GroupName,
			}
			crb.Subjects = []rbacv1.Subject{
				{
					Kind:      rbacv1.ServiceAccountKind,
					Name:      serviceAccount,
					Namespace: metav1.NamespaceSystem,
				},
			}
			return crb, nil
		}
	}
}
