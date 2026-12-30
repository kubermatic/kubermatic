//go:build ee && integration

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

package seedcomponents

import (
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"helm.sh/helm/v3/pkg/chartutil"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"

	appsv1 "k8s.io/api/apps/v1"
	"k8s.io/apiextensions-apiserver/pkg/apihelpers"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

func exampleCRD(t *testing.T) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	b, err := os.ReadFile("testdata/example/crds/widgets.yaml")
	require.NoError(t, err)
	crd := &apiextensionsv1.CustomResourceDefinition{}
	require.NoError(t, yaml.Unmarshal(b, crd))
	return crd
}

func (f *componentTest) establishedCRD(t *testing.T, key ctrlruntimeclient.ObjectKey) *apiextensionsv1.CustomResourceDefinition {
	t.Helper()
	current := &apiextensionsv1.CustomResourceDefinition{}
	require.NoError(t, f.cluster.Get(t.Context(), key, current))
	require.True(t, apihelpers.IsCRDConditionTrue(current, apiextensionsv1.Established))
	return current
}

func TestComponentCRDs(t *testing.T) {
	f := newComponentTest(t)
	ctx := t.Context()
	c, override := componentWithManifest(t, f.master, "example", update)
	f.r.components[0] = c
	crd := exampleCRD(t)
	key := ctrlruntimeclient.ObjectKeyFromObject(crd)

	closed := apiextensionsv1.JSONSchemaProps{Type: "object"}
	open := apiextensionsv1.JSONSchemaProps{Type: "object", XPreserveUnknownFields: ptr.To(true)}
	nullable := open
	nullable.Nullable = true
	props := map[string]apiextensionsv1.JSONSchemaProps{
		"options":  {Type: "object", AdditionalProperties: &apiextensionsv1.JSONSchemaPropsOrBool{Allows: true, Schema: &apiextensionsv1.JSONSchemaProps{Type: "string"}}},
		"value":    {Type: "string"},
		"nullable": {Type: "string", Nullable: true},
		"open":     open,
		"map":      open,
		"any":      {Type: "object", XPreserveUnknownFields: ptr.To(true), AdditionalProperties: &apiextensionsv1.JSONSchemaPropsOrBool{Allows: true}},
		"bare":     {Type: "object", AdditionalProperties: &apiextensionsv1.JSONSchemaPropsOrBool{Allows: true}},
		"typedMap": {Type: "object", XPreserveUnknownFields: ptr.To(true), AdditionalProperties: &apiextensionsv1.JSONSchemaPropsOrBool{Allows: true, Schema: &nullable}},
		"plainMap": {Type: "object", AdditionalProperties: &apiextensionsv1.JSONSchemaPropsOrBool{Allows: true, Schema: &nullable}},
		"list":     {XPreserveUnknownFields: ptr.To(true)},
		"typed":    {Type: "array", XPreserveUnknownFields: ptr.To(true), Items: &apiextensionsv1.JSONSchemaPropsOrArray{Schema: &closed}},
	}
	crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties = props
	setCRD := func(t *testing.T, desired *apiextensionsv1.CustomResourceDefinition) {
		t.Helper()
		raw, err := yaml.Marshal(desired)
		require.NoError(t, err)
		override.Data[manifestsKey] = append(raw, update...)
		require.NoError(t, f.master.Update(ctx, override))
	}
	setCRD(t, crd)
	f.install(t)
	current := f.establishedCRD(t, key)
	for _, name := range []string{"any", "bare", "typedMap", "plainMap"} {
		require.Equal(t, props[name], current.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties[name])
	}
	require.NoError(t, f.run(t))
	for _, warning := range f.seed.Status.Components[c.Name].Warnings {
		require.NotEqual(t, kubermaticv1.SeedComponentCRDNotReplaced, warning.Reason)
	}
	server := &appsv1.Deployment{}
	require.NoError(t, f.cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}, server))
	record := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "example.com/v1", "kind": "Widget",
		"metadata": map[string]any{"name": "kept", "namespace": c.Namespace},
		"options":  map[string]any{"key": "kept"},
		"value":    "text",
		"nullable": nil,
		"open":     map[string]any{"extra": map[string]any{"saved": "kept"}, "present": nil},
		"map":      map[string]any{"present": nil},
		"any":      map[string]any{"present": nil},
		"bare":     map[string]any{"present": nil},
		"typedMap": map[string]any{"present": nil},
		"plainMap": map[string]any{"present": nil},
		"list":     []any{map[string]any{"extra": map[string]any{"saved": "kept"}}},
		"typed":    []any{map[string]any{"extra": map[string]any{"saved": "kept"}}},
	}}
	require.NoError(t, f.cluster.Create(ctx, record))
	version := current.ResourceVersion
	checkData := func(t *testing.T) {
		t.Helper()
		require.NoError(t, f.cluster.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(record), record))
		require.Equal(t, map[string]any{"key": "kept"}, record.Object["options"])
		require.Equal(t, "text", record.Object["value"])
		require.Contains(t, record.Object, "nullable")
		require.Nil(t, record.Object["nullable"])
		require.Equal(t, map[string]any{"extra": map[string]any{"saved": "kept"}, "present": nil}, record.Object["open"])
		for _, name := range []string{"map", "any", "bare", "typedMap", "plainMap"} {
			require.Equal(t, map[string]any{"present": nil}, record.Object[name], name)
		}
		require.Equal(t, []any{map[string]any{"extra": map[string]any{"saved": "kept"}}}, record.Object["list"])
		require.Equal(t, []any{map[string]any{"extra": map[string]any{"saved": "kept"}}}, record.Object["typed"])
	}
	checkData(t)
	closedChild := apiextensionsv1.JSONSchemaProps{Type: "object", Nullable: true}
	property := open
	property.Properties = map[string]apiextensionsv1.JSONSchemaProps{"extra": closedChild}
	values := open
	values.AdditionalProperties = &apiextensionsv1.JSONSchemaPropsOrBool{Allows: true, Schema: &closedChild}
	items := props["typed"]
	items.Items = &apiextensionsv1.JSONSchemaPropsOrArray{Schema: &property}
	field := open
	field.Properties = map[string]apiextensionsv1.JSONSchemaProps{"present": open}
	entries := open
	entries.AdditionalProperties = &apiextensionsv1.JSONSchemaPropsOrBool{Allows: true, Schema: &open}
	bareEntries := entries
	bareEntries.XPreserveUnknownFields = nil
	for _, tc := range []struct {
		field, path string
		wanted      apiextensionsv1.JSONSchemaProps
	}{
		{"options", "options", closed},
		{"value", "value", apiextensionsv1.JSONSchemaProps{Type: "integer"}},
		{"open", "open.extra", property},
		{"open", "open[]", values},
		{"list", "list[]", items},
		{"typed", "typed[]", items},
		{"nullable", "nullable", apiextensionsv1.JSONSchemaProps{Type: "string"}},
		{"open", "open.present", field},
		{"map", "map[]", entries},
		{"any", "any[]", entries},
		{"bare", "bare[]", bareEntries},
		{"bare", "bare.present", field},
		{"typedMap", "typedMap.present", field},
		{"plainMap", "plainMap.present", field},
	} {
		t.Run(tc.path, func(t *testing.T) {
			candidate := crd.DeepCopy()
			candidate.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties[tc.field] = tc.wanted
			setCRD(t, candidate)
			require.NoError(t, f.run(t))
			require.NoError(t, f.cluster.Get(ctx, key, current))
			assert.Equal(t, version, current.ResourceVersion)
			checkData(t)
			warnings := f.seed.Status.Components[c.Name].Warnings
			require.NotEmpty(t, warnings)
			require.Contains(t, warnings[0].Message, tc.path)
			require.Equal(t, kubermaticv1.SeedComponentCRDNotReplaced, warnings[0].Reason)
		})
	}

	t.Run("invalid custom CRD", func(t *testing.T) {
		candidate := crd.DeepCopy()
		candidate.Spec.Scope = "private-marker"
		setCRD(t, candidate)
		require.Error(t, f.run(t))
		msg := f.seed.Status.Conditions[c.ReadyCondition].Message
		require.NotContains(t, msg, "private-marker")
		require.Contains(t, msg, manifestsKey)
		require.Contains(t, msg, override.Name)
		require.Contains(t, msg, "spec.scope: FieldValueInvalid, spec.scope: FieldValueNotSupported")
	})

	field.Properties = map[string]apiextensionsv1.JSONSchemaProps{"extra": nullable, "present": nullable, "absent": nullable}
	entries.AdditionalProperties.Schema = &nullable
	props["open"] = field
	props["map"] = entries
	props["any"] = entries
	props["bare"] = bareEntries
	props["list"] = props["typed"]
	setCRD(t, crd)
	require.NoError(t, f.run(t))
	require.NoError(t, f.cluster.Get(ctx, key, current))
	applied := current.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties
	require.Equal(t, field.Properties, applied["open"].Properties)
	for _, name := range []string{"map", "any", "bare"} {
		require.Equal(t, props[name], applied[name], name)
	}
	require.Equal(t, "array", applied["list"].Type)
	checkData(t)
	record.SetLabels(map[string]string{"changed": "true"})
	require.NoError(t, f.cluster.Update(ctx, record))
	checkData(t)

	override.Data[manifestsKey] = []byte(update)
	require.NoError(t, f.master.Update(ctx, override))
	require.NoError(t, f.run(t))
	warnings := f.seed.Status.Components[c.Name].Warnings
	require.NotEmpty(t, warnings)
	require.Equal(t, kubermaticv1.SeedComponentCRDLeftBehind, warnings[0].Reason)
	require.Contains(t, warnings[0].Message, crd.Name)
	require.NotContains(t, warnings[0].Message, "does not need")
	checkData(t)
}

func TestSharedComponentCRD(t *testing.T) {
	f := newComponentTest(t)
	ctx := t.Context()
	other := exampleComponent()
	other.Name, other.Namespace = "second", "second"
	other.ReadyCondition, other.UsableCondition = "SecondReady", "SecondUsable"
	f.r.components = append(f.r.components, other)
	f.install(t)
	key := ctrlruntimeclient.ObjectKeyFromObject(exampleCRD(t))
	crd := f.establishedCRD(t, key)
	version := crd.ResourceVersion
	require.NoError(t, f.run(t))
	require.NoError(t, f.cluster.Get(ctx, key, crd))
	require.Equal(t, version, crd.ResourceVersion)

	previous := f.seed.DeepCopy().Status.Components
	for _, field := range []string{"description", "label"} {
		t.Run(field, func(t *testing.T) {
			for i, c := range f.r.components {
				candidate := exampleCRD(t)
				if field == "description" {
					candidate.Spec.Versions[0].Schema.OpenAPIV3Schema.Description = string(c.Name)
				} else {
					candidate.Labels = map[string]string{"source": string(c.Name)}
				}
				raw, err := yaml.Marshal(candidate)
				require.NoError(t, err)
				custom, _ := componentWithManifest(t, f.master, c.Namespace+"-"+field, string(raw)+update)
				f.r.components[i].Customization = custom.Customization
			}
			require.NoError(t, f.run(t))
			require.NoError(t, f.run(t))
			require.NoError(t, f.cluster.Get(ctx, key, crd))
			assert.Equal(t, version, crd.ResourceVersion)
			for _, c := range f.r.components {
				ready := f.seed.Status.Conditions[c.ReadyCondition]
				assert.Equal(t, ReasonResourceOwnershipConflict, ready.Reason)
				assert.Contains(t, ready.Message, crd.Name)
				assert.Equal(t, previous[c.Name], f.seed.Status.Components[c.Name])
			}
		})
	}
	f.r.components = []Component{exampleComponent(), other}

	// only the second component drops the shared CRD
	ch, err := manifest.LoadChart("testdata/example")
	require.NoError(t, err)
	f.r.chartsDirectory = t.TempDir()
	require.NoError(t, chartutil.SaveDir(ch, f.r.chartsDirectory))
	ch.Metadata.Name = "second"
	ch.Files = nil
	require.NoError(t, chartutil.SaveDir(ch, f.r.chartsDirectory))
	f.r.components[1].Chart = "second"
	require.NoError(t, f.run(t))
	require.NoError(t, f.cluster.Get(ctx, key, crd))
	require.Equal(t, version, crd.ResourceVersion)
	require.Empty(t, f.seed.Status.Components["example"].Warnings)
	warnings := f.seed.Status.Components[other.Name].Warnings
	require.Len(t, warnings, 1)
	require.Equal(t, kubermaticv1.SeedComponentCRDLeftBehind, warnings[0].Reason)
}
