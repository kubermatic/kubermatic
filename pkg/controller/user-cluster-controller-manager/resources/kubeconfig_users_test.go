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
	"sync"
	"testing"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/keyutil"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestReconcileSeedKubeconfigs(t *testing.T) {
	const (
		seedNamespace = "cluster-abcd1234"
		clusterURL    = "https://abcd1234.example.com:6443"
	)

	serviceAccount := func(name string, uid types.UID) *corev1.ServiceAccount {
		return &corev1.ServiceAccount{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceSystem, UID: uid},
		}
	}

	tokenSecret := func(name, serviceAccountName string, serviceAccountUID types.UID, token string) *corev1.Secret {
		s := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:        name,
				Namespace:   metav1.NamespaceSystem,
				Annotations: map[string]string{corev1.ServiceAccountNameKey: serviceAccountName},
			},
			Type: corev1.SecretTypeServiceAccountToken,
		}
		// The token controller sets the UID annotation together with the token.
		if token != "" {
			s.Annotations[corev1.ServiceAccountUIDKey] = string(serviceAccountUID)
			s.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte(token)}
		}
		return s
	}
	adminTokenSecret := func(serviceAccountUID types.UID, token string) *corev1.Secret {
		return tokenSecret(resources.AdminKubeconfigTokenSecretName, resources.AdminKubeconfigServiceAccountName, serviceAccountUID, token)
	}
	viewerTokenSecret := func(serviceAccountUID types.UID, token string) *corev1.Secret {
		return tokenSecret(resources.ViewerKubeconfigTokenSecretName, resources.ViewerKubeconfigServiceAccountName, serviceAccountUID, token)
	}

	adminServiceAccount := serviceAccount(resources.AdminKubeconfigServiceAccountName, "admin-uid")
	viewerServiceAccount := serviceAccount(resources.ViewerKubeconfigServiceAccountName, "viewer-uid")

	testCases := []struct {
		name         string
		userObjects  []ctrlruntimeclient.Object
		expectAdmin  string
		expectViewer string
	}{
		{
			name: "service accounts do not exist yet",
		},
		{
			name: "token secrets do not exist yet",
			userObjects: []ctrlruntimeclient.Object{
				adminServiceAccount,
				viewerServiceAccount,
			},
		},
		{
			name: "tokens not yet issued",
			userObjects: []ctrlruntimeclient.Object{
				adminServiceAccount,
				viewerServiceAccount,
				adminTokenSecret(adminServiceAccount.UID, ""),
				viewerTokenSecret(viewerServiceAccount.UID, ""),
			},
		},
		{
			name: "only admin token issued",
			userObjects: []ctrlruntimeclient.Object{
				adminServiceAccount,
				viewerServiceAccount,
				adminTokenSecret(adminServiceAccount.UID, "admin-token"),
				viewerTokenSecret(viewerServiceAccount.UID, ""),
			},
			expectAdmin: "admin-token",
		},
		{
			name: "both tokens issued",
			userObjects: []ctrlruntimeclient.Object{
				adminServiceAccount,
				viewerServiceAccount,
				adminTokenSecret(adminServiceAccount.UID, "admin-token"),
				viewerTokenSecret(viewerServiceAccount.UID, "viewer-token"),
			},
			expectAdmin:  "admin-token",
			expectViewer: "viewer-token",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			ca, err := triple.NewCA("test-ca")
			if err != nil {
				t.Fatalf("failed to generate CA: %v", err)
			}

			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatalf("add core API to scheme: %v", err)
			}

			userClient := ctrlruntimefakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(tc.userObjects...).Build()
			seedClient := ctrlruntimefakeclient.NewClientBuilder().WithScheme(scheme).Build()

			r := &reconciler{
				Client:     userClient,
				seedClient: seedClient,
				namespace:  seedNamespace,
				log:        zap.NewNop().Sugar(),
			}
			data := reconcileData{
				caCert: ca,
				cluster: &kubermaticv1.Cluster{
					ObjectMeta: metav1.ObjectMeta{Name: "abcd1234"},
					Status: kubermaticv1.ClusterStatus{
						Address: kubermaticv1.ClusterAddress{URL: clusterURL},
					},
				},
			}

			if err := r.reconcileSeedKubeconfigs(ctx, data); err != nil {
				t.Fatalf("reconcileSeedKubeconfigs() error = %v", err)
			}

			assertKubeconfigToken(t, seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, tc.expectAdmin)
			assertKubeconfigToken(t, seedClient, seedNamespace, resources.ViewerKubeconfigSecretName, clusterURL, tc.expectViewer)

			if tc.expectAdmin == "" {
				return
			}

			// Revoke both kubeconfigs by deleting the ServiceAccounts. As long as the old token Secrets
			// still exist, the seed kubeconfigs must not be written with the revoked tokens. Remove the
			// seed kubeconfigs first, so that any write is noticed.
			reconcile := func() {
				t.Helper()
				if err := r.reconcileSeedKubeconfigs(ctx, data); err != nil {
					t.Fatalf("reconcileSeedKubeconfigs() error = %v", err)
				}
			}
			for _, name := range []string{resources.AdminKubeconfigSecretName, resources.ViewerKubeconfigSecretName} {
				secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: seedNamespace}}
				if err := ctrlruntimeclient.IgnoreNotFound(seedClient.Delete(ctx, secret)); err != nil {
					t.Fatalf("failed to delete seed kubeconfig: %v", err)
				}
			}
			assertNoKubeconfigs := func() {
				t.Helper()
				assertKubeconfigToken(t, seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, "")
				assertKubeconfigToken(t, seedClient, seedNamespace, resources.ViewerKubeconfigSecretName, clusterURL, "")
			}

			for _, sa := range []*corev1.ServiceAccount{adminServiceAccount, viewerServiceAccount} {
				if err := userClient.Delete(ctx, sa.DeepCopy()); err != nil {
					t.Fatalf("failed to delete ServiceAccount: %v", err)
				}
			}
			reconcile()
			assertNoKubeconfigs()

			// The ServiceAccounts are recreated with new UIDs, but the old token Secrets still exist.
			for _, sa := range []*corev1.ServiceAccount{
				serviceAccount(resources.AdminKubeconfigServiceAccountName, "new-admin-uid"),
				serviceAccount(resources.ViewerKubeconfigServiceAccountName, "new-viewer-uid"),
			} {
				if err := userClient.Create(ctx, sa); err != nil {
					t.Fatalf("failed to recreate ServiceAccount: %v", err)
				}
			}
			reconcile()
			assertNoKubeconfigs()

			// The token Secrets are replaced and contain tokens for the new ServiceAccounts.
			for _, secret := range []*corev1.Secret{
				adminTokenSecret("new-admin-uid", "new-admin-token"),
				viewerTokenSecret("new-viewer-uid", "new-viewer-token"),
			} {
				if err := userClient.Delete(ctx, secret.DeepCopy()); err != nil {
					t.Fatalf("failed to delete old token Secret: %v", err)
				}
				if err := userClient.Create(ctx, secret); err != nil {
					t.Fatalf("failed to create new token Secret: %v", err)
				}
			}
			reconcile()
			assertKubeconfigToken(t, seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, "new-admin-token")
			assertKubeconfigToken(t, seedClient, seedNamespace, resources.ViewerKubeconfigSecretName, clusterURL, "new-viewer-token")
		})
	}
}

// TestReconcileKubeconfigUsersIsIndependent ensures that a failure to reconcile the kubeconfigs and a
// failure to reconcile any other resource do not block each other.
func TestReconcileKubeconfigUsersIsIndependent(t *testing.T) {
	const (
		seedNamespace = "cluster-abcd1234"
		clusterURL    = "https://abcd1234.example.com:6443"
	)

	errDenied := errors.New("denied by webhook")
	bindingNames := []string{resources.AdminKubeconfigClusterRoleBindingName, resources.ViewerKubeconfigClusterRoleBindingName}

	isKubeconfigBinding := func(obj ctrlruntimeclient.Object) bool {
		_, ok := obj.(*rbacv1.ClusterRoleBinding)
		return ok && (obj.GetName() == bindingNames[0] || obj.GetName() == bindingNames[1])
	}

	ca, err := triple.NewCA("test-ca")
	if err != nil {
		t.Fatalf("failed to generate CA: %v", err)
	}
	caKey, err := keyutil.MarshalPrivateKeyToPEM(ca.Key)
	if err != nil {
		t.Fatalf("failed to encode CA key: %v", err)
	}

	// setup returns a reconciler for a user cluster in which the tokens have already been issued.
	setup := func(t *testing.T, create func(ctrlruntimeclient.Object) error) *reconciler {
		t.Helper()

		var userObjects []ctrlruntimeclient.Object
		for serviceAccountName, tokenSecretName := range map[string]string{
			resources.AdminKubeconfigServiceAccountName:  resources.AdminKubeconfigTokenSecretName,
			resources.ViewerKubeconfigServiceAccountName: resources.ViewerKubeconfigTokenSecretName,
		} {
			uid := serviceAccountName + "-uid"
			userObjects = append(userObjects,
				&corev1.ServiceAccount{
					ObjectMeta: metav1.ObjectMeta{Name: serviceAccountName, Namespace: metav1.NamespaceSystem, UID: types.UID(uid)},
				},
				&corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Name:      tokenSecretName,
						Namespace: metav1.NamespaceSystem,
						Annotations: map[string]string{
							corev1.ServiceAccountNameKey: serviceAccountName,
							corev1.ServiceAccountUIDKey:  uid,
						},
					},
					Type: corev1.SecretTypeServiceAccountToken,
					Data: map[string][]byte{corev1.ServiceAccountTokenKey: []byte(serviceAccountName + "-token")},
				},
			)
		}

		scheme := fake.NewScheme()
		if err := apiregistrationv1.AddToScheme(scheme); err != nil {
			t.Fatalf("failed to add apiregistration API to scheme: %v", err)
		}

		userClient := ctrlruntimefakeclient.NewClientBuilder().WithScheme(scheme).WithObjects(userObjects...).WithInterceptorFuncs(interceptor.Funcs{
			Create: func(ctx context.Context, client ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
				if err := create(obj); err != nil {
					return err
				}
				return client.Create(ctx, obj, opts...)
			},
		}).Build()

		seedClient := fake.NewClientBuilder().WithObjects(
			&corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: resources.CASecretName, Namespace: seedNamespace},
				Data: map[string][]byte{
					resources.CACertSecretKey: triple.EncodeCertPEM(ca.Cert),
					resources.CAKeySecretKey:  caKey,
				},
			},
			&kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: "abcd1234"},
				Spec: kubermaticv1.ClusterSpec{
					ClusterNetwork: kubermaticv1.ClusterNetworkingConfig{
						Services: kubermaticv1.NetworkRanges{CIDRBlocks: []string{"10.240.16.0/20"}},
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: seedNamespace,
					Address:       kubermaticv1.ClusterAddress{URL: clusterURL},
				},
			},
		).Build()

		return &reconciler{
			Client:                userClient,
			seedClient:            seedClient,
			namespace:             seedNamespace,
			isKonnectivityEnabled: true,
			clusterIsPaused:       func(context.Context) (bool, error) { return false, nil },
			rLock:                 &sync.Mutex{},
			log:                   zap.NewNop().Sugar(),
		}
	}

	t.Run("other resources are rejected", func(t *testing.T) {
		ctx := context.Background()
		r := setup(t, func(obj ctrlruntimeclient.Object) error {
			if isKubeconfigBinding(obj) {
				return nil
			}
			return errDenied
		})

		if _, err := r.Reconcile(ctx, reconcile.Request{}); !errors.Is(err, errDenied) {
			t.Errorf("expected Reconcile() to return %q, got %v", errDenied, err)
		}
		if r.reconciledSuccessfullyOnce {
			t.Error("expected the failed reconciliation not to be reported as successful")
		}

		for _, name := range bindingNames {
			if err := r.Get(ctx, types.NamespacedName{Name: name}, &rbacv1.ClusterRoleBinding{}); err != nil {
				t.Errorf("expected ClusterRoleBinding %s to exist: %v", name, err)
			}
		}
		assertKubeconfigToken(t, r.seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, resources.AdminKubeconfigServiceAccountName+"-token")
		assertKubeconfigToken(t, r.seedClient, seedNamespace, resources.ViewerKubeconfigSecretName, clusterURL, resources.ViewerKubeconfigServiceAccountName+"-token")
	})

	t.Run("kubeconfig resources are rejected", func(t *testing.T) {
		errOther := errors.New("denied by another webhook")
		r := setup(t, func(obj ctrlruntimeclient.Object) error {
			if isKubeconfigBinding(obj) {
				return errDenied
			}
			return errOther
		})

		_, err := r.Reconcile(context.Background(), reconcile.Request{})
		if !errors.Is(err, errDenied) {
			t.Errorf("expected Reconcile() to return %q, got %v", errDenied, err)
		}
		// This error can only be returned if the other resources were still reconciled.
		if !errors.Is(err, errOther) {
			t.Errorf("expected Reconcile() to return %q, got %v", errOther, err)
		}
	})
}

// assertKubeconfigToken checks that the kubeconfig Secret exists and uses the expected token,
// or, if expectedToken is empty, that the Secret does not exist.
func assertKubeconfigToken(t *testing.T, client ctrlruntimeclient.Client, namespace, name, server, expectedToken string) {
	t.Helper()

	key := types.NamespacedName{Namespace: namespace, Name: name}
	if expectedToken == "" {
		assertNotFound(t, client, key, &corev1.Secret{})
		return
	}

	secret := &corev1.Secret{}
	if err := client.Get(context.Background(), key, secret); err != nil {
		t.Fatalf("expected Secret %s to exist: %v", key, err)
	}

	config, err := clientcmd.Load(secret.Data[resources.KubeconfigSecretKey])
	if err != nil {
		t.Fatalf("failed to load kubeconfig from Secret %s: %v", key, err)
	}

	kubeContext := config.Contexts[config.CurrentContext]
	if kubeContext == nil {
		t.Fatalf("kubeconfig in Secret %s has no current context", key)
	}
	if got := config.Clusters[kubeContext.Cluster].Server; got != server {
		t.Errorf("expected server %q in Secret %s, got %q", server, key, got)
	}
	if got := config.AuthInfos[kubeContext.AuthInfo].Token; got != expectedToken {
		t.Errorf("expected token %q in Secret %s, got %q", expectedToken, key, got)
	}
}
