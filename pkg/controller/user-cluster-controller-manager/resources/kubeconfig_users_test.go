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
	"testing"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReconcileSeedKubeconfigs(t *testing.T) {
	const (
		seedNamespace = "cluster-abcd1234"
		clusterURL    = "https://abcd1234.example.com:6443"
	)

	tokenSecret := func(name, token string) *corev1.Secret {
		s := &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceSystem},
			Type:       corev1.SecretTypeServiceAccountToken,
		}
		if token != "" {
			s.Data = map[string][]byte{corev1.ServiceAccountTokenKey: []byte(token)}
		}
		return s
	}

	testCases := []struct {
		name         string
		userObjects  []ctrlruntimeclient.Object
		expectAdmin  string
		expectViewer string
	}{
		{
			name: "token secrets do not exist yet",
		},
		{
			name: "tokens not yet issued",
			userObjects: []ctrlruntimeclient.Object{
				tokenSecret(resources.AdminKubeconfigTokenSecretName, ""),
				tokenSecret(resources.ViewerKubeconfigTokenSecretName, ""),
			},
		},
		{
			name: "only admin token issued",
			userObjects: []ctrlruntimeclient.Object{
				tokenSecret(resources.AdminKubeconfigTokenSecretName, "admin-token"),
				tokenSecret(resources.ViewerKubeconfigTokenSecretName, ""),
			},
			expectAdmin: "admin-token",
		},
		{
			name: "both tokens issued",
			userObjects: []ctrlruntimeclient.Object{
				tokenSecret(resources.AdminKubeconfigTokenSecretName, "admin-token"),
				tokenSecret(resources.ViewerKubeconfigTokenSecretName, "viewer-token"),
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

			// Revoking the token (the token controller issues a new one) must update the kubeconfig.
			secret := &corev1.Secret{}
			if err := userClient.Get(ctx, types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: resources.AdminKubeconfigTokenSecretName}, secret); err != nil {
				t.Fatalf("failed to get admin token secret: %v", err)
			}
			secret.Data[corev1.ServiceAccountTokenKey] = []byte("rotated-admin-token")
			if err := userClient.Update(ctx, secret); err != nil {
				t.Fatalf("failed to update admin token secret: %v", err)
			}

			if err := r.reconcileSeedKubeconfigs(ctx, data); err != nil {
				t.Fatalf("second reconcileSeedKubeconfigs() error = %v", err)
			}
			assertKubeconfigToken(t, seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, "rotated-admin-token")
		})
	}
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
