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
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func parseTable(t *testing.T, content string) map[string]any {
	t.Helper()

	values, err := ParseValues([]byte(content))
	if err != nil {
		t.Fatalf("Failed to parse values: %v", err)
	}

	return values
}

func TestMerge(t *testing.T) {
	const password = "very-secret-value"

	values := &Values{
		Defaults: parseTable(t, `{level: info, image: {repository: example.com, tag: v1}, app: {}}`),
		Lists: []ListAddition{
			{Path: "app.plugins", Entries: []any{map[string]any{"name": "a", "image": "kkp"}}, Replaceable: true},
			{Path: "app.locations", Entries: []any{map[string]any{"name": "default", "bucket": "kkp"}}, DefaultName: "default"},
		},
		Required: parseTable(t, `{rbac: {create: true}}`),
	}

	testCases := []struct {
		name          string
		custom        string
		expected      string
		expectedError string
	}{
		{
			name:     "no values",
			expected: `{level: info, image: {repository: example.com, tag: v1}, app: {plugins: [{name: a, image: kkp}], locations: [{name: default, bucket: kkp}]}, rbac: {create: true}}`,
		},
		{
			name:     "customer wins against defaults, and loses against required values",
			custom:   `{level: null, image: {tag: v2}, rbac: {create: false, other: x}}`,
			expected: `{level: null, image: {repository: example.com, tag: v2}, app: {plugins: [{name: a, image: kkp}], locations: [{name: default, bucket: kkp}]}, rbac: {create: true, other: x}}`,
		},
		{
			name:     "null does not remove a table of KKP",
			custom:   `{image: null, app: {plugins: null}}`,
			expected: `{level: info, image: {repository: example.com, tag: v1}, app: {plugins: [{name: a, image: kkp}], locations: [{name: default, bucket: kkp}]}, rbac: {create: true}}`,
		},
		{
			name:     "lists are joined",
			custom:   `{app: {plugins: [{name: b}, {name: a, image: own}], locations: [{name: second}]}}`,
			expected: `{level: info, image: {repository: example.com, tag: v1}, app: {plugins: [{name: b}, {name: a, image: own}], locations: [{name: default, bucket: kkp}, {name: second}]}, rbac: {create: true}}`,
		},
		{
			name:          "entry without a name gets the default name",
			custom:        `{app: {locations: [{bucket: ` + password + `}]}}`,
			expectedError: "app.locations must not contain an entry with the name default",
		},
		{
			name:          "text instead of a table",
			custom:        `{image: ` + password + `}`,
			expectedError: "image must be a table",
		},
		{
			name:          "multiple invalid tables report the first key in sorted order",
			custom:        `{image: invalid, app: invalid}`,
			expectedError: "app must be a table",
		},
		{
			name:          "text instead of a list",
			custom:        `{app: {plugins: ` + password + `}}`,
			expectedError: "app.plugins must be a list",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			merged, err := values.Merge(parseTable(t, tc.custom))
			if tc.expectedError != "" {
				if err == nil || !strings.Contains(err.Error(), tc.expectedError) || strings.Contains(err.Error(), password) {
					t.Fatalf("Expected error %q without the value, but got: %v", tc.expectedError, err)
				}
				return
			}
			if err != nil {
				t.Fatalf("Failed to merge values: %v", err)
			}

			// compare the text, so the Go types of the numbers and lists do not matter
			encoded, err := yaml.Marshal(merged)
			if err != nil {
				t.Fatalf("Failed to encode values: %v", err)
			}
			if current, expected := parseTable(t, string(encoded)), parseTable(t, tc.expected); !reflect.DeepEqual(current, expected) {
				t.Fatalf("Expected %v, but got %v", expected, current)
			}
		})
	}
}

func TestParseErrorsDoNotContainValues(t *testing.T) {
	const password = "very-secret-value"

	_, valuesErr := ParseValues([]byte("a: b\nkey: {" + password + "\n"))
	_, listErr := ParseValues([]byte("- " + password))
	_, manifestErr := Parse([]byte("a: b\nkey: {" + password + "\n"))
	_, objectErr := Parse([]byte("kind: " + password))

	for _, err := range []error{valuesErr, listErr, manifestErr, objectErr} {
		if err == nil || strings.Contains(err.Error(), password) {
			t.Errorf("Expected an error without the value, but got: %v", err)
		}
	}
	if !strings.Contains(valuesErr.Error(), "line ") {
		t.Errorf("Expected the line of the mistake, but got: %v", valuesErr)
	}
}

func TestSafeRenderError(t *testing.T) {
	const password = "very-secret-value"

	ch := &chart.Chart{
		Metadata:  &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "test", Version: "1.0.0"},
		Templates: []*chart.File{{Name: "templates/a.yaml", Data: []byte("\n{{ tpl .Values.key . }}")}},
	}
	_, err := Render(ch, "release", "namespace", map[string]any{"key": "{{ " + password}, chartutil.DefaultCapabilities)
	if err == nil {
		t.Fatal("Expected an error")
	}
	if !strings.Contains(err.Error(), password) {
		t.Fatalf("Helm does not quote values anymore, so SafeRenderError is not needed: %v", err)
	}

	safe := SafeRenderError(err).Error()
	if strings.Contains(safe, password) || !strings.Contains(safe, "templates/a.yaml:2") {
		t.Fatalf("Expected the place in the chart without the value, but got: %s", safe)
	}
	if safe := SafeRenderError(errors.New(password)).Error(); strings.Contains(safe, password) {
		t.Fatalf("Expected no value, but got: %s", safe)
	}
}

func TestParseList(t *testing.T) {
	objects, err := Parse([]byte(`
apiVersion: v1
kind: List
items:
- {apiVersion: v1, kind: Namespace, metadata: {name: a}}
- {apiVersion: v1, kind: ConfigMap, metadata: {name: b}}
---
{apiVersion: v1, kind: ConfigMap, metadata: {name: c}}
`))
	if err != nil {
		t.Fatalf("Failed to parse manifest: %v", err)
	}

	var names []string
	for _, object := range objects {
		names = append(names, object.GetKind()+" "+object.GetName())
	}
	if expected := []string{"Namespace a", "ConfigMap b", "ConfigMap c"}; !slices.Equal(names, expected) {
		t.Fatalf("Expected %v, but got %v", expected, names)
	}

	if _, err := Parse([]byte("{apiVersion: v1, kind: List, items: [{apiVersion: v1, kind: ConfigMap}]}")); err == nil {
		t.Fatal("Expected an error for an item without a name")
	}
}

func TestVersion(t *testing.T) {
	server := ContainerRef{Kind: appsv1.SchemeGroupVersion.WithKind("Deployment").GroupKind(), Name: "server", Container: "main"}

	testCases := map[string]string{
		"example.com:5000/server:v1.2.3":                            "v1.2.3",
		"server:v1@sha256:" + strings.Repeat("a", 64):               "v1",
		"example.com:5000/server@sha256:" + strings.Repeat("a", 64): "",
		"example.com:5000/server":                                   "",
		"":                                                          "",
	}
	for image, expected := range testCases {
		deployment := &unstructured.Unstructured{Object: map[string]any{
			"spec": map[string]any{"template": map[string]any{"spec": map[string]any{"containers": []any{
				map[string]any{"name": "sidecar", "image": "sidecar:v9"},
				map[string]any{"name": "main", "image": image},
			}}}},
		}}
		deployment.SetGroupVersionKind(appsv1.SchemeGroupVersion.WithKind("Deployment"))
		deployment.SetName("server")

		if version := server.Version([]*unstructured.Unstructured{deployment}, "example"); version != expected {
			t.Errorf("Expected version %q for image %q, but got %q", expected, image, version)
		}
	}
	if version := server.Version(nil, "example"); version != "" {
		t.Errorf("Expected no version without a Deployment, but got %q", version)
	}
}

func TestIsOlder(t *testing.T) {
	older := [][2]string{{"v1.17.1", "v1.18.0"}, {"v1.9.0", "v1.10.0"}}
	notOlder := [][2]string{{"v1.17.1", "v1.17.1"}, {"v1.18.0", "v1.17.1"}, {"v1.17.1", "main"}, {"main", "v1.17.1"}, {"v1.17.1", ""}}

	for _, versions := range slices.Concat(older, notOlder) {
		if expected := slices.Contains(older, versions); IsOlder(versions[0], versions[1]) != expected {
			t.Errorf("Expected IsOlder(%q, %q) to be %v", versions[0], versions[1], expected)
		}
	}
}
