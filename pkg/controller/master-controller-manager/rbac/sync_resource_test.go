/*
Copyright 2020 The Kubermatic Kubernetes Platform contributors.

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

package rbac

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"github.com/go-test/deep"
	"github.com/stretchr/testify/assert"
	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/master-controller-manager/rbac/test"
	"k8c.io/kubermatic/v2/pkg/test/diff"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestSyncProjectResourcesClusterWide(t *testing.T) {
	tests := []struct {
		name                        string
		dependantToSync             ctrlruntimeclient.Object
		expectedClusterRoles        []*rbacv1.ClusterRole
		existingClusterRoles        []*rbacv1.ClusterRole
		expectedClusterRoleBindings []*rbacv1.ClusterRoleBinding
		existingClusterRoleBindings []*rbacv1.ClusterRoleBinding
		expectedActions             []string
		expectError                 bool
	}{
		// scenario 1
		{
			name:            "scenario 1: a proper set of RBAC Role/Binding is generated for a cluster",
			expectedActions: []string{"create", "create", "create", "create", "create", "create", "get", "create", "get", "create", "get", "create", "get", "create", "get", "create", "get", "create", "create", "get", "create", "get", "create", "get", "create", "get", "create"},

			dependantToSync: &kubermaticv1.Cluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Cluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "abcd",
					UID:  types.UID("abcdID"),
					Labels: map[string]string{
						kubermaticv1.ProjectIDLabelKey: "thunderball",
					},
				},
				Spec: kubermaticv1.ClusterSpec{},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "cluster-abcd",
				},
			},

			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:cluster-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.ClusterResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:cluster-abcd:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.ClusterResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:cluster-abcd:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.ClusterResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:configmap-cluster-abcd-ca-bundle:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{""},
							Resources:     []string{"configmaps"},
							ResourceNames: []string{"cluster-abcd-ca-bundle"},
							Verbs:         []string{"get"},
						},
					},
				},
			},

			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:cluster-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:cluster-abcd:owners-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:cluster-abcd:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:cluster-abcd:editors-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:cluster-abcd:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:cluster-abcd:viewers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:cluster-abcd:etcd-launcher",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							Namespace: "cluster-abcd",
							Kind:      "ServiceAccount",
							Name:      "etcd-launcher",
						},
						{
							Namespace: "kube-system",
							Kind:      "ServiceAccount",
							Name:      "etcd-launcher-abcd",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:cluster-abcd:viewers-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:configmap-cluster-abcd-ca-bundle:etcd-launcher",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ClusterKindName,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							Namespace: "cluster-abcd",
							Kind:      "ServiceAccount",
							Name:      "etcd-launcher",
						},
						{
							Namespace: "kube-system",
							Kind:      "ServiceAccount",
							Name:      "etcd-launcher-abcd",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:configmap-cluster-abcd-ca-bundle:viewers-thunderball",
					},
				},
			},
		},

		// scenario 2
		{
			name:            "scenario 2: a proper set of RBAC Role/Binding is generated for an ssh key",
			expectedActions: []string{"create", "create", "create", "create", "create", "create"},

			dependantToSync: &kubermaticv1.UserSSHKey{
				TypeMeta: metav1.TypeMeta{
					Kind:       "UserSSHKey",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "abcd",
					UID:  types.UID("abcdID"),
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: kubermaticv1.SchemeGroupVersion.String(),
							Kind:       kubermaticv1.ProjectKindName,
							Name:       "thunderball",
							UID:        "thunderballID",
						},
					},
				},
				Spec: kubermaticv1.SSHKeySpec{},
			},

			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:usersshkey-abcd:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.SSHKeyKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.SSHKeyResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:usersshkey-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.SSHKeyKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.SSHKeyResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:usersshkey-abcd:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.SSHKeyKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.SSHKeyResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:usersshkey-abcd:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.SSHKeyKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.SSHKeyResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get"},
						},
					},
				},
			},

			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:usersshkey-abcd:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.SSHKeyKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:usersshkey-abcd:projectmanagers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:usersshkey-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.SSHKeyKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:usersshkey-abcd:owners-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:usersshkey-abcd:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.SSHKeyKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:usersshkey-abcd:editors-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:usersshkey-abcd:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.SSHKeyKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:usersshkey-abcd:viewers-thunderball",
					},
				},
			},
		},

		// scenario 3
		{
			name:            "scenario 3: a proper set of RBAC Role/Binding is generated for a userprojectbinding resource",
			expectedActions: []string{"create", "create"},

			dependantToSync: &kubermaticv1.UserProjectBinding{
				TypeMeta: metav1.TypeMeta{
					Kind:       "UserProjectBinding",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "abcd",
					UID:  types.UID("abcdID"),
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: kubermaticv1.SchemeGroupVersion.String(),
							Kind:       kubermaticv1.ProjectKindName,
							Name:       "thunderball",
							UID:        "thunderballID",
						},
					},
					ResourceVersion: "1",
				},
				Spec: kubermaticv1.UserProjectBindingSpec{
					UserEmail: "bob@acme.com",
					ProjectID: "thunderball",
					Group:     "owners-thunderball",
				},
			},

			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:userprojectbinding-abcd:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.UserProjectBindingKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.UserProjectBindingResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:userprojectbinding-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.UserProjectBindingKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.UserProjectBindingResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},
			},

			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:userprojectbinding-abcd:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.UserProjectBindingKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:userprojectbinding-abcd:projectmanagers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:userprojectbinding-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.UserProjectBindingKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:userprojectbinding-abcd:owners-thunderball",
					},
				},
			},
		},

		// scenario 4
		{
			name:        "scenario 4 an error is returned when syncing a cluster that doesn't belong to a project",
			expectError: true,
			dependantToSync: &kubermaticv1.Cluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Cluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "abcd",
					UID:  types.UID("abcdID"),
				},
				Spec: kubermaticv1.ClusterSpec{},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "cluster-abcd",
				},
			},
		},

		// scenario 5
		{
			name:            "scenario 5: a proper set of RBAC Role/Binding is generated for an external cluster",
			expectedActions: []string{"create", "create", "create", "create", "create", "create"},

			dependantToSync: &kubermaticv1.ExternalCluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "ExternalCluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "abcd",
					UID:  types.UID("abcdID"),
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: kubermaticv1.SchemeGroupVersion.String(),
							Kind:       kubermaticv1.ProjectKindName,
							Name:       "thunderball",
							UID:        "thunderballID",
						},
					},
				},
				Spec: kubermaticv1.ExternalClusterSpec{},
			},

			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:externalcluster-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ExternalClusterKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.ExternalClusterResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:externalcluster-abcd:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ExternalClusterKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.ExternalClusterResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:externalcluster-abcd:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ExternalClusterKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.ExternalClusterResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get"},
						},
					},
				},
			},

			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:externalcluster-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ExternalClusterKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:externalcluster-abcd:owners-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:externalcluster-abcd:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ExternalClusterKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:externalcluster-abcd:editors-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:externalcluster-abcd:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ExternalClusterKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:externalcluster-abcd:viewers-thunderball",
					},
				},
			},
		},

		// scenario 6
		{
			name:            "scenario 6: a proper set of RBAC Role/Binding is generated for a groupprojectbinding resource",
			expectedActions: []string{"create", "create"},

			dependantToSync: &kubermaticv1.GroupProjectBinding{
				TypeMeta: metav1.TypeMeta{
					Kind:       "GroupProjectBinding",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "abcd",
					UID:  types.UID("abcdID"),
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: kubermaticv1.SchemeGroupVersion.String(),
							Kind:       kubermaticv1.ProjectKindName,
							Name:       "thunderball",
							UID:        "thunderballID",
						},
					},
					ResourceVersion: "1",
				},
				Spec: kubermaticv1.GroupProjectBindingSpec{
					Role:      "owners",
					ProjectID: "thunderball",
					Group:     "owners-thunderball",
				},
			},

			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:groupprojectbinding-abcd:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.GroupProjectBindingKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.GroupProjectBindingResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:groupprojectbinding-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.GroupProjectBindingKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.GroupProjectBindingResourceName},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},
			},

			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:groupprojectbinding-abcd:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.GroupProjectBindingKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:groupprojectbinding-abcd:projectmanagers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:groupprojectbinding-abcd:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.GroupProjectBindingKind,
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:groupprojectbinding-abcd:owners-thunderball",
					},
				},
			},
		},

		// scenario 7
		{
			name:            "scenario 7: a proper set of RBAC ClusterRole/Binding is generated for a resource quota",
			expectedActions: []string{"get"},

			dependantToSync: &kubermaticv1.ResourceQuota{
				TypeMeta: metav1.TypeMeta{
					Kind:       "ResourceQuota",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name: "project-thunderball",
					UID:  types.UID("abcdID"),
					OwnerReferences: []metav1.OwnerReference{
						{
							APIVersion: kubermaticv1.SchemeGroupVersion.String(),
							Kind:       kubermaticv1.ProjectKindName,
							Name:       "thunderball",
							UID:        "thunderballID",
						},
					},
				},
				Spec: kubermaticv1.ResourceQuotaSpec{
					Subject: kubermaticv1.Subject{
						Name: "thunderball",
						Kind: "project",
					},
				},
			},

			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:resourcequota-project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ResourceQuotaKindName,
								Name:       "project-thunderball",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"resourcequotas"},
							ResourceNames: []string{"project-thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:resourcequota-project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ResourceQuotaKindName,
								Name:       "project-thunderball",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"resourcequotas"},
							ResourceNames: []string{"project-thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:resourcequota-project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ResourceQuotaKindName,
								Name:       "project-thunderball",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"resourcequotas"},
							ResourceNames: []string{"project-thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:resourcequota-project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ResourceQuotaKindName,
								Name:       "project-thunderball",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"resourcequotas"},
							ResourceNames: []string{"project-thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},
			},

			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:resourcequota-project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ResourceQuotaKindName,
								Name:       "project-thunderball",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:resourcequota-project-thunderball:owners-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:resourcequota-project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ResourceQuotaKindName,
								Name:       "project-thunderball",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:resourcequota-project-thunderball:editors-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:resourcequota-project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ResourceQuotaKindName,
								Name:       "project-thunderball",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:resourcequota-project-thunderball:viewers-thunderball",
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:resourcequota-project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ResourceQuotaKindName,
								Name:       "project-thunderball",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:resourcequota-project-thunderball:projectmanagers-thunderball",
					},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// setup the test scenario
			ctx := context.Background()

			objs := []ctrlruntimeclient.Object{test.dependantToSync}
			for _, existingClusterRole := range test.existingClusterRoles {
				objs = append(objs, existingClusterRole)
			}

			for _, existingClusterRoleBinding := range test.existingClusterRoleBindings {
				objs = append(objs, existingClusterRoleBinding)
			}

			fakeMasterClusterClient := fake.NewClientBuilder().WithObjects(objs...).Build()

			// act
			target := resourcesController{
				client:     fakeMasterClusterClient,
				restMapper: getFakeRestMapper(t),
				objectType: test.dependantToSync.DeepCopyObject().(ctrlruntimeclient.Object),
				log:        zap.NewNop().Sugar(),
			}
			objmeta, err := meta.Accessor(test.dependantToSync)
			assert.NoError(t, err)
			_, err = target.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: objmeta.GetNamespace(),
				Name:      objmeta.GetName(),
			}})

			// validate
			if err != nil && !test.expectError {
				t.Fatal(err)
			}
			if test.expectError && err == nil {
				t.Fatal("expected an error but got nothing")
			}
			if test.expectError {
				return
			}

			{
				var clusterRoleBindings rbacv1.ClusterRoleBindingList
				err = fakeMasterClusterClient.List(context.Background(), &clusterRoleBindings)
				assert.NoError(t, err)

				assert.Len(t, clusterRoleBindings.Items, len(test.expectedClusterRoleBindings),
					"cluster contains an different number of ClusterRoleBindings than expected (%d != %d)", len(clusterRoleBindings.Items), len(test.expectedClusterRoleBindings))

			expectedClusterRoleBindingsLoop:
				for _, expectedClusterRoleBinding := range test.expectedClusterRoleBindings {
					// double-iterating over both slices might not be the most efficient way
					// but it spares the trouble of converting pointers to values
					// and then sorting everything for the comparison
					for _, existingClusterRoleBinding := range clusterRoleBindings.Items {
						if existingClusterRoleBinding.Name != expectedClusterRoleBinding.Name {
							continue
						}
						if d := diff.ObjectDiff(*expectedClusterRoleBinding, existingClusterRoleBinding); d != "" {
							t.Errorf("Got unexpected result for %s clusterrolebinding:\n%v", expectedClusterRoleBinding.Name, d)
						}
						continue expectedClusterRoleBindingsLoop
					}
					t.Fatalf("expected ClusterRoleBinding %q not found in cluster", expectedClusterRoleBinding.Name)
				}
			}

			{
				var clusterRoles rbacv1.ClusterRoleList
				err = fakeMasterClusterClient.List(context.Background(), &clusterRoles)
				assert.NoError(t, err)

				assert.Len(t, clusterRoles.Items, len(test.expectedClusterRoles),
					"cluster contains an different number of ClusterRoles than expected (%d != %d)", len(clusterRoles.Items), len(test.expectedClusterRoles))

			expectedClusterRolesLoop:
				for _, expectedClusterRole := range test.expectedClusterRoles {
					// double-iterating over both slices might not be the most efficient way
					// but it spares the trouble of converting pointers to values
					// and then sorting everything for the comparison.
					for _, existingClusterRole := range clusterRoles.Items {
						if existingClusterRole.Name != expectedClusterRole.Name {
							continue
						}
						if d := diff.ObjectDiff(*expectedClusterRole, existingClusterRole); d != "" {
							t.Errorf("Got unexpected result for %s clusterrolebinding:\n%v", expectedClusterRole.Name, d)
						}
						continue expectedClusterRolesLoop
					}
					t.Fatalf("expected ClusterRole %q not found in cluster", expectedClusterRole.Name)
				}
			}
		})
	}
}

func TestSyncProjectResourcesNamespaced(t *testing.T) {
	tests := []struct {
		name                 string
		dependantToSync      ctrlruntimeclient.Object
		expectedRoles        []*rbacv1.Role
		existingRoles        []*rbacv1.Role
		expectedRoleBindings []*rbacv1.RoleBinding
		existingRoleBindings []*rbacv1.RoleBinding
		expectedActions      []string
		expectError          bool
	}{
		// scenario 1
		{
			name:            "scenario 1: a proper set of RBAC Role/Binding is generated for secrets in kubermatic namespace",
			expectedActions: []string{"create", "create"},

			dependantToSync: &corev1.Secret{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Secret",
					APIVersion: "v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:      "abcd",
					Namespace: "kubermatic",
					UID:       types.UID("abcdID"),
					Labels: map[string]string{
						kubermaticv1.ProjectIDLabelKey: "thunderball",
					},
				},
				Type: "Opaque",
				Data: map[string][]byte{
					"token": {0xFF, 0xFF},
				},
			},

			expectedRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-abcd:owners-thunderball",
						Namespace: "kubermatic",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: corev1.SchemeGroupVersion.String(),
								Kind:       "Secret",
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{corev1.SchemeGroupVersion.Group},
							Resources:     []string{"secrets"},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-abcd:projectmanagers-thunderball",
						Namespace: "kubermatic",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: corev1.SchemeGroupVersion.String(),
								Kind:       "Secret",
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{corev1.SchemeGroupVersion.Group},
							Resources:     []string{"secrets"},
							ResourceNames: []string{"abcd"},
							Verbs:         []string{"get", "update", "delete"},
						},
					},
				},
			},

			expectedRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-abcd:projectmanagers-thunderball",
						Namespace: "kubermatic",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: corev1.SchemeGroupVersion.String(),
								Kind:       "Secret",
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:secret-abcd:projectmanagers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-abcd:owners-thunderball",
						Namespace: "kubermatic",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: corev1.SchemeGroupVersion.String(),
								Kind:       "Secret",
								Name:       "abcd",
								UID:        "abcdID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:secret-abcd:owners-thunderball",
					},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// setup the test scenario
			ctx := context.Background()

			objs := []ctrlruntimeclient.Object{test.dependantToSync}
			for _, existingRole := range test.existingRoles {
				objs = append(objs, existingRole)
			}

			for _, existingRoleBinding := range test.existingRoleBindings {
				objs = append(objs, existingRoleBinding)
			}

			fakeMasterClusterClient := fake.NewClientBuilder().WithObjects(objs...).Build()
			// act
			target := resourcesController{
				client:     fakeMasterClusterClient,
				restMapper: getFakeRestMapper(t),
				objectType: test.dependantToSync.DeepCopyObject().(ctrlruntimeclient.Object),
				log:        zap.NewNop().Sugar(),
			}
			objmeta, err := meta.Accessor(test.dependantToSync)
			assert.NoError(t, err)
			_, err = target.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: objmeta.GetNamespace(),
				Name:      objmeta.GetName(),
			}})

			// validate
			if !test.expectError {
				assert.NoError(t, err)
			}
			if test.expectError {
				assert.Error(t, err)
				return
			}

			{
				var roles rbacv1.RoleList
				err = fakeMasterClusterClient.List(context.Background(), &roles)
				assert.NoError(t, err)

				assert.Len(t, roles.Items, len(test.expectedRoles),
					"cluster contains an different number of Roles than expected (%d != %d)", len(roles.Items), len(test.expectedRoles))

			expectedRolesLoop:
				for _, expectedRole := range test.expectedRoles {
					// double-iterating over both slices might not be the most efficient way
					// but it spares the trouble of converting pointers to values
					// and then sorting everything for the comparison.

					for _, existingRole := range roles.Items {
						if existingRole.Name != expectedRole.Name {
							continue
						}
						if d := diff.ObjectDiff(*expectedRole, existingRole); d != "" {
							t.Errorf("Got unexpected result for %s role:\n%v", expectedRole.Name, d)
						}
						continue expectedRolesLoop
					}
					t.Fatalf("expected Role %q not found in cluster", expectedRole.Name)
				}
			}

			{
				var roleBindings rbacv1.RoleBindingList
				err = fakeMasterClusterClient.List(context.Background(), &roleBindings)
				assert.NoError(t, err)

				assert.Len(t, roleBindings.Items, len(test.expectedRoleBindings),
					"cluster contains an different number of RoleBindings than expected (%d != %d)", len(roleBindings.Items), len(test.expectedRoleBindings))

			expectedRoleBindingsLoop:
				for _, expectedRoleBinding := range test.expectedRoleBindings {
					// double-iterating over both slices might not be the most efficient way
					// but it spares the trouble of converting pointers to values
					// and then sorting everything for the comparison.

					for _, existingRoleBinding := range roleBindings.Items {
						if existingRoleBinding.Name != expectedRoleBinding.Name {
							continue
						}
						if d := diff.ObjectDiff(*expectedRoleBinding, existingRoleBinding); d != "" {
							t.Errorf("Got unexpected result for %s rolebinding:\n%v", expectedRoleBinding.Name, d)
						}
						continue expectedRoleBindingsLoop
					}
					t.Fatalf("expected RoleBinding %q not found in cluster", expectedRoleBinding.Name)
				}
			}
		})
	}
}

func TestSyncProjectResourcesNamespacedRoleGetError(t *testing.T) {
	getErr := errors.New("transient get error")
	secret := &corev1.Secret{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Secret",
			APIVersion: "v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:      "sa-token-abcd",
			Namespace: "kubermatic",
			UID:       types.UID("abcdID"),
			Labels: map[string]string{
				kubermaticv1.ProjectIDLabelKey: "thunderball",
			},
		},
	}

	client := fake.NewClientBuilder().
		WithObjects(secret).
		WithInterceptorFuncs(interceptor.Funcs{
			Get: func(ctx context.Context, c ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
				if _, ok := obj.(*rbacv1.Role); ok {
					return getErr
				}
				return c.Get(ctx, key, obj, opts...)
			},
		}).
		Build()

	target := resourcesController{
		client:     client,
		restMapper: getFakeRestMapper(t),
		objectType: &corev1.Secret{},
		log:        zap.NewNop().Sugar(),
	}

	_, err := target.Reconcile(context.Background(), reconcile.Request{NamespacedName: types.NamespacedName{
		Namespace: secret.Namespace,
		Name:      secret.Name,
	}})
	if !errors.Is(err, getErr) {
		t.Fatalf("expected reconcile to return the Role get error, got %v", err)
	}
}

func TestEnsureProjectClusterRBACRoleBindingForNamedResource(t *testing.T) {
	tests := []struct {
		name                        string
		projectToSync               *kubermaticv1.Project
		expectedClusterRoleBindings []*rbacv1.ClusterRoleBinding
		existingClusterRoleBindings []*rbacv1.ClusterRoleBinding
		expectedActions             []string
	}{
		// scenario 1
		{
			name:            "scenario 1: desired RBAC Role Bindings for a project resource are created",
			projectToSync:   test.CreateProject("thunderball"),
			expectedActions: []string{"create", "create", "create"},
			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:projectmanagers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:owners-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:editors-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:viewers-thunderball",
					},
				},
			},
		},

		// scenario 2
		{
			name:          "scenario 2: no op when desicred RBAC Role Bindings exist",
			projectToSync: test.CreateProject("thunderball"),
			existingClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:owners-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:editors-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:viewers-thunderball",
					},
				},
			},
			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:projectmanagers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:owners-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:editors-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:viewers-thunderball",
					},
				},
			},
		},

		// scenario 3
		{
			name:            "scenario 3: update when existing binding doesn't match desired ones",
			projectToSync:   test.CreateProject("thunderball"),
			expectedActions: []string{"update", "update", "update"},
			existingClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					TypeMeta: metav1.TypeMeta{
						Kind:       "ClusterRoleBinding",
						APIVersion: "rbac.authorization.k8s.io/v1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:projectmanagers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					TypeMeta: metav1.TypeMeta{
						Kind:       "ClusterRoleBinding",
						APIVersion: "rbac.authorization.k8s.io/v1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:owners-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					TypeMeta: metav1.TypeMeta{
						Kind:       "ClusterRoleBinding",
						APIVersion: "rbac.authorization.k8s.io/v1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "wrong-subject-name",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:editors-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					TypeMeta: metav1.TypeMeta{
						Kind:       "ClusterRoleBinding",
						APIVersion: "rbac.authorization.k8s.io/v1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "wrong-subject-name",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:viewers-thunderball",
					},
				},
			},
			expectedClusterRoleBindings: []*rbacv1.ClusterRoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "projectmanagers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:projectmanagers-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:owners-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "2",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:editors-thunderball",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "2",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-thunderball",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "ClusterRole",
						Name:     "kubermatic:project-thunderball:viewers-thunderball",
					},
				},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// setup the test scenario
			objs := []ctrlruntimeclient.Object{}
			for _, existingClusterRoleBinding := range test.existingClusterRoleBindings {
				objs = append(objs, existingClusterRoleBinding)
			}
			fakeMasterClusterClient := fake.NewClientBuilder().WithObjects(objs...).Build()

			// act
			err := ensureClusterRBACRoleBindingForNamedResource(context.Background(), zap.NewNop().Sugar(), fakeMasterClusterClient, test.projectToSync.Name, kubermaticv1.ProjectResourceName, kubermaticv1.ProjectKindName, test.projectToSync.GetObjectMeta())
			assert.NoError(t, err)

			{
				var clusterRoleBindings rbacv1.ClusterRoleBindingList
				err = fakeMasterClusterClient.List(context.Background(), &clusterRoleBindings)
				assert.NoError(t, err)

				assert.Len(t, clusterRoleBindings.Items, len(test.expectedClusterRoleBindings),
					"cluster contains an different number of ClusterRoleBindings than expected (%d != %d)", len(clusterRoleBindings.Items), len(test.expectedClusterRoleBindings))

			expectedClusterRoleBindingsLoop:
				for _, expectedClusterRoleBinding := range test.expectedClusterRoleBindings {
					// double-iterating over both slices might not be the most efficient way
					// but it spares the trouble of converting pointers to values
					// and then sorting everything for the comparison.

					for _, existingClusterRoleBinding := range clusterRoleBindings.Items {
						if reflect.DeepEqual(*expectedClusterRoleBinding, existingClusterRoleBinding) {
							continue expectedClusterRoleBindingsLoop
						}
					}
					t.Fatalf("expected ClusterRoleBinding %q not found in cluster", expectedClusterRoleBinding.Name)
				}
			}
		})
	}
}

func TestEnsureProjectClusterRBACRoleForNamedResource(t *testing.T) {
	tests := []struct {
		name                 string
		projectToSync        *kubermaticv1.Project
		expectedClusterRoles []*rbacv1.ClusterRole
		existingClusterRoles []*rbacv1.ClusterRole
		expectedActions      []string
	}{
		// scenario 1
		{
			name:            "scenario 1: desired RBAC Roles for a project resource are created",
			projectToSync:   test.CreateProject("thunderball"),
			expectedActions: []string{"create", "create", "create"},
			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},
			},
		},

		// scenario 2
		{
			name:          "scenario 2: no op when desicred RBAC Roles exist",
			projectToSync: test.CreateProject("thunderball"),
			existingClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},
			},
			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},
			},
		},

		// scenario 3
		{
			name:            "scenario 3: update when desired are not the same as expected RBAC Roles",
			projectToSync:   test.CreateProject("thunderball"),
			expectedActions: []string{"update", "update"},
			existingClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					TypeMeta: metav1.TypeMeta{
						Kind:       "ClusterRole",
						APIVersion: "rbac.authorization.k8s.io/v1",
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					TypeMeta: metav1.TypeMeta{
						Kind:       "ClusterRole",
						APIVersion: "rbac.authorization.k8s.io/v1",
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					TypeMeta: metav1.TypeMeta{
						Kind:       "ClusterRole",
						APIVersion: "rbac.authorization.k8s.io/v1",
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					TypeMeta: metav1.TypeMeta{
						Kind:       "ClusterRole",
						APIVersion: "rbac.authorization.k8s.io/v1",
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},
			},
			expectedClusterRoles: []*rbacv1.ClusterRole{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:projectmanagers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "projectmanagers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},

				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:owners-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "owners-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:editors-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "2",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "editors-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get", "update", "patch"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name: "kubermatic:project-thunderball:viewers-thunderball",
						OwnerReferences: []metav1.OwnerReference{
							{
								APIVersion: kubermaticv1.SchemeGroupVersion.String(),
								Kind:       kubermaticv1.ProjectKindName,
								Name:       "thunderball",
								UID:        "thunderballID", // set manually
							},
						},
						ResourceVersion: "1",
						Labels: map[string]string{
							kubermaticv1.AuthZRoleLabel: "viewers-thunderball",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{"projects"},
							ResourceNames: []string{"thunderball"},
							Verbs:         []string{"get"},
						},
					},
				},
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// setup the test scenario
			objs := []ctrlruntimeclient.Object{}
			for _, existingClusterRole := range test.existingClusterRoles {
				objs = append(objs, existingClusterRole)
			}
			fakeMasterClusterClient := fake.NewClientBuilder().WithObjects(objs...).Build()

			// act
			err := ensureClusterRBACRoleForNamedResource(context.Background(), zap.NewNop().Sugar(), fakeMasterClusterClient, test.projectToSync.Name, kubermaticv1.ProjectResourceName, kubermaticv1.ProjectKindName, test.projectToSync.GetObjectMeta())
			assert.NoError(t, err)

			{
				var clusterRoles rbacv1.ClusterRoleList
				err = fakeMasterClusterClient.List(context.Background(), &clusterRoles)
				assert.NoError(t, err)

				assert.Len(t, clusterRoles.Items, len(test.expectedClusterRoles),
					"cluster contains an different number of ClusterRole than expected (%d != %d)", len(clusterRoles.Items), len(test.expectedClusterRoles))

			expectedClusterRolesLoop:
				for _, expectedClusterRole := range test.expectedClusterRoles {
					// double-iterating over both slices might not be the most efficient way
					// but it spares the trouble of converting pointers to values
					// and then sorting everything for the comparison.
					expectedClusterRole.ResourceVersion = ""

					for _, existingClusterRole := range clusterRoles.Items {
						existingClusterRole.ResourceVersion = ""
						if reflect.DeepEqual(*expectedClusterRole, existingClusterRole) {
							continue expectedClusterRolesLoop
						}
					}
					t.Fatalf("expected ClusterRole %q not found in cluster", expectedClusterRole.Name)
				}
			}
		})
	}
}

func TestSyncClusterConstraintsRBAC(t *testing.T) {
	tests := []struct {
		name                 string
		dependantToSync      ctrlruntimeclient.Object
		expectedRoles        []*rbacv1.Role
		existingRoles        []*rbacv1.Role
		expectedRoleBindings []*rbacv1.RoleBinding
		existingRoleBindings []*rbacv1.RoleBinding
		expectError          bool
	}{
		// scenario 1
		{
			name: "scenario 1: a proper set of RBAC Role/Binding is generated for constraints",

			dependantToSync: &kubermaticv1.Cluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Cluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:   "clusterid",
					Labels: map[string]string{"project-id": "my-first-project"},
				},
				Spec: kubermaticv1.ClusterSpec{
					MLA: &kubermaticv1.MLASettings{
						MonitoringEnabled: true,
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "cluster-clusterid",
				},
			},

			expectedRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:owners",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "owners-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.ConstraintResourceName},
							Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:editors",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "editors-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.ConstraintResourceName},
							Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:viewers",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "viewers-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.ConstraintResourceName},
							Verbs:     []string{"get", "list"},
						},
					},
				},
			},

			expectedRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:constraint:owners",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:editors",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:constraint:editors",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:viewers",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:constraint:viewers",
					},
				},
			},
		},
		// scenario 2
		{
			name: "scenario 2: a misconfigured set of RBAC Role/Binding is updated for constraints",

			dependantToSync: &kubermaticv1.Cluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Cluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:   "clusterid",
					Labels: map[string]string{"project-id": "my-first-project"},
				},
				Spec: kubermaticv1.ClusterSpec{
					MLA: &kubermaticv1.MLASettings{
						MonitoringEnabled: true,
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "cluster-clusterid",
				},
			},

			expectedRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:owners",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "owners-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.ConstraintResourceName},
							Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
						},
					},
				},
			},

			existingRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:owners",
						Namespace: "cluster-clusterid",
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.ConstraintResourceName},
							Verbs:     []string{"get", "update", "delete"},
						},
					},
				},
			},

			expectedRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:constraint:owners",
					},
				},
			},
			existingRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:constraint:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:constraint:owners",
					},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// setup the test scenario
			ctx := context.Background()

			objs := []ctrlruntimeclient.Object{test.dependantToSync}
			for _, existingRole := range test.existingRoles {
				objs = append(objs, existingRole)
			}

			for _, existingRoleBinding := range test.existingRoleBindings {
				objs = append(objs, existingRoleBinding)
			}

			fakeMasterClusterClient := fake.NewClientBuilder().WithObjects(objs...).Build()
			// act
			target := resourcesController{
				client:     fakeMasterClusterClient,
				restMapper: getFakeRestMapper(t),
				objectType: test.dependantToSync.DeepCopyObject().(ctrlruntimeclient.Object),
				log:        zap.NewNop().Sugar(),
			}
			objmeta, err := meta.Accessor(test.dependantToSync)
			assert.NoError(t, err)
			_, err = target.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: objmeta.GetNamespace(),
				Name:      objmeta.GetName(),
			}})

			// validate
			if !test.expectError {
				assert.NoError(t, err)
			}
			if test.expectError {
				assert.Error(t, err)
				return
			}

			var roles rbacv1.RoleList
			err = fakeMasterClusterClient.List(context.Background(), &roles)
			assert.NoError(t, err)

			roleMap := make(map[string]rbacv1.Role)
			for _, role := range roles.Items {
				role.ResourceVersion = ""
				roleMap[role.Name] = role
			}

			for _, expectedRole := range test.expectedRoles {
				resultRole, ok := roleMap[expectedRole.Name]
				if !ok {
					t.Errorf("expected role %s not in resulting roles", expectedRole.Name)
				}
				if diff := deep.Equal(resultRole, *expectedRole); diff != nil {
					t.Errorf("Got unexpected role %s. Diff to expected: %v", expectedRole.Name, diff)
				}
			}

			var roleBindings rbacv1.RoleBindingList
			err = fakeMasterClusterClient.List(context.Background(), &roleBindings)
			assert.NoError(t, err)

			roleBindingMap := make(map[string]rbacv1.RoleBinding)
			for _, roleBinding := range roleBindings.Items {
				roleBinding.ResourceVersion = ""
				roleBindingMap[roleBinding.Name] = roleBinding
			}

			for _, expectedRoleBinding := range test.expectedRoleBindings {
				resultRoleBinding, ok := roleBindingMap[expectedRoleBinding.Name]
				if !ok {
					t.Errorf("expected rolebinding %s not in resulting roles", expectedRoleBinding.Name)
				}
				if d := diff.ObjectDiff(*expectedRoleBinding, resultRoleBinding); d != "" {
					t.Errorf("Got unexpected rolebinding %s:\n%v", expectedRoleBinding.Name, d)
				}
			}
		})
	}
}

func TestSyncClusterPolicyBindingsRBAC(t *testing.T) {
	const (
		projectName = "my-first-project"
		namespace   = "cluster-clusterid"
	)

	cluster := &kubermaticv1.Cluster{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Cluster",
			APIVersion: "kubermatic.k8c.io/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:   "clusterid",
			Labels: map[string]string{"project-id": projectName},
		},
		Status: kubermaticv1.ClusterStatus{
			NamespaceName: namespace,
		},
	}

	role := func(groupPrefix string, verbs ...string) *rbacv1.Role {
		return &rbacv1.Role{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "kubermatic:policybinding:" + groupPrefix,
				Namespace: namespace,
				Labels: map[string]string{
					"authz.k8c.io/role": groupPrefix + "-" + projectName,
				},
			},
			Rules: []rbacv1.PolicyRule{
				{
					APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
					Resources: []string{kubermaticv1.PolicyBindingResourceName},
					Verbs:     verbs,
				},
			},
		}
	}

	roleBinding := func(groupPrefix, subjectGroupPrefix string) *rbacv1.RoleBinding {
		return &rbacv1.RoleBinding{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "kubermatic:policybinding:" + groupPrefix,
				Namespace: namespace,
			},
			Subjects: []rbacv1.Subject{
				{
					APIGroup: rbacv1.GroupName,
					Kind:     "Group",
					Name:     subjectGroupPrefix + "-" + projectName,
				},
			},
			RoleRef: rbacv1.RoleRef{
				APIGroup: rbacv1.GroupName,
				Kind:     "Role",
				Name:     "kubermatic:policybinding:" + groupPrefix,
			},
		}
	}

	writeVerbs := []string{"get", "list", "create", "update", "patch", "delete"}
	readVerbs := []string{"get", "list"}

	tests := []struct {
		name                 string
		existingRoles        []*rbacv1.Role
		existingRoleBindings []*rbacv1.RoleBinding
		expectedRoles        []*rbacv1.Role
		expectedRoleBindings []*rbacv1.RoleBinding
	}{
		{
			name: "scenario 1: owners and editors can manage policy bindings, viewers can read them",
			expectedRoles: []*rbacv1.Role{
				role(OwnerGroupNamePrefix, writeVerbs...),
				role(EditorGroupNamePrefix, writeVerbs...),
				role(ViewerGroupNamePrefix, readVerbs...),
			},
			expectedRoleBindings: []*rbacv1.RoleBinding{
				roleBinding(OwnerGroupNamePrefix, OwnerGroupNamePrefix),
				roleBinding(EditorGroupNamePrefix, EditorGroupNamePrefix),
				roleBinding(ViewerGroupNamePrefix, ViewerGroupNamePrefix),
			},
		},
		{
			name: "scenario 2: a misconfigured RBAC Role/Binding for policy bindings is updated",
			existingRoles: []*rbacv1.Role{
				role(EditorGroupNamePrefix, readVerbs...),
			},
			existingRoleBindings: []*rbacv1.RoleBinding{
				roleBinding(EditorGroupNamePrefix, ViewerGroupNamePrefix),
			},
			expectedRoles: []*rbacv1.Role{
				role(EditorGroupNamePrefix, writeVerbs...),
			},
			expectedRoleBindings: []*rbacv1.RoleBinding{
				roleBinding(EditorGroupNamePrefix, EditorGroupNamePrefix),
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()

			objs := []ctrlruntimeclient.Object{cluster.DeepCopy()}
			for _, existingRole := range test.existingRoles {
				objs = append(objs, existingRole)
			}
			for _, existingRoleBinding := range test.existingRoleBindings {
				objs = append(objs, existingRoleBinding)
			}

			fakeClient := fake.NewClientBuilder().WithObjects(objs...).Build()
			target := resourcesController{
				client:     fakeClient,
				restMapper: getFakeRestMapper(t),
				objectType: cluster.DeepCopy(),
				log:        zap.NewNop().Sugar(),
			}

			_, err := target.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: cluster.Name}})
			assert.NoError(t, err)

			var roles rbacv1.RoleList
			assert.NoError(t, fakeClient.List(ctx, &roles, ctrlruntimeclient.InNamespace(namespace)))

			roleMap := make(map[string]rbacv1.Role)
			for _, r := range roles.Items {
				r.ResourceVersion = ""
				roleMap[r.Name] = r
			}

			for _, expectedRole := range test.expectedRoles {
				resultRole, ok := roleMap[expectedRole.Name]
				if !ok {
					t.Errorf("expected role %s not in resulting roles", expectedRole.Name)
					continue
				}
				if diff := deep.Equal(resultRole, *expectedRole); diff != nil {
					t.Errorf("Got unexpected role %s. Diff to expected: %v", expectedRole.Name, diff)
				}
			}

			// project managers must not get any access to policy bindings
			if _, ok := roleMap["kubermatic:policybinding:"+ProjectManagerGroupNamePrefix]; ok {
				t.Errorf("unexpected policy binding role for group %q", ProjectManagerGroupNamePrefix)
			}

			var roleBindings rbacv1.RoleBindingList
			assert.NoError(t, fakeClient.List(ctx, &roleBindings, ctrlruntimeclient.InNamespace(namespace)))

			roleBindingMap := make(map[string]rbacv1.RoleBinding)
			for _, rb := range roleBindings.Items {
				rb.ResourceVersion = ""
				roleBindingMap[rb.Name] = rb
			}

			for _, expectedRoleBinding := range test.expectedRoleBindings {
				resultRoleBinding, ok := roleBindingMap[expectedRoleBinding.Name]
				if !ok {
					t.Errorf("expected rolebinding %s not in resulting rolebindings", expectedRoleBinding.Name)
					continue
				}
				if d := diff.ObjectDiff(*expectedRoleBinding, resultRoleBinding); d != "" {
					t.Errorf("Got unexpected rolebinding %s:\n%v", expectedRoleBinding.Name, d)
				}
			}

			if _, ok := roleBindingMap["kubermatic:policybinding:"+ProjectManagerGroupNamePrefix]; ok {
				t.Errorf("unexpected policy binding rolebinding for group %q", ProjectManagerGroupNamePrefix)
			}
		})
	}
}

func TestSyncClusterWithoutNamespaceRBAC(t *testing.T) {
	ctx := context.Background()

	// a new cluster whose namespace has not been set yet
	cluster := &kubermaticv1.Cluster{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Cluster",
			APIVersion: "kubermatic.k8c.io/v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Name:   "clusterid",
			Labels: map[string]string{"project-id": "my-first-project"},
		},
	}

	fakeClient := fake.NewClientBuilder().WithObjects(cluster.DeepCopy()).Build()
	target := resourcesController{
		client:     fakeClient,
		restMapper: getFakeRestMapper(t),
		objectType: cluster.DeepCopy(),
		log:        zap.NewNop().Sugar(),
	}

	_, err := target.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: cluster.Name}})
	assert.NoError(t, err)

	// the helper skips such a cluster on its own as well
	assert.NoError(t, target.ensureRBACRoleForClusterNamespaceResource(ctx, target.log, "my-first-project", cluster, kubermaticv1.PolicyBindingResourceName, kubermaticv1.PolicyBindingKindName))
	assert.NoError(t, target.ensureRBACRoleBindingForClusterNamespaceResource(ctx, target.log, "my-first-project", cluster, kubermaticv1.PolicyBindingResourceName, kubermaticv1.PolicyBindingKindName))

	var roles rbacv1.RoleList
	assert.NoError(t, fakeClient.List(ctx, &roles))
	assert.Empty(t, roles.Items, "no Role must be created before the cluster namespace is set")

	var roleBindings rbacv1.RoleBindingList
	assert.NoError(t, fakeClient.List(ctx, &roleBindings))
	assert.Empty(t, roleBindings.Items, "no RoleBinding must be created before the cluster namespace is set")
}

func TestSyncProjectPolicyTemplatesRBAC(t *testing.T) {
	const (
		projectName  = "thunderball"
		templateName = "my-template"
	)

	template := func(labels map[string]string) *kubermaticv1.PolicyTemplate {
		return &kubermaticv1.PolicyTemplate{
			TypeMeta: metav1.TypeMeta{
				Kind:       kubermaticv1.PolicyTemplateKind,
				APIVersion: kubermaticv1.SchemeGroupVersion.String(),
			},
			ObjectMeta: metav1.ObjectMeta{
				Name:   templateName,
				UID:    types.UID("my-template-id"),
				Labels: labels,
			},
			Spec: kubermaticv1.PolicyTemplateSpec{
				Visibility: kubermaticv1.PolicyTemplateVisibilityProject,
				ProjectID:  projectName,
			},
		}
	}

	ownerRef := metav1.OwnerReference{
		APIVersion: kubermaticv1.SchemeGroupVersion.String(),
		Kind:       kubermaticv1.PolicyTemplateKind,
		Name:       templateName,
		UID:        types.UID("my-template-id"),
	}

	roleName := func(groupPrefix string) string {
		return "kubermatic:policytemplate-" + templateName + ":" + groupPrefix + "-" + projectName
	}

	clusterRole := func(groupPrefix string, verbs ...string) *rbacv1.ClusterRole {
		return &rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{
				Name:            roleName(groupPrefix),
				OwnerReferences: []metav1.OwnerReference{ownerRef},
				Labels: map[string]string{
					kubermaticv1.AuthZRoleLabel: groupPrefix + "-" + projectName,
				},
			},
			Rules: []rbacv1.PolicyRule{
				{
					APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
					Resources:     []string{kubermaticv1.PolicyTemplateResourceName},
					ResourceNames: []string{templateName},
					Verbs:         verbs,
				},
			},
		}
	}

	clusterRoleBinding := func(groupPrefix string) *rbacv1.ClusterRoleBinding {
		return &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{
				Name:            roleName(groupPrefix),
				OwnerReferences: []metav1.OwnerReference{ownerRef},
			},
			Subjects: []rbacv1.Subject{
				{
					APIGroup: rbacv1.GroupName,
					Kind:     "Group",
					Name:     groupPrefix + "-" + projectName,
				},
			},
			RoleRef: rbacv1.RoleRef{
				APIGroup: rbacv1.GroupName,
				Kind:     "ClusterRole",
				Name:     roleName(groupPrefix),
			},
		}
	}

	writeVerbs := []string{"get", "update", "patch", "delete"}

	expectedClusterRoles := []*rbacv1.ClusterRole{
		clusterRole(OwnerGroupNamePrefix, writeVerbs...),
		clusterRole(EditorGroupNamePrefix, writeVerbs...),
		clusterRole(ViewerGroupNamePrefix, "get"),
	}
	expectedClusterRoleBindings := []*rbacv1.ClusterRoleBinding{
		clusterRoleBinding(OwnerGroupNamePrefix),
		clusterRoleBinding(EditorGroupNamePrefix),
		clusterRoleBinding(ViewerGroupNamePrefix),
	}

	tests := []struct {
		name     string
		template *kubermaticv1.PolicyTemplate
	}{
		{
			name:     "scenario 1: owners and editors can manage a project policy template, viewers can read it, projectmanagers get nothing",
			template: template(nil),
		},
		{
			name: "scenario 2: the project is taken from spec.projectID, not from a project-id label",
			template: template(map[string]string{
				kubermaticv1.ProjectIDLabelKey: "another-project",
			}),
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()

			fakeClient := fake.NewClientBuilder().WithObjects(test.template).Build()
			target := resourcesController{
				client:     fakeClient,
				restMapper: getFakeRestMapper(t),
				objectType: test.template.DeepCopy(),
				log:        zap.NewNop().Sugar(),
			}

			_, err := target.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{Name: templateName}})
			assert.NoError(t, err)

			// the exact count also proves that projectmanagers get no ClusterRole/Binding
			var clusterRoles rbacv1.ClusterRoleList
			assert.NoError(t, fakeClient.List(ctx, &clusterRoles))
			assert.Len(t, clusterRoles.Items, len(expectedClusterRoles))

			clusterRoleMap := make(map[string]rbacv1.ClusterRole)
			for _, r := range clusterRoles.Items {
				r.ResourceVersion = ""
				clusterRoleMap[r.Name] = r
			}
			for _, expected := range expectedClusterRoles {
				result, ok := clusterRoleMap[expected.Name]
				if !ok {
					t.Errorf("expected ClusterRole %s not found", expected.Name)
					continue
				}
				if d := diff.ObjectDiff(*expected, result); d != "" {
					t.Errorf("Got unexpected ClusterRole %s:\n%v", expected.Name, d)
				}
			}

			var clusterRoleBindings rbacv1.ClusterRoleBindingList
			assert.NoError(t, fakeClient.List(ctx, &clusterRoleBindings))
			assert.Len(t, clusterRoleBindings.Items, len(expectedClusterRoleBindings))

			clusterRoleBindingMap := make(map[string]rbacv1.ClusterRoleBinding)
			for _, rb := range clusterRoleBindings.Items {
				rb.ResourceVersion = ""
				clusterRoleBindingMap[rb.Name] = rb
			}
			for _, expected := range expectedClusterRoleBindings {
				result, ok := clusterRoleBindingMap[expected.Name]
				if !ok {
					t.Errorf("expected ClusterRoleBinding %s not found", expected.Name)
					continue
				}
				if d := diff.ObjectDiff(*expected, result); d != "" {
					t.Errorf("Got unexpected ClusterRoleBinding %s:\n%v", expected.Name, d)
				}
			}
		})
	}
}

func TestIsProjectPolicyTemplate(t *testing.T) {
	tests := []struct {
		name     string
		obj      ctrlruntimeclient.Object
		expected bool
	}{
		{
			name: "Project template with a projectID belongs to a project",
			obj: &kubermaticv1.PolicyTemplate{Spec: kubermaticv1.PolicyTemplateSpec{
				Visibility: kubermaticv1.PolicyTemplateVisibilityProject,
				ProjectID:  "thunderball",
			}},
			expected: true,
		},
		{
			name: "Project template without a projectID is ignored",
			obj: &kubermaticv1.PolicyTemplate{Spec: kubermaticv1.PolicyTemplateSpec{
				Visibility: kubermaticv1.PolicyTemplateVisibilityProject,
			}},
			expected: false,
		},
		{
			name: "Global template is admin-only",
			obj: &kubermaticv1.PolicyTemplate{Spec: kubermaticv1.PolicyTemplateSpec{
				Visibility: kubermaticv1.PolicyTemplateVisibilityGlobal,
			}},
			expected: false,
		},
		{
			name: "Cluster template is admin-only",
			obj: &kubermaticv1.PolicyTemplate{Spec: kubermaticv1.PolicyTemplateSpec{
				Visibility: kubermaticv1.PolicyTemplateVisibilityCluster,
				ProjectID:  "thunderball",
			}},
			expected: false,
		},
		{
			name:     "other kinds are not policy templates",
			obj:      &kubermaticv1.ExternalCluster{},
			expected: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			assert.Equal(t, test.expected, isProjectPolicyTemplate(test.obj))
		})
	}
}

func TestSyncClusterAlertmanagerRBAC(t *testing.T) {
	tests := []struct {
		name                 string
		dependantToSync      ctrlruntimeclient.Object
		expectedRoles        []*rbacv1.Role
		existingRoles        []*rbacv1.Role
		expectedRoleBindings []*rbacv1.RoleBinding
		existingRoleBindings []*rbacv1.RoleBinding
		expectError          bool
	}{
		{
			name: "a proper set of RBAC Role/Binding is generated for alertmanager",
			dependantToSync: &kubermaticv1.Cluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Cluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:   "clusterid",
					Labels: map[string]string{"project-id": "my-first-project"},
				},
				Spec: kubermaticv1.ClusterSpec{
					MLA: &kubermaticv1.MLASettings{
						MonitoringEnabled: true,
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "cluster-clusterid",
				},
			},

			expectedRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:owners",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "owners-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.AlertmanagerResourceName},
							ResourceNames: []string{alertmanagerName},
							Verbs:         []string{"get", "update"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:editors",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "editors-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.AlertmanagerResourceName},
							ResourceNames: []string{alertmanagerName},
							Verbs:         []string{"get", "update"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:viewers",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "viewers-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.AlertmanagerResourceName},
							ResourceNames: []string{alertmanagerName},
							Verbs:         []string{"get"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-alertmanager:owners",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "owners-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{""},
							Resources:     []string{"secrets"},
							ResourceNames: []string{defaultAlertmanagerConfigSecretName},
							Verbs:         []string{"get", "update", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-alertmanager:editors",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "editors-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{""},
							Resources:     []string{"secrets"},
							ResourceNames: []string{defaultAlertmanagerConfigSecretName},
							Verbs:         []string{"get", "update", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-alertmanager:viewers",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "viewers-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{""},
							Resources:     []string{"secrets"},
							ResourceNames: []string{defaultAlertmanagerConfigSecretName},
							Verbs:         []string{"get"},
						},
					},
				},
			},

			expectedRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:alertmanager-alertmanager:owners",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:editors",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:alertmanager-alertmanager:editors",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:viewers",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:alertmanager-alertmanager:viewers",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-alertmanager:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:secret-alertmanager:owners",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-alertmanager:editors",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:secret-alertmanager:editors",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:secret-alertmanager:viewers",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:secret-alertmanager:viewers",
					},
				},
			},
		},
		{
			name: "a misconfigured set of RBAC Role/Binding is updated for alertmanager",
			dependantToSync: &kubermaticv1.Cluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Cluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:   "clusterid",
					Labels: map[string]string{"project-id": "my-first-project"},
				},
				Spec: kubermaticv1.ClusterSpec{
					MLA: &kubermaticv1.MLASettings{
						LoggingEnabled: true,
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "cluster-clusterid",
				},
			},

			expectedRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:owners",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "owners-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.AlertmanagerResourceName},
							ResourceNames: []string{alertmanagerName},
							Verbs:         []string{"get", "update"},
						},
					},
				},
			},

			existingRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:owners",
						Namespace: "cluster-clusterid",
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups:     []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources:     []string{kubermaticv1.AlertmanagerResourceName},
							ResourceNames: []string{alertmanagerName},
							Verbs:         []string{"get", "list", "update", "delete"},
						},
					},
				},
			},

			expectedRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:alertmanager-alertmanager:owners",
					},
				},
			},

			existingRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:alertmanager-alertmanager:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:alertmanager-alertmanager:owners",
					},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// setup the test scenario
			ctx := context.Background()

			objs := []ctrlruntimeclient.Object{test.dependantToSync}
			for _, existingRole := range test.existingRoles {
				objs = append(objs, existingRole)
			}

			for _, existingRoleBinding := range test.existingRoleBindings {
				objs = append(objs, existingRoleBinding)
			}

			fakeSeedClusterClient := fake.NewClientBuilder().WithObjects(objs...).Build()
			// act
			target := resourcesController{
				client:     fakeSeedClusterClient,
				restMapper: getFakeRestMapper(t),
				objectType: test.dependantToSync.DeepCopyObject().(ctrlruntimeclient.Object),
				log:        zap.NewNop().Sugar(),
			}
			objmeta, err := meta.Accessor(test.dependantToSync)
			assert.NoError(t, err)
			_, err = target.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: objmeta.GetNamespace(),
				Name:      objmeta.GetName(),
			}})

			// validate
			if !test.expectError {
				assert.NoError(t, err)
			}
			if test.expectError {
				assert.Error(t, err)
				return
			}

			var roles rbacv1.RoleList
			err = fakeSeedClusterClient.List(context.Background(), &roles)
			assert.NoError(t, err)

			roleMap := make(map[string]rbacv1.Role)
			for _, role := range roles.Items {
				role.ResourceVersion = ""
				roleMap[role.Name] = role
			}

			for _, expectedRole := range test.expectedRoles {
				resultRole, ok := roleMap[expectedRole.Name]
				if !ok {
					t.Errorf("expected role %s not in resulting roles", expectedRole.Name)
				}
				if diff := deep.Equal(resultRole, *expectedRole); diff != nil {
					t.Errorf("Got unexpected role. Diff to expected: %v", diff)
				}
			}

			var roleBindings rbacv1.RoleBindingList
			err = fakeSeedClusterClient.List(context.Background(), &roleBindings)
			assert.NoError(t, err)

			roleBindingMap := make(map[string]rbacv1.RoleBinding)
			for _, roleBinding := range roleBindings.Items {
				roleBinding.ResourceVersion = ""
				roleBindingMap[roleBinding.Name] = roleBinding
			}

			for _, expectedRoleBinding := range test.expectedRoleBindings {
				resultRoleBinding, ok := roleBindingMap[expectedRoleBinding.Name]
				if !ok {
					t.Errorf("expected rolebinding %s not in resulting roles", expectedRoleBinding.Name)
				}
				if d := diff.ObjectDiff(*expectedRoleBinding, resultRoleBinding); d != "" {
					t.Errorf("Got unexpected rolebinding:\n%v", d)
				}
			}
		})
	}
}

func TestSyncClusterRuleGroupsRBAC(t *testing.T) {
	tests := []struct {
		name                 string
		dependantToSync      ctrlruntimeclient.Object
		expectedRoles        []*rbacv1.Role
		existingRoles        []*rbacv1.Role
		expectedRoleBindings []*rbacv1.RoleBinding
		existingRoleBindings []*rbacv1.RoleBinding
		expectError          bool
	}{
		{
			name: "a proper set of RBAC Role/Binding is generated for rule groups",
			dependantToSync: &kubermaticv1.Cluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Cluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:   "clusterid",
					Labels: map[string]string{"project-id": "my-first-project"},
				},
				Spec: kubermaticv1.ClusterSpec{
					MLA: &kubermaticv1.MLASettings{
						MonitoringEnabled: true,
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "cluster-clusterid",
				},
			},

			expectedRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:owners",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "owners-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.RuleGroupResourceName},
							Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:editors",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "editors-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.RuleGroupResourceName},
							Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
						},
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:viewers",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "viewers-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.RuleGroupResourceName},
							Verbs:     []string{"get", "list"},
						},
					},
				},
			},

			expectedRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:rulegroup:owners",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:editors",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:rulegroup:editors",
					},
				},
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:viewers",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "viewers-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:rulegroup:viewers",
					},
				},
			},
		},
		{
			name: "a misconfigured set of RBAC Role/Binding is updated for rulegroups",

			dependantToSync: &kubermaticv1.Cluster{
				TypeMeta: metav1.TypeMeta{
					Kind:       "Cluster",
					APIVersion: "kubermatic.k8c.io/v1",
				},
				ObjectMeta: metav1.ObjectMeta{
					Name:   "clusterid",
					Labels: map[string]string{"project-id": "my-first-project"},
				},
				Spec: kubermaticv1.ClusterSpec{
					MLA: &kubermaticv1.MLASettings{
						LoggingEnabled: true,
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "cluster-clusterid",
				},
			},

			expectedRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:owners",
						Namespace: "cluster-clusterid",
						Labels: map[string]string{
							"authz.k8c.io/role": "owners-my-first-project",
						},
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.RuleGroupResourceName},
							Verbs:     []string{"get", "list", "create", "update", "patch", "delete"},
						},
					},
				},
			},

			existingRoles: []*rbacv1.Role{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:owners",
						Namespace: "cluster-clusterid",
					},
					Rules: []rbacv1.PolicyRule{
						{
							APIGroups: []string{kubermaticv1.SchemeGroupVersion.Group},
							Resources: []string{kubermaticv1.RuleGroupResourceName},
							Verbs:     []string{"get", "update", "delete"},
						},
					},
				},
			},

			expectedRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "owners-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:rulegroup:owners",
					},
				},
			},
			existingRoleBindings: []*rbacv1.RoleBinding{
				{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "kubermatic:rulegroup:owners",
						Namespace: "cluster-clusterid",
					},
					Subjects: []rbacv1.Subject{
						{
							APIGroup: rbacv1.GroupName,
							Kind:     "Group",
							Name:     "editors-my-first-project",
						},
					},
					RoleRef: rbacv1.RoleRef{
						APIGroup: rbacv1.GroupName,
						Kind:     "Role",
						Name:     "kubermatic:rulegroup:owners",
					},
				},
			},
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			// setup the test scenario
			ctx := context.Background()

			objs := []ctrlruntimeclient.Object{test.dependantToSync}
			for _, existingRole := range test.existingRoles {
				objs = append(objs, existingRole)
			}

			for _, existingRoleBinding := range test.existingRoleBindings {
				objs = append(objs, existingRoleBinding)
			}

			fakeSeedClusterClient := fake.NewClientBuilder().WithObjects(objs...).Build()
			// act
			target := resourcesController{
				client:     fakeSeedClusterClient,
				restMapper: getFakeRestMapper(t),
				objectType: test.dependantToSync.DeepCopyObject().(ctrlruntimeclient.Object),
				log:        zap.NewNop().Sugar(),
			}
			objmeta, err := meta.Accessor(test.dependantToSync)
			assert.NoError(t, err)
			_, err = target.Reconcile(ctx, reconcile.Request{NamespacedName: types.NamespacedName{
				Namespace: objmeta.GetNamespace(),
				Name:      objmeta.GetName(),
			}})

			// validate
			if !test.expectError {
				assert.NoError(t, err)
			}
			if test.expectError {
				assert.Error(t, err)
				return
			}

			var roles rbacv1.RoleList
			err = fakeSeedClusterClient.List(context.Background(), &roles)
			assert.NoError(t, err)

			roleMap := make(map[string]rbacv1.Role)
			for _, role := range roles.Items {
				role.ResourceVersion = ""
				roleMap[role.Name] = role
			}

			for _, expectedRole := range test.expectedRoles {
				resultRole, ok := roleMap[expectedRole.Name]
				if !ok {
					t.Errorf("expected role %s not in resulting roles", expectedRole.Name)
				}
				if diff := deep.Equal(resultRole, *expectedRole); diff != nil {
					t.Errorf("Got unexpected role. Diff to expected: %v", diff)
				}
			}

			var roleBindings rbacv1.RoleBindingList
			err = fakeSeedClusterClient.List(context.Background(), &roleBindings)
			assert.NoError(t, err)

			roleBindingMap := make(map[string]rbacv1.RoleBinding)
			for _, roleBinding := range roleBindings.Items {
				roleBinding.ResourceVersion = ""
				roleBindingMap[roleBinding.Name] = roleBinding
			}

			for _, expectedRoleBinding := range test.expectedRoleBindings {
				resultRoleBinding, ok := roleBindingMap[expectedRoleBinding.Name]
				if !ok {
					t.Errorf("expected rolebinding %s not in resulting roles", expectedRoleBinding.Name)
				}
				if d := diff.ObjectDiff(*expectedRoleBinding, resultRoleBinding); d != "" {
					t.Errorf("Got unexpected rolebinding:\n%v", d)
				}
			}
		})
	}
}
