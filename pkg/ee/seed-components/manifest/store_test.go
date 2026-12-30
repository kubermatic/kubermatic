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

package manifest

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestListOfDeletedSecrets(t *testing.T) {
	testCases := []struct {
		name          string
		modify        func(*corev1.Secret)
		deleted       bool
		expectSecret  bool
		expectProblem bool
	}{
		{
			name:         "manifest of KKP is created again",
			deleted:      true,
			expectSecret: true,
		},
		{
			name:    "manifest of somebody else goes away",
			modify:  func(s *corev1.Secret) { s.Data[secretKey] = []byte("changed") },
			deleted: true,
		},
		{
			name:          "manifest of somebody else is a problem until it is deleted",
			modify:        func(s *corev1.Secret) { s.Data[secretKey] = []byte("changed") },
			expectSecret:  true,
			expectProblem: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			object := &unstructured.Unstructured{}
			object.SetAPIVersion("v1")
			object.SetKind("ConfigMap")
			object.SetName("own")
			secret, err := NewSecret("server", "kubermatic", []*unstructured.Unstructured{object})
			if err != nil {
				t.Fatalf("Failed to create Secret: %v", err)
			}
			if tc.modify != nil {
				tc.modify(secret)
			}

			client := ctrlruntimefakeclient.NewClientBuilder().WithObjects(secret).Build()
			if tc.deleted {
				if err := client.Delete(t.Context(), secret); err != nil {
					t.Fatalf("Failed to delete Secret: %v", err)
				}
			}

			// the second result shows that the first call left a stable state
			for range 2 {
				saved, err := List(t.Context(), client, "server", "kubermatic", true)
				if err != nil {
					t.Fatalf("Failed to list Secrets: %v", err)
				}
				if !tc.expectSecret {
					if len(saved) > 0 {
						t.Fatalf("Expected no manifest, but got %+v", saved)
					}
					continue
				}
				if len(saved) != 1 || saved[0].Secret.DeletionTimestamp != nil || (saved[0].Err != nil) != tc.expectProblem {
					t.Fatalf("Unexpected manifests: %+v", saved)
				}
				if !tc.expectProblem && (len(saved[0].Objects) != 1 || saved[0].Objects[0].GetName() != "own") {
					t.Fatalf("Expected the object of the manifest, but got %+v", saved[0].Objects)
				}
			}
		})
	}
}

func TestManifestRecoveryAfterCreateFailure(t *testing.T) {
	ctx := t.Context()
	objects, err := Parse([]byte(`apiVersion: v1
kind: ConfigMap
metadata: {name: owned, namespace: server}
`))
	require.NoError(t, err)
	secret, err := NewSecret("server", "kubermatic", objects)
	require.NoError(t, err)
	deny := true
	client := ctrlruntimefakeclient.NewClientBuilder().WithObjects(secret).WithInterceptorFuncs(interceptor.Funcs{
		Create: func(ctx context.Context, c ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
			if deny && obj.GetName() == secret.Name {
				return errors.New("admission refused creation")
			}
			return c.Create(ctx, obj, opts...)
		},
	}).Build()
	require.NoError(t, client.Delete(ctx, secret))
	_, err = List(ctx, client, "server", "kubermatic", true)
	require.ErrorContains(t, err, "admission refused")
	deny = false
	saved, err := List(ctx, client, "server", "kubermatic", true)
	require.NoError(t, err)
	require.Len(t, saved, 1)
	require.Equal(t, secret.Name, saved[0].Secret.Name)
	require.Equal(t, secret.Data, saved[0].Secret.Data)
	secrets := &corev1.SecretList{}
	require.NoError(t, client.List(ctx, secrets))
	require.Len(t, secrets.Items, 1)
}

func TestSaveWithOldCache(t *testing.T) {
	newManifest := func(uid types.UID) *corev1.Secret {
		secret, err := NewSecret("server", "kubermatic", nil)
		require.NoError(t, err)
		secret.UID = uid
		return secret
	}

	testCases := []struct {
		name   string
		live   *corev1.Secret
		cached *corev1.Secret
	}{
		{
			name:   "cache still has the deleted Secret",
			cached: newManifest("deleted"),
		},
		{
			name: "cache does not have the Secret yet",
			live: newManifest("live"),
		},
		{
			name:   "cache has an older Secret with the same name",
			live:   newManifest("live"),
			cached: newManifest("deleted"),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			builder := ctrlruntimefakeclient.NewClientBuilder()
			if tc.live != nil {
				builder = builder.WithObjects(tc.live)
			}
			live := builder.Build()

			// the cache is old for the first two reads
			reads := 0
			cached := interceptor.NewClient(live, interceptor.Funcs{
				Create: func(ctx context.Context, c ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
					obj.SetUID("created")
					return c.Create(ctx, obj, opts...)
				},
				Get: func(ctx context.Context, c ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
					reads++
					if reads > 2 {
						return c.Get(ctx, key, obj, opts...)
					}
					if tc.cached == nil {
						return apierrors.NewNotFound(corev1.Resource("secrets"), key.Name)
					}
					tc.cached.DeepCopyInto(obj.(*corev1.Secret))
					return nil
				},
			})

			secret := newManifest("")
			require.NoError(t, Save(ctx, cached, live, secret))

			key := ctrlruntimeclient.ObjectKeyFromObject(secret)
			inAPI, inCache := &corev1.Secret{}, &corev1.Secret{}
			require.NoError(t, live.Get(ctx, key, inAPI))
			require.Equal(t, 3, reads, "Save should wait for the cache")
			require.NoError(t, cached.Get(ctx, key, inCache))
			require.Equal(t, inAPI.UID, inCache.UID)
		})
	}
}
