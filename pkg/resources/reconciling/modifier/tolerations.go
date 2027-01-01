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

package modifier

import (
	"fmt"
	"slices"

	"k8c.io/reconciler/pkg/reconciling"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/json"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// AppliedTolerationsAnnotation records what the Tolerations modifier added. Most reconcilers never
// assign Pod tolerations, so without this record an added toleration could never be removed again.
const AppliedTolerationsAnnotation = "kubermatic.k8c.io/applied-tolerations"

func workloadSpec(obj ctrlruntimeclient.Object) *corev1.PodSpec {
	switch asserted := obj.(type) {
	case *appsv1.Deployment:
		return &asserted.Spec.Template.Spec
	case *appsv1.StatefulSet:
		return &asserted.Spec.Template.Spec
	case *appsv1.DaemonSet:
		return &asserted.Spec.Template.Spec
	default:
		panic(fmt.Sprintf("Tolerations modifier used on incompatible type %T", obj))
	}
}

// Tolerations returns a modifier that adds the given tolerations to the Pods of Deployments,
// StatefulSets and DaemonSets. Tolerations set by the reconciler itself are always kept.
func Tolerations(extra []corev1.Toleration) reconciling.ObjectModifier {
	return func(reconciler reconciling.ObjectReconciler) reconciling.ObjectReconciler {
		return func(existing ctrlruntimeclient.Object) (ctrlruntimeclient.Object, error) {
			// a component override can now supply the same toleration we added last time
			if previous := previouslyAppliedTolerations(existing.GetAnnotations()); len(previous) > 0 {
				input := workloadSpec(existing)
				input.Tolerations = removeTolerations(input.Tolerations, previous)
			}

			obj, err := reconciler(existing)
			if err != nil {
				return obj, err
			}

			podSpec := workloadSpec(obj)
			annotations := obj.GetAnnotations()
			tolerations, applied := appendTolerations(podSpec.Tolerations, extra)
			podSpec.Tolerations = tolerations

			if len(applied) == 0 {
				delete(annotations, AppliedTolerationsAnnotation)
				obj.SetAnnotations(annotations)

				return obj, nil
			}

			encoded, err := json.Marshal(applied)
			if err != nil {
				return obj, fmt.Errorf("failed to encode applied tolerations: %w", err)
			}

			if annotations == nil {
				annotations = map[string]string{}
			}
			annotations[AppliedTolerationsAnnotation] = string(encoded)
			obj.SetAnnotations(annotations)

			return obj, nil
		}
	}
}

func appendTolerations(existing, extra []corev1.Toleration) (combined, added []corev1.Toleration) {
	combined = existing

	for _, toleration := range extra {
		// avoid rolling workloads that already tolerate every taint with this effect
		covered := slices.ContainsFunc(existing, func(t corev1.Toleration) bool {
			return t.Operator == corev1.TolerationOpExists && t.Key == "" && t.TolerationSeconds == nil &&
				(t.Effect == "" || t.Effect == toleration.Effect)
		})
		if covered || containsToleration(combined, toleration) {
			continue
		}

		combined = append(combined, toleration)
		added = append(added, toleration)
	}

	return combined, added
}

// SetTolerations writes the effective list plus any missing entries to the manifest or Helm overrides.
// Leave the target untouched when the chart or workload already covers the requested taints.
func SetTolerations(target, source map[string]any, path []string, extra []corev1.Toleration) error {
	raw, _, err := unstructured.NestedFieldNoCopy(source, path...)
	if err != nil {
		return err
	}
	items, ok := raw.([]any)
	if raw != nil && !ok {
		return fmt.Errorf("tolerations are of type %T, expected a list", raw)
	}
	existing := make([]corev1.Toleration, len(items))
	for i, item := range items {
		entry, ok := item.(map[string]any)
		if !ok {
			return fmt.Errorf("toleration %d is not an object", i)
		}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(entry, &existing[i]); err != nil {
			return err
		}
	}

	_, added := appendTolerations(existing, extra)
	if len(added) == 0 {
		return nil
	}

	// preserve unknown fields and convert YAML numbers to types accepted by unstructured
	combined := slices.Clone(items)
	for _, t := range added {
		combined = append(combined, t)
	}
	encoded, err := json.Marshal(combined)
	if err != nil {
		return err
	}
	var normalized []any
	if err := json.Unmarshal(encoded, &normalized); err != nil {
		return err
	}
	return unstructured.SetNestedSlice(target, normalized, path...)
}

func previouslyAppliedTolerations(annotations map[string]string) []corev1.Toleration {
	encoded, ok := annotations[AppliedTolerationsAnnotation]
	if !ok {
		return nil
	}

	// A broken annotation is treated like a missing one and gets overwritten.
	var tolerations []corev1.Toleration
	if err := json.Unmarshal([]byte(encoded), &tolerations); err != nil {
		return nil
	}

	return tolerations
}

func removeTolerations(tolerations, remove []corev1.Toleration) []corev1.Toleration {
	if len(remove) == 0 {
		return tolerations
	}

	var kept []corev1.Toleration
	for _, toleration := range tolerations {
		if !containsToleration(remove, toleration) {
			kept = append(kept, toleration)
		}
	}

	return kept
}

func containsToleration(tolerations []corev1.Toleration, toleration corev1.Toleration) bool {
	for _, candidate := range tolerations {
		if equality.Semantic.DeepEqual(candidate, toleration) {
			return true
		}
	}

	return false
}
