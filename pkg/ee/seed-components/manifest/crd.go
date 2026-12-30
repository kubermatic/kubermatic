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
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/resources/reconciling"

	"k8s.io/apiextensions-apiserver/pkg/apihelpers"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// CRDResult tells what ApplyCRDs did not do.
type CRDResult struct {
	// Pending are the names of the CRDs that Kubernetes cannot use yet.
	Pending []string
	// NotReplaced are the CRDs that stay as they are, each with the fields and values that a
	// replacement would lose.
	NotReplaced map[string][]string
	// LeftBehind lists CRDs kept after the manifest stopped including them.
	LeftBehind []string
}

// SplitCRDs separates the CRDs from all other objects.
func SplitCRDs(objects []*unstructured.Unstructured) ([]*apiextensionsv1.CustomResourceDefinition, []*unstructured.Unstructured, error) {
	var (
		crds []*apiextensionsv1.CustomResourceDefinition
		rest []*unstructured.Unstructured
	)

	for _, object := range objects {
		if object.GroupVersionKind().GroupKind() != crdKind {
			rest = append(rest, object)
			continue
		}

		encoded, err := object.MarshalJSON()
		if err != nil {
			return nil, nil, fmt.Errorf("failed to encode CRD %s: %w", object.GetName(), err)
		}

		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := json.Unmarshal(encoded, crd); err != nil {
			return nil, nil, fmt.Errorf("failed to decode CRD %s", object.GetName())
		}
		crds = append(crds, crd)
	}

	return crds, rest, nil
}

// MissingCRDs returns the names that do not exist in the cluster.
func MissingCRDs(ctx context.Context, client ctrlruntimeclient.Client, names []string) ([]string, error) {
	var missing []string
	for _, name := range names {
		if err := client.Get(ctx, ctrlruntimeclient.ObjectKey{Name: name}, &apiextensionsv1.CustomResourceDefinition{}); err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, fmt.Errorf("failed to get CRD %s: %w", name, err)
			}
			missing = append(missing, name)
		}
	}

	return missing, nil
}

// ApplyCRDs creates and updates the CRDs of a component. It never deletes a CRD, and does not replace one
// if that would lose a field or a value. The component can need more CRDs than the ones
// to apply, and a manifest can have CRDs that the component does not need.
func ApplyCRDs(ctx context.Context, client ctrlruntimeclient.Client, component string, crds []*apiextensionsv1.CustomResourceDefinition) (*CRDResult, error) {
	result := &CRDResult{NotReplaced: map[string][]string{}}
	reconcilers := []reconciling.NamedCustomResourceDefinitionReconcilerFactory{}

	for _, crd := range crds {
		reconcilers = append(reconcilers, crdReconciler(component, crd, result.NotReplaced))
	}

	if err := reconciling.ReconcileCustomResourceDefinitions(ctx, reconcilers, "", client); err != nil {
		return nil, fmt.Errorf("failed to reconcile CRDs: %s", safeReason(err))
	}

	for _, crd := range crds {
		current := &apiextensionsv1.CustomResourceDefinition{}
		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(crd), current); err != nil {
			return nil, fmt.Errorf("failed to get CRD %s: %w", crd.Name, err)
		}
		if !apihelpers.IsCRDConditionTrue(current, apiextensionsv1.Established) {
			result.Pending = append(result.Pending, crd.Name)
		}
	}

	installed := &apiextensionsv1.CustomResourceDefinitionList{}
	if err := client.List(ctx, installed, ctrlruntimeclient.MatchingLabels{crdComponentLabel(component): "true"}); err != nil {
		return nil, fmt.Errorf("failed to list CRDs: %w", err)
	}
	for _, crd := range installed.Items {
		isApplied := slices.ContainsFunc(crds, func(applied *apiextensionsv1.CustomResourceDefinition) bool {
			return applied.Name == crd.Name
		})
		if !isApplied {
			result.LeftBehind = append(result.LeftBehind, crd.Name)
		}
	}
	slices.Sort(result.LeftBehind)

	return result, nil
}

// shared CRDs need independent labels so components do not overwrite each other.
func crdComponentLabel(component string) string {
	return "seed-components.kubermatic.k8c.io/" + component
}

func crdReconciler(component string, crd *apiextensionsv1.CustomResourceDefinition, notReplaced map[string][]string) reconciling.NamedCustomResourceDefinitionReconcilerFactory {
	return func() (string, reconciling.CustomResourceDefinitionReconciler) {
		return crd.Name, func(existing *apiextensionsv1.CustomResourceDefinition) (*apiextensionsv1.CustomResourceDefinition, error) {
			if lost := lostByReplacing(existing, crd); len(lost) > 0 {
				notReplaced[crd.Name] = lost
				return existing, nil
			}

			kubernetes.EnsureLabels(existing, crd.Labels)
			kubernetes.EnsureLabels(existing, map[string]string{crdComponentLabel(component): "true"})
			kubernetes.EnsureAnnotations(existing, crd.Annotations)

			existing.Spec = *crd.Spec.DeepCopy()
			// Kubernetes sets these defaults, without them each reconciliation would be an update
			apiextensionsv1.SetObjectDefaults_CustomResourceDefinition(existing)

			return existing, nil
		}
	}
}

// lostByReplacing returns the versions, fields and enum values that the existing CRD has and the wanted
// one does not have. CRDs have no version number that could tell which one is newer.
func lostByReplacing(existing, wanted *apiextensionsv1.CustomResourceDefinition) []string {
	wantedSchemas := map[string]*apiextensionsv1.JSONSchemaProps{}
	for _, version := range wanted.Spec.Versions {
		wantedSchemas[version.Name] = versionSchema(version)
	}

	var lost []string
	for _, version := range existing.Spec.Versions {
		schema, ok := wantedSchemas[version.Name]
		if !ok {
			lost = append(lost, version.Name)
			continue
		}
		lost = append(lost, lostFields(versionSchema(version), schema, version.Name+": ")...)
	}

	return lost
}

func versionSchema(version apiextensionsv1.CustomResourceDefinitionVersion) *apiextensionsv1.JSONSchemaProps {
	if version.Schema == nil {
		return nil
	}

	return version.Schema.OpenAPIV3Schema
}

func lostFields(existing, wanted *apiextensionsv1.JSONSchemaProps, path string) []string {
	if existing == nil {
		return nil
	}
	if wanted == nil {
		wanted = &apiextensionsv1.JSONSchemaProps{}
	}
	if existing.Type != "" && wanted.Type != "" && existing.Type != wanted.Type {
		return []string{path + " (different type)"}
	}
	if existing.Nullable && !wanted.Nullable {
		return []string{path + " (null no longer allowed)"}
	}
	// an open schema still validates the properties it declares
	open := preservesUnknownFields(wanted)
	old := ptr.Deref(existing.AdditionalProperties, apiextensionsv1.JSONSchemaPropsOrBool{})
	nextSchema := ptr.Deref(wanted.AdditionalProperties, apiextensionsv1.JSONSchemaPropsOrBool{}).Schema
	var lost []string
	if !open && preservesUnknownFields(existing) {
		lost = append(lost, path+".*")
	} else if preservesUnknownFields(existing) || old.Allows {
		// a newly declared property used to follow the map value schema
		value := old.Schema
		if value == nil {
			value = &apiextensionsv1.JSONSchemaProps{Nullable: true, XPreserveUnknownFields: existing.XPreserveUnknownFields}
			if nextSchema != nil {
				lost = append(lost, lostFields(value, nextSchema, path+"[]")...)
			}
		}
		for _, name := range slices.Sorted(maps.Keys(wanted.Properties)) {
			if _, known := existing.Properties[name]; !known {
				field := wanted.Properties[name]
				lost = append(lost, lostFields(value, &field, path+"."+name)...)
			}
		}
	}

	for _, name := range slices.Sorted(maps.Keys(existing.Properties)) {
		fieldPath := path + "." + name
		wantedField, ok := wanted.Properties[name]
		if !ok {
			if !open {
				lost = append(lost, fieldPath)
			}
			continue
		}
		existingField := existing.Properties[name]
		lost = append(lost, lostFields(&existingField, &wantedField, fieldPath)...)
	}

	if existing.Items != nil || wanted.Items != nil {
		lost = append(lost, lostFields(itemSchema(existing), itemSchema(wanted), path+"[]")...)
	}

	if existing.AdditionalProperties != nil && (!open || wanted.AdditionalProperties != nil) {
		if wanted.AdditionalProperties == nil && old.Allows {
			lost = append(lost, path+".*")
		}
		lost = append(lost, lostFields(old.Schema, nextSchema, path+"[]")...)
	}

	return append(lost, lostEnumValues(existing.Enum, wanted.Enum, path)...)
}

func lostEnumValues(existing, wanted []apiextensionsv1.JSON, path string) []string {
	// no enum at all means that every value is allowed
	if len(wanted) == 0 {
		return nil
	}
	if len(existing) == 0 {
		return []string{path + " (unrestricted values)"}
	}
	allowed := map[string]struct{}{}
	for _, value := range wanted {
		allowed[string(value.Raw)] = struct{}{}
	}
	var lost []string
	for _, value := range existing {
		if _, ok := allowed[string(value.Raw)]; !ok {
			lost = append(lost, path+"="+string(value.Raw))
		}
	}

	return lost
}

func itemSchema(schema *apiextensionsv1.JSONSchemaProps) *apiextensionsv1.JSONSchemaProps {
	var item *apiextensionsv1.JSONSchemaProps
	if schema.Items != nil {
		item = schema.Items.Schema
	}
	if !preservesUnknownFields(schema) {
		return item
	}
	// list items inherit preservation until a property or map value declares its own schema
	inherited := ptr.Deref(item, apiextensionsv1.JSONSchemaProps{})
	inherited.XPreserveUnknownFields = schema.XPreserveUnknownFields
	return &inherited
}

func preservesUnknownFields(schema *apiextensionsv1.JSONSchemaProps) bool {
	return schema.XPreserveUnknownFields != nil && *schema.XPreserveUnknownFields
}
