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
	"testing"

	"github.com/stretchr/testify/require"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/yaml"
)

func TestHelmValuesTolerations(t *testing.T) {
	system := corev1.Toleration{Key: "node-role", Operator: corev1.TolerationOpEqual, Value: "system", Effect: corev1.TaintEffectNoSchedule}
	infra := corev1.Toleration{Key: "infra", Operator: corev1.TolerationOpExists}
	chartDefault := corev1.Toleration{Key: "node-role.kubernetes.io/control-plane", Operator: corev1.TolerationOpExists}

	plain := []HelmTolerationsPath{{Path: []string{"relay", "tolerations"}}}
	withDefaults := []HelmTolerationsPath{{Path: []string{"operator", "tolerations"}, ChartDefaults: []corev1.Toleration{chartDefault}}}

	testCases := []struct {
		name               string
		values             string
		annotation         string
		paths              []HelmTolerationsPath
		configured         []corev1.Toleration
		expectedValues     string
		expectedAnnotation string
		expectedErr        bool
	}{
		{
			name:           "nothing configured and nothing recorded leaves the values alone",
			values:         "relay:\n  replicas: 1\n",
			paths:          plain,
			expectedValues: "relay:\n  replicas: 1\n",
		},
		{
			name:               "configured tolerations are written when the values have no list",
			values:             "relay:\n  replicas: 1\n",
			paths:              plain,
			configured:         []corev1.Toleration{system},
			expectedValues:     "relay:\n  replicas: 1\n  tolerations:\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			expectedAnnotation: `{"relay.tolerations":[{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
		},
		{
			name:               "tolerations of the customer are kept",
			values:             "relay:\n  tolerations:\n  - key: infra\n    operator: Exists\n",
			paths:              plain,
			configured:         []corev1.Toleration{system},
			expectedValues:     "relay:\n  tolerations:\n  - key: infra\n    operator: Exists\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			expectedAnnotation: `{"relay.tolerations":[{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
		},
		{
			name:               "a toleration the customer already has is not recorded",
			values:             "relay:\n  tolerations:\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			paths:              plain,
			configured:         []corev1.Toleration{system},
			expectedValues:     "relay:\n  tolerations:\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			expectedAnnotation: "",
		},
		{
			name:               "chart defaults are written when the values have no list",
			values:             "operator:\n  replicas: 1\n",
			paths:              withDefaults,
			configured:         []corev1.Toleration{system},
			expectedValues:     "operator:\n  replicas: 1\n  tolerations:\n  - key: node-role.kubernetes.io/control-plane\n    operator: Exists\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			expectedAnnotation: `{"operator.tolerations":[{"key":"node-role.kubernetes.io/control-plane","operator":"Exists"},{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
		},
		{
			name:               "chart defaults are not written over a list of the customer",
			values:             "operator:\n  tolerations:\n  - key: infra\n    operator: Exists\n",
			paths:              withDefaults,
			configured:         []corev1.Toleration{system},
			expectedValues:     "operator:\n  tolerations:\n  - key: infra\n    operator: Exists\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			expectedAnnotation: `{"operator.tolerations":[{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
		},
		{
			name:           "clearing the setting removes only the recorded tolerations",
			values:         "relay:\n  tolerations:\n  - key: infra\n    operator: Exists\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			annotation:     `{"relay.tolerations":[{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
			paths:          plain,
			expectedValues: "relay:\n  tolerations:\n  - key: infra\n    operator: Exists\n",
		},
		{
			name:           "clearing the setting removes a list that only KKP wrote, chart defaults included",
			values:         "operator:\n  replicas: 1\n  tolerations:\n  - key: node-role.kubernetes.io/control-plane\n    operator: Exists\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			annotation:     `{"operator.tolerations":[{"key":"node-role.kubernetes.io/control-plane","operator":"Exists"},{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
			paths:          withDefaults,
			expectedValues: "operator:\n  replicas: 1\n",
		},
		{
			name:               "changing the setting replaces the recorded tolerations",
			values:             "relay:\n  tolerations:\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			annotation:         `{"relay.tolerations":[{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
			paths:              plain,
			configured:         []corev1.Toleration{infra},
			expectedValues:     "relay:\n  tolerations:\n  - key: infra\n    operator: Exists\n",
			expectedAnnotation: `{"relay.tolerations":[{"key":"infra","operator":"Exists"}]}`,
		},
		{
			name:               "a null list is treated as empty",
			values:             "relay:\n  tolerations: null\n",
			paths:              plain,
			configured:         []corev1.Toleration{system},
			expectedValues:     "relay:\n  tolerations:\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			expectedAnnotation: `{"relay.tolerations":[{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
		},
		{
			name:               "a broken record is treated as missing",
			values:             "relay: {}\n",
			annotation:         "not-json",
			paths:              plain,
			configured:         []corev1.Toleration{system},
			expectedValues:     "relay:\n  tolerations:\n  - effect: NoSchedule\n    key: node-role\n    operator: Equal\n    value: system\n",
			expectedAnnotation: `{"relay.tolerations":[{"key":"node-role","operator":"Equal","value":"system","effect":"NoSchedule"}]}`,
		},
		{
			name:        "tolerations that are not a list are an error",
			values:      "relay:\n  tolerations: yes-please\n",
			paths:       plain,
			configured:  []corev1.Toleration{system},
			expectedErr: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			values := map[string]any{}
			require.NoError(t, yaml.Unmarshal([]byte(tc.values), &values))

			obj := &metav1.ObjectMeta{}
			if tc.annotation != "" {
				obj.SetAnnotations(map[string]string{AppliedValuesTolerationsAnnotation: tc.annotation})
			}

			err := HelmValuesTolerations(obj, values, tc.paths, tc.configured)
			if tc.expectedErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)

			rendered, err := yaml.Marshal(values)
			require.NoError(t, err)
			require.Equal(t, tc.expectedValues, string(rendered))

			annotation, recorded := obj.GetAnnotations()[AppliedValuesTolerationsAnnotation]
			if tc.expectedAnnotation == "" {
				require.False(t, recorded, "unexpected annotation %q", annotation)
			} else {
				require.JSONEq(t, tc.expectedAnnotation, annotation)
			}
		})
	}
}
