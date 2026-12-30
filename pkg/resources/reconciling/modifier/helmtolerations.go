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
	"encoding/json"
	"fmt"
	"strings"

	"k8c.io/kubermatic/v2/pkg/resources"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

const AppliedValuesTolerationsAnnotation = "kubermatic.k8c.io/applied-values-tolerations"

type HelmTolerationsPath struct {
	Path          []string
	ChartDefaults []corev1.Toleration
}

func HelmValuesTolerations(obj metav1.Object, values map[string]any, paths []HelmTolerationsPath, configured []corev1.Toleration) error {
	previous := previouslyAppliedValuesTolerations(obj.GetAnnotations())
	applied := map[string][]corev1.Toleration{}

	for _, target := range paths {
		key := strings.Join(target.Path, ".")

		added, err := applyHelmValuesTolerations(values, target, previous[key], configured)
		if err != nil {
			return fmt.Errorf("failed to set tolerations at %q: %w", key, err)
		}

		if len(added) > 0 {
			applied[key] = added
		}
	}

	annotations := obj.GetAnnotations()

	if len(applied) == 0 {
		if _, ok := annotations[AppliedValuesTolerationsAnnotation]; ok {
			delete(annotations, AppliedValuesTolerationsAnnotation)
			obj.SetAnnotations(annotations)
		}

		return nil
	}

	encoded, err := json.Marshal(applied)
	if err != nil {
		return fmt.Errorf("failed to encode applied tolerations: %w", err)
	}

	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[AppliedValuesTolerationsAnnotation] = string(encoded)
	obj.SetAnnotations(annotations)

	return nil
}

func applyHelmValuesTolerations(values map[string]any, target HelmTolerationsPath, previous, configured []corev1.Toleration) ([]corev1.Toleration, error) {
	current, err := helmValuesTolerations(values, target.Path)
	if err != nil {
		return nil, err
	}

	current = removeTolerations(current, previous)

	var extra []corev1.Toleration
	if len(configured) > 0 {
		if len(current) == 0 {
			extra = append(extra, target.ChartDefaults...)
		}
		extra = append(extra, configured...)
	}

	combined, added := AppendTolerations(current, extra)

	if len(added) == 0 && len(previous) == 0 {
		return nil, nil
	}

	if len(combined) == 0 {
		unstructured.RemoveNestedField(values, target.Path...)
		return nil, nil
	}

	if err := unstructured.SetNestedField(values, resources.TolerationsToHelmValues(combined), target.Path...); err != nil {
		return nil, err
	}

	return added, nil
}

func helmValuesTolerations(values map[string]any, path []string) ([]corev1.Toleration, error) {
	raw, found, err := unstructured.NestedFieldNoCopy(values, path...)
	if err != nil || !found || raw == nil {
		return nil, err
	}

	if _, ok := raw.([]any); !ok {
		return nil, fmt.Errorf("tolerations are of type %T, expected a list", raw)
	}

	encoded, err := json.Marshal(raw)
	if err != nil {
		return nil, err
	}

	var tolerations []corev1.Toleration
	if err := json.Unmarshal(encoded, &tolerations); err != nil {
		return nil, err
	}

	return tolerations, nil
}

func previouslyAppliedValuesTolerations(annotations map[string]string) map[string][]corev1.Toleration {
	encoded, ok := annotations[AppliedValuesTolerationsAnnotation]
	if !ok {
		return nil
	}

	var applied map[string][]corev1.Toleration
	if err := json.Unmarshal([]byte(encoded), &applied); err != nil {
		return nil
	}

	return applied
}
