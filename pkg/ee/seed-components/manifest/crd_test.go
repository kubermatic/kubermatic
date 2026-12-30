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
	"reflect"
	"slices"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/yaml"
)

func crdWithSchema(t *testing.T, version, schema string) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()

	props := &apiextensionsv1.JSONSchemaProps{}
	if err := yaml.UnmarshalStrict([]byte(schema), props); err != nil {
		t.Fatalf("Failed to parse schema: %v", err)
	}

	crd := &apiextensionsv1.CustomResourceDefinition{}
	crd.Spec.Versions = []apiextensionsv1.CustomResourceDefinitionVersion{{
		Name:   version,
		Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: props},
	}}

	return crd
}

func TestCRDReconcilerDoesNotNarrowExistingSchema(t *testing.T) {
	wanted := crdWithSchema(t, "v1", `properties: {phase: {type: string, enum: [Done]}}`)
	wanted.Name = "widgets.example.com"
	notReplaced := map[string][]string{}
	_, reconcile := crdReconciler("example", wanted, notReplaced)()

	existing := crdWithSchema(t, "v1", `properties: {phase: {type: string}}`)
	existing.Name = wanted.Name
	before := existing.DeepCopy()
	got, err := reconcile(existing)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, before) {
		t.Fatal("Reconciliation changed a CRD that allows unrestricted phase values")
	}
	if lost := notReplaced[wanted.Name]; !slices.Equal(lost, []string{"v1: .phase (unrestricted values)"}) {
		t.Fatalf("Expected the new restriction on phase to be reported, but got %q", lost)
	}
}

func TestLostByReplacing(t *testing.T) {
	const base = `
properties:
  phase: {type: string, enum: [New, Done]}
  hooks:
    type: array
    items: {type: object, properties: {name: {type: string}}}
  labels:
    type: object
    additionalProperties: {type: object, properties: {value: {type: string}}}
`

	testCases := []struct {
		name     string
		existing string
		version  string
		expected []string
	}{
		{
			name:     "same CRD",
			existing: base,
		},
		{
			name:     "existing CRD has less",
			existing: `properties: {phase: {type: string, enum: [New]}}`,
		},
		{
			name:     "existing CRD has another field",
			existing: `properties: {queue: {type: integer}}`,
			expected: []string{"v1: .queue"},
		},
		{
			name:     "an enum would restrict an unrestricted field",
			existing: `properties: {phase: {type: string}}`,
			expected: []string{"v1: .phase (unrestricted values)"},
		},
		{
			name:     "existing CRD has another field in a list",
			existing: `properties: {hooks: {type: array, items: {type: object, properties: {timeout: {type: string}}}}}`,
			expected: []string{"v1: .hooks[].timeout"},
		},
		{
			name:     "existing CRD has another field in a map",
			existing: `properties: {labels: {type: object, additionalProperties: {type: object, properties: {color: {type: string}}}}}`,
			expected: []string{"v1: .labels[].color"},
		},
		{
			name:     "existing CRD has another value",
			existing: `properties: {phase: {type: string, enum: [New, Queued]}}`,
			expected: []string{`v1: .phase="Queued"`},
		},
		{
			name:     "existing CRD accepts all fields",
			existing: `properties: {hooks: {type: array, items: {type: object, x-kubernetes-preserve-unknown-fields: true}}}`,
			expected: []string{"v1: .hooks[].*"},
		},
		{
			name:     "existing CRD has another version",
			existing: base,
			version:  "v2",
			expected: []string{"v2"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			version := tc.version
			if version == "" {
				version = "v1"
			}

			lost := lostByReplacing(crdWithSchema(t, version, tc.existing), crdWithSchema(t, "v1", base))
			if !slices.Equal(lost, tc.expected) {
				t.Fatalf("Expected %q, but got %q", tc.expected, lost)
			}
		})
	}
}

func TestLostByReplacingWithOpenSchema(t *testing.T) {
	existing := crdWithSchema(t, "v1", `properties: {queue: {type: integer}}`)
	wanted := crdWithSchema(t, "v1", `{}`)
	wanted.Spec.Versions[0].Schema.OpenAPIV3Schema.XPreserveUnknownFields = ptr.To(true)

	if lost := lostByReplacing(existing, wanted); len(lost) > 0 {
		t.Fatalf("A CRD that accepts all fields cannot lose one, but got %q", lost)
	}

	existing = crdWithSchema(t, "v1", `properties: {phase: {type: string}, queue: {type: integer}}`)
	wanted = crdWithSchema(t, "v1", `
x-kubernetes-preserve-unknown-fields: true
properties:
  phase: {type: string, enum: [Done]}
`)
	if lost := lostByReplacing(existing, wanted); !slices.Equal(lost, []string{"v1: .phase (unrestricted values)"}) {
		t.Fatalf("Expected only the new restriction on phase, but got %q", lost)
	}
}
