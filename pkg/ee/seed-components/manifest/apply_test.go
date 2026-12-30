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
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestErrorsDoNotContainValues(t *testing.T) {
	const password = "very-secret-value"

	apiError := apierrors.NewInvalid(corev1.SchemeGroupVersion.WithKind("Secret").GroupKind(), "keys", field.ErrorList{
		field.Invalid(field.NewPath("data", "cloud"), password, "must not contain "+password),
	})
	client := ctrlruntimefakeclient.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		Apply: func(context.Context, ctrlruntimeclient.WithWatch, runtime.ApplyConfiguration, ...ctrlruntimeclient.ApplyOption) error {
			return apiError
		},
		Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
			return apiError
		},
	}).Build()

	secret := &unstructured.Unstructured{}
	secret.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Secret"))
	secret.SetNamespace("example")
	secret.SetName("keys")

	_, applyErr := Owner("server").Apply(t.Context(), client, []*unstructured.Unstructured{secret})
	saveErr := Save(t.Context(), client, client, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: "kubermatic", Name: "manifest"}})

	for name, err := range map[string]error{"example/keys": applyErr, "kubermatic/manifest": saveErr} {
		if err == nil {
			t.Fatalf("Expected an error for %s", name)
		}
		for _, expected := range []string{name, "Invalid", "data.cloud"} {
			if !strings.Contains(err.Error(), expected) {
				t.Errorf("Expected error to contain %q: %v", expected, err)
			}
		}
		if strings.Contains(err.Error(), password) {
			t.Errorf("Error contains the value: %v", err)
		}
	}
}

func TestStopsPods(t *testing.T) {
	deployment := func(replicas int64, image string) *unstructured.Unstructured {
		object := &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{
				"replicas": replicas,
				"template": map[string]any{"spec": map[string]any{"containers": []any{
					map[string]any{"name": "main", "image": image},
				}}},
			},
		}}
		object.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind("Deployment"))
		object.SetNamespace("example")
		object.SetName("server")

		return object
	}

	testCases := []struct {
		name     string
		wanted   []*unstructured.Unstructured
		expected bool
	}{
		{name: "same Deployment", wanted: []*unstructured.Unstructured{deployment(1, "server:v1")}},
		{name: "more replicas", wanted: []*unstructured.Unstructured{deployment(2, "server:v1")}},
		{name: "no replicas", wanted: []*unstructured.Unstructured{deployment(0, "server:v1")}, expected: true},
		{name: "another image", wanted: []*unstructured.Unstructured{deployment(1, "server:v2")}, expected: true},
		{name: "Deployment is gone", expected: true},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			current := deployment(1, "server:v1")
			client := ctrlruntimefakeclient.NewClientBuilder().WithReturnManagedFields().Build()
			if _, err := Owner("server").Apply(t.Context(), client, []*unstructured.Unstructured{current}); err != nil {
				t.Fatalf("Failed to create Deployment: %v", err)
			}

			stops, err := Owner("server").StopsPods(t.Context(), client, []Saved{{Objects: []*unstructured.Unstructured{current}}}, tc.wanted)
			if err != nil {
				t.Fatalf("Failed to compare Pods: %v", err)
			}
			if stops != tc.expected {
				t.Fatalf("Expected %v, but got %v", tc.expected, stops)
			}
		})
	}
}

func TestInstalledVersionAfterInterruptedApply(t *testing.T) {
	objects, err := Parse([]byte(`apiVersion: apps/v1
kind: Deployment
metadata: {name: custom, namespace: example}
spec:
  template:
    spec:
      containers: [{name: main, image: server:v2.0.0}]
`))
	if err != nil {
		t.Fatal(err)
	}
	server := ContainerRef{Kind: deploymentKind, Name: "server", Container: "main"}
	client := ctrlruntimefakeclient.NewClientBuilder().WithReturnManagedFields().Build()
	if err := client.Create(t.Context(), objects[0].DeepCopy()); err != nil {
		t.Fatal(err)
	}
	if version, err := Owner("server").InstalledVersion(t.Context(), client, server, objects, "example"); err != nil || version != "" {
		t.Fatalf("Expected no installed version for an unrelated Deployment, got %q, %v", version, err)
	}
	if _, err := Owner("server").Apply(t.Context(), client, objects); err != nil {
		t.Fatal(err)
	}
	if version, err := Owner("other").InstalledVersion(t.Context(), client, server, objects, "example"); err != nil || version != "" {
		t.Fatalf("Expected no installed version for another component, got %q, %v", version, err)
	}
	if version, err := Owner("server").InstalledVersion(t.Context(), client, server, objects, "example"); err != nil || version != "v2.0.0" {
		t.Fatalf("Expected the applied version, got %q, %v", version, err)
	}
}

func TestOwnership(t *testing.T) {
	for _, tc := range []struct {
		name     string
		kind     schema.GroupKind
		change   func(*unstructured.Unstructured)
		conflict bool
	}{
		{name: "same object", conflict: true},
		{name: "different values", change: func(u *unstructured.Unstructured) { u.SetLabels(map[string]string{"version": "2"}) }, conflict: true},
		{name: "different API version", change: func(u *unstructured.Unstructured) { u.SetAPIVersion("v2") }, conflict: true},
		{name: "different group", change: func(u *unstructured.Unstructured) { u.SetAPIVersion("example.com/v1") }},
		{name: "different kind", change: func(u *unstructured.Unstructured) { u.SetKind("Secret") }},
		{name: "different namespace", change: func(u *unstructured.Unstructured) { u.SetNamespace("other") }},
		{name: "reference only", change: func(u *unstructured.Unstructured) {
			u.SetName("other")
			u.SetAnnotations(map[string]string{"config": "shared"})
		}},
		{name: "namespace", kind: namespaceKind},
		{name: "CRD", kind: crdKind},
	} {
		t.Run(tc.name, func(t *testing.T) {
			object := &unstructured.Unstructured{}
			if tc.kind.Empty() {
				tc.kind = corev1.SchemeGroupVersion.WithKind("ConfigMap").GroupKind()
				object.SetNamespace("server")
			}
			object.SetGroupVersionKind(tc.kind.WithVersion("v1"))
			object.SetName("shared")
			other := object.DeepCopy()
			if tc.change != nil {
				tc.change(other)
			}
			objects := []*unstructured.Unstructured{other, other}
			ownership := NewOwnership()
			ownership.Add("alpha", []Saved{{Objects: []*unstructured.Unstructured{object}}}, nil, nil, false)
			ownership.Add("beta", nil, objects, []schema.GroupKind{other.GroupVersionKind().GroupKind()}, false)
			conflict, err := ownership.Conflict(t.Context(), nil, "beta", objects)
			require.NoError(t, err)
			require.Equal(t, tc.conflict, conflict != "")
		})
	}
}

func TestUnreadableInventory(t *testing.T) {
	ctx := t.Context()
	client := ctrlruntimefakeclient.NewClientBuilder().WithReturnManagedFields().Build()
	objects, err := Parse([]byte(configMap + "shared\n  namespace: alpha\n"))
	require.NoError(t, err)
	_, err = Owner("alpha").Apply(ctx, client, objects)
	require.NoError(t, err)
	ownership := NewOwnership()
	ownership.Add("alpha", []Saved{{Err: errors.New("invalid inventory")}}, nil, nil, false)
	ownership.Add("beta", nil, objects, nil, false)
	conflict, err := ownership.Conflict(ctx, client, "beta", objects)
	require.NoError(t, err)
	require.Contains(t, conflict, "alpha")
}
