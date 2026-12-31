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
	"encoding/base64"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/util/keyutil"
	apiregistrationv1 "k8s.io/kube-aggregator/pkg/apis/apiregistration/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// tokenAPI is a fake of the TokenRequest and TokenReview APIs. It accepts all tokens it has issued, even
// if the ServiceAccount no longer exists, just like the token cache of the apiserver.
type tokenAPI struct {
	// issuer is the issuer used by the apiserver pod that answers the requests.
	issuer     string
	issued     map[string]authenticationv1.UserInfo
	requestErr func(serviceAccountName string) error
	reviewErr  error
}

// fakeToken returns the n-th token issued by the tokenAPI. Only its payload is a valid part of a JWT.
func fakeToken(serviceAccountName string, n int, issuer string) string {
	payload := fmt.Sprintf(`{"iss":%q}`, issuer)
	return fmt.Sprintf("%s-token-%d.%s.signature", serviceAccountName, n, base64.RawURLEncoding.EncodeToString([]byte(payload)))
}

func (a *tokenAPI) request(obj ctrlruntimeclient.Object, request *authenticationv1.TokenRequest) error {
	if a.requestErr != nil {
		if err := a.requestErr(obj.GetName()); err != nil {
			return err
		}
	}
	if request.UID != obj.GetUID() {
		return fmt.Errorf("expected UID %q in TokenRequest, got %q", obj.GetUID(), request.UID)
	}

	if a.issued == nil {
		a.issued = map[string]authenticationv1.UserInfo{}
	}
	token := fakeToken(obj.GetName(), len(a.issued), a.issuer)
	a.issued[token] = authenticationv1.UserInfo{
		Username: "system:serviceaccount:" + obj.GetNamespace() + ":" + obj.GetName(),
		UID:      string(obj.GetUID()),
	}
	request.Status.Token = token
	request.Status.ExpirationTimestamp = metav1.NewTime(time.Now().Add(time.Duration(*request.Spec.ExpirationSeconds) * time.Second))
	return nil
}

func (a *tokenAPI) review(review *authenticationv1.TokenReview) error {
	if a.reviewErr != nil {
		return a.reviewErr
	}
	review.Status.User, review.Status.Authenticated = a.issued[review.Spec.Token]
	return nil
}

// interceptorFuncs serves the token APIs. All other objects are created if create does not return an error.
func (a *tokenAPI) interceptorFuncs(create func(ctrlruntimeclient.Object) error) interceptor.Funcs {
	return interceptor.Funcs{
		Create: func(ctx context.Context, client ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
			if review, ok := obj.(*authenticationv1.TokenReview); ok {
				return a.review(review)
			}
			if err := create(obj); err != nil {
				return err
			}
			return client.Create(ctx, obj, opts...)
		},
		SubResourceCreate: func(_ context.Context, _ ctrlruntimeclient.Client, subResource string, obj, body ctrlruntimeclient.Object, _ ...ctrlruntimeclient.SubResourceCreateOption) error {
			request, ok := body.(*authenticationv1.TokenRequest)
			if !ok || subResource != "token" {
				return fmt.Errorf("unexpected subresource %q (%T)", subResource, body)
			}
			return a.request(obj, request)
		},
	}
}

func TestReconcileSeedKubeconfigs(t *testing.T) {
	const (
		seedNamespace = "cluster-abcd1234"
		clusterURL    = "https://abcd1234.example.com:6443"
		newClusterURL = "https://new.example.com:6443"
		customIssuer  = "https://issuer.example.com"
	)

	errAPI := errors.New("API is unavailable")
	secretNames := []string{resources.AdminKubeconfigSecretName, resources.ViewerKubeconfigSecretName}

	ca, err := triple.NewCA("test-ca")
	if err != nil {
		t.Fatalf("failed to generate CA: %v", err)
	}

	type env struct {
		*reconciler
		api  *tokenAPI
		data reconcileData
	}

	createServiceAccounts := func(t *testing.T, e *env, uidSuffix string) {
		t.Helper()
		for _, name := range []string{resources.AdminKubeconfigServiceAccountName, resources.ViewerKubeconfigServiceAccountName} {
			sa := &corev1.ServiceAccount{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceSystem, UID: types.UID(name + uidSuffix)}}
			if err := e.Create(context.Background(), sa); err != nil {
				t.Fatalf("failed to create ServiceAccount: %v", err)
			}
		}
	}
	deleteServiceAccounts := func(t *testing.T, e *env) {
		t.Helper()
		if err := e.DeleteAllOf(context.Background(), &corev1.ServiceAccount{}, ctrlruntimeclient.InNamespace(metav1.NamespaceSystem)); err != nil {
			t.Fatalf("failed to delete ServiceAccounts: %v", err)
		}
	}
	getSecret := func(t *testing.T, e *env, name string) *corev1.Secret {
		t.Helper()
		secret := &corev1.Secret{}
		if err := e.seedClient.Get(context.Background(), types.NamespacedName{Namespace: seedNamespace, Name: name}, secret); err != nil {
			t.Fatalf("failed to get Secret %s: %v", name, err)
		}
		return secret
	}
	setExpiration := func(value string) func(*testing.T, *env) {
		return func(t *testing.T, e *env) {
			t.Helper()
			for _, name := range secretNames {
				secret := getSecret(t, e, name)
				secret.Annotations = nil
				if value != "" {
					secret.Annotations = map[string]string{resources.KubeconfigTokenExpirationAnnotation: value}
				}
				if err := e.seedClient.Update(context.Background(), secret); err != nil {
					t.Fatalf("failed to update Secret %s: %v", name, err)
				}
			}
		}
	}

	// setup returns an environment in which both kubeconfigs have been issued.
	setup := func(t *testing.T, issuer string) *env {
		t.Helper()
		api := &tokenAPI{issuer: clusterURL}
		scheme := fake.NewScheme()
		e := &env{
			api: api,
			reconciler: &reconciler{
				Client: ctrlruntimefakeclient.NewClientBuilder().WithScheme(scheme).
					WithInterceptorFuncs(api.interceptorFuncs(func(ctrlruntimeclient.Object) error { return nil })).Build(),
				seedClient: ctrlruntimefakeclient.NewClientBuilder().WithScheme(scheme).Build(),
				namespace:  seedNamespace,
				log:        zap.NewNop().Sugar(),
			},
			data: reconcileData{
				caCert: ca,
				cluster: &kubermaticv1.Cluster{
					ObjectMeta: metav1.ObjectMeta{Name: "abcd1234"},
					Status:     kubermaticv1.ClusterStatus{Address: kubermaticv1.ClusterAddress{URL: clusterURL}},
				},
			},
		}
		if issuer != "" {
			api.issuer = issuer
			e.data.cluster.Spec.ServiceAccount = &kubermaticv1.ServiceAccountSettings{Issuer: issuer}
		}
		createServiceAccounts(t, e, "-uid")
		if err := e.reconcileSeedKubeconfigs(context.Background(), e.data); err != nil {
			t.Fatalf("reconcileSeedKubeconfigs() error = %v", err)
		}
		return e
	}

	testCases := []struct {
		name string
		// issuer is the issuer configured in the Cluster, if any.
		issuer string
		// modify changes the environment after the kubeconfigs were issued.
		modify          func(*testing.T, *env)
		expectURL       string
		expectErr       error
		expectNewAdmin  bool
		expectNewViewer bool
	}{
		{
			name:   "usable tokens are kept",
			modify: func(*testing.T, *env) {},
		},
		{
			name:      "tokens are kept if the cluster URL changes, but not the issuer",
			issuer:    customIssuer,
			modify:    func(_ *testing.T, e *env) { e.data.cluster.Status.Address.URL = newClusterURL },
			expectURL: newClusterURL,
		},
		{
			name: "tokens are replaced if the cluster URL is the issuer and changes",
			modify: func(_ *testing.T, e *env) {
				e.data.cluster.Status.Address.URL = newClusterURL
				e.api.issuer = newClusterURL
			},
			expectURL:       newClusterURL,
			expectNewAdmin:  true,
			expectNewViewer: true,
		},
		{
			name: "tokens of the previous issuer are replaced, even if still accepted",
			modify: func(_ *testing.T, e *env) {
				e.data.cluster.Spec.ServiceAccount = &kubermaticv1.ServiceAccountSettings{Issuer: customIssuer}
				e.api.issuer = customIssuer
			},
			expectNewAdmin:  true,
			expectNewViewer: true,
		},
		{
			name:   "tokens are kept outside of the renewal window",
			modify: setExpiration(time.Now().Add(kubeconfigTokenMinRemaining + time.Hour).UTC().Format(time.RFC3339)),
		},
		{
			name:            "tokens are renewed before they expire",
			modify:          setExpiration(time.Now().Add(kubeconfigTokenMinRemaining - time.Hour).UTC().Format(time.RFC3339)),
			expectNewAdmin:  true,
			expectNewViewer: true,
		},
		{
			name:            "tokens without expiration are replaced, like the static tokens of old KKP versions",
			modify:          setExpiration(""),
			expectNewAdmin:  true,
			expectNewViewer: true,
		},
		{
			name:            "tokens with invalid expiration are replaced",
			modify:          setExpiration("invalid"),
			expectNewAdmin:  true,
			expectNewViewer: true,
		},
		{
			name: "tokens rejected by the apiserver are replaced",
			modify: func(_ *testing.T, e *env) {
				delete(e.api.issued, fakeToken(resources.AdminKubeconfigServiceAccountName, 0, clusterURL))
			},
			expectNewAdmin:  true,
			expectNewViewer: false,
		},
		{
			name: "tokens of recreated ServiceAccounts are replaced, even if still accepted",
			modify: func(t *testing.T, e *env) {
				deleteServiceAccounts(t, e)
				createServiceAccounts(t, e, "-new-uid")
			},
			expectNewAdmin:  true,
			expectNewViewer: true,
		},
		{
			name:   "nothing is issued without ServiceAccounts",
			modify: deleteServiceAccounts,
		},
		{
			name:      "kubeconfigs are unchanged if the TokenReview fails",
			modify:    func(_ *testing.T, e *env) { e.api.reviewErr = errAPI },
			expectErr: errAPI,
		},
		{
			name: "a failing TokenRequest for the admin does not block the viewer",
			modify: func(t *testing.T, e *env) {
				setExpiration("")(t, e)
				e.api.requestErr = func(name string) error {
					if name == resources.AdminKubeconfigServiceAccountName {
						return errAPI
					}
					return nil
				}
			},
			expectErr:       errAPI,
			expectNewViewer: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			e := setup(t, tc.issuer)
			adminToken := fakeToken(resources.AdminKubeconfigServiceAccountName, 0, e.api.issuer)
			viewerToken := fakeToken(resources.ViewerKubeconfigServiceAccountName, 1, e.api.issuer)
			assertKubeconfigToken(t, e.seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, adminToken)
			assertKubeconfigToken(t, e.seedClient, seedNamespace, resources.ViewerKubeconfigSecretName, clusterURL, viewerToken)

			tc.modify(t, e)

			// The second reconciliation must not issue any more tokens.
			var issued int
			for i := range 2 {
				if err := e.reconcileSeedKubeconfigs(ctx, e.data); !errors.Is(err, tc.expectErr) {
					t.Fatalf("expected reconcileSeedKubeconfigs() to return %v, got %v", tc.expectErr, err)
				}
				if i == 0 {
					issued = len(e.api.issued)
				} else if len(e.api.issued) != issued {
					t.Errorf("expected no new tokens in the second reconciliation, got %d", len(e.api.issued)-issued)
				}
			}

			url := clusterURL
			if tc.expectURL != "" {
				url = tc.expectURL
			}
			for _, k := range []struct {
				secretName, oldToken string
				expectNew            bool
			}{
				{resources.AdminKubeconfigSecretName, adminToken, tc.expectNewAdmin},
				{resources.ViewerKubeconfigSecretName, viewerToken, tc.expectNewViewer},
			} {
				if !k.expectNew {
					assertKubeconfigToken(t, e.seedClient, seedNamespace, k.secretName, url, k.oldToken)
					continue
				}
				assertKubeconfigServer(t, e.seedClient, seedNamespace, k.secretName, url)
				token, expiration, ok := resources.GetKubeconfigToken(getSecret(t, e, k.secretName))
				if !ok || token == k.oldToken {
					t.Errorf("expected a new token in Secret %s", k.secretName)
				}
				if remaining := time.Until(expiration); remaining < kubeconfigTokenLifetime-time.Hour {
					t.Errorf("expected new token in Secret %s to be valid for %v, got %v", k.secretName, kubeconfigTokenLifetime, remaining)
				}
			}

			// The tokens must not be stored in the user cluster.
			userSecrets := &corev1.SecretList{}
			if err := e.List(ctx, userSecrets); err != nil {
				t.Fatalf("failed to list Secrets: %v", err)
			}
			if len(userSecrets.Items) != 0 {
				t.Errorf("expected no Secrets in the user cluster, got %d", len(userSecrets.Items))
			}
		})
	}

	t.Run("tokens are replaced once the apiserver uses the new issuer", func(t *testing.T) {
		ctx := context.Background()
		e := setup(t, "")
		e.data.cluster.Spec.ServiceAccount = &kubermaticv1.ServiceAccountSettings{Issuer: customIssuer}

		// An old apiserver pod still accepts the old tokens and issues new ones using the old issuer.
		if err := e.reconcileSeedKubeconfigs(ctx, e.data); err == nil {
			t.Fatal("expected reconcileSeedKubeconfigs() to return an error during the apiserver rollout")
		}
		assertKubeconfigToken(t, e.seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, fakeToken(resources.AdminKubeconfigServiceAccountName, 0, clusterURL))
		assertKubeconfigToken(t, e.seedClient, seedNamespace, resources.ViewerKubeconfigSecretName, clusterURL, fakeToken(resources.ViewerKubeconfigServiceAccountName, 1, clusterURL))

		// The apiserver has been rolled out.
		e.api.issuer = customIssuer
		issued := len(e.api.issued)
		if err := e.reconcileSeedKubeconfigs(ctx, e.data); err != nil {
			t.Fatalf("reconcileSeedKubeconfigs() error = %v", err)
		}
		assertKubeconfigToken(t, e.seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, fakeToken(resources.AdminKubeconfigServiceAccountName, issued, customIssuer))
		assertKubeconfigToken(t, e.seedClient, seedNamespace, resources.ViewerKubeconfigSecretName, clusterURL, fakeToken(resources.ViewerKubeconfigServiceAccountName, issued+1, customIssuer))
	})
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

	isKubeconfigServiceAccount := func(obj ctrlruntimeclient.Object) bool {
		_, ok := obj.(*corev1.ServiceAccount)
		return ok && (obj.GetName() == resources.AdminKubeconfigServiceAccountName || obj.GetName() == resources.ViewerKubeconfigServiceAccountName)
	}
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

	setup := func(t *testing.T, create func(ctrlruntimeclient.Object) error) *reconciler {
		t.Helper()

		scheme := fake.NewScheme()
		if err := apiregistrationv1.AddToScheme(scheme); err != nil {
			t.Fatalf("failed to add apiregistration API to scheme: %v", err)
		}

		api := &tokenAPI{issuer: clusterURL}
		userClient := ctrlruntimefakeclient.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(api.interceptorFuncs(create)).Build()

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
			if isKubeconfigServiceAccount(obj) || isKubeconfigBinding(obj) {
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
		assertKubeconfigToken(t, r.seedClient, seedNamespace, resources.AdminKubeconfigSecretName, clusterURL, fakeToken(resources.AdminKubeconfigServiceAccountName, 0, clusterURL))
		assertKubeconfigToken(t, r.seedClient, seedNamespace, resources.ViewerKubeconfigSecretName, clusterURL, fakeToken(resources.ViewerKubeconfigServiceAccountName, 1, clusterURL))
	})

	t.Run("kubeconfig resources are rejected", func(t *testing.T) {
		errOther := errors.New("denied by another webhook")
		r := setup(t, func(obj ctrlruntimeclient.Object) error {
			if isKubeconfigServiceAccount(obj) || isKubeconfigBinding(obj) {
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

// assertKubeconfigToken checks that the kubeconfig Secret exists and uses the expected server and token.
func assertKubeconfigToken(t *testing.T, client ctrlruntimeclient.Client, namespace, name, server, expectedToken string) {
	t.Helper()

	if got := assertKubeconfigServer(t, client, namespace, name, server); got != expectedToken {
		t.Errorf("expected token %q in Secret %s/%s, got %q", expectedToken, namespace, name, got)
	}
}

// assertKubeconfigServer checks that the kubeconfig Secret exists and uses the expected server. It returns
// the token.
func assertKubeconfigServer(t *testing.T, client ctrlruntimeclient.Client, namespace, name, server string) string {
	t.Helper()

	key := types.NamespacedName{Namespace: namespace, Name: name}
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
	return config.AuthInfos[kubeContext.AuthInfo].Token
}
