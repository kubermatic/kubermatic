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
// kubeconfigs that users can download. Each kubeconfig is backed by a ServiceAccount token.
//
// To revoke a kubeconfig, delete its ServiceAccount. The ServiceAccount is then recreated with a new
// UID and a new token is issued automatically. Deleting only the token Secret does not revoke the
// kubeconfig: the token is derived from the names and the ServiceAccount UID, so the recreated Secret
// contains the identical token.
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

// TokenSecretReconcilers returns the ServiceAccount token Secrets for the admin and viewer kubeconfigs.
// They must be reconciled in the kube-system namespace. The token itself is filled in by the
// token controller of the kube-controller-manager.
func TokenSecretReconcilers() []reconciling.NamedSecretReconcilerFactory {
	return []reconciling.NamedSecretReconcilerFactory{
		tokenSecretReconciler(resources.AdminKubeconfigTokenSecretName, resources.AdminKubeconfigServiceAccountName),
		tokenSecretReconciler(resources.ViewerKubeconfigTokenSecretName, resources.ViewerKubeconfigServiceAccountName),
	}
}

func tokenSecretReconciler(name, serviceAccount string) reconciling.NamedSecretReconcilerFactory {
	return func() (string, reconciling.SecretReconciler) {
		return name, func(s *corev1.Secret) (*corev1.Secret, error) {
			// The type is immutable, so only set it when creating the Secret.
			if s.Type == "" {
				s.Type = corev1.SecretTypeServiceAccountToken
			}

			if s.Annotations == nil {
				s.Annotations = map[string]string{}
			}
			s.Annotations[corev1.ServiceAccountNameKey] = serviceAccount

			// Data is managed by the token controller and must not be touched.
			return s, nil
		}
	}
}
