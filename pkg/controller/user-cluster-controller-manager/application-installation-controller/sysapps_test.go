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

package applicationinstallationcontroller

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	appskubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/apps.kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources/reconciling/modifier"
	kubermaticfake "k8c.io/kubermatic/v2/pkg/test/fake"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestGenerateClusterAutoscalerValues(t *testing.T) {
	testCases := []struct {
		name              string
		overwriteRegistry string
		expected          map[string]any
	}{
		{
			name:     "without a registry override the image is left alone",
			expected: map[string]any{},
		},
		{
			name:              "a registry override rewrites the image",
			overwriteRegistry: "registry.example.com",
			expected: map[string]any{
				"image": map[string]any{"repository": "registry.example.com/autoscaling/cluster-autoscaler"},
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.expected, generateClusterAutoscalerValues(nil, tc.overwriteRegistry))
		})
	}
}

func TestUpdateValuesBlockClusterAutoscaler(t *testing.T) {
	tolerations := []corev1.Toleration{{Key: "node-role", Operator: corev1.TolerationOpEqual, Value: "system", Effect: corev1.TaintEffectNoSchedule}}

	customerValues := `image:
  repository: private.example.com/cluster-autoscaler
tolerations:
- key: infra
  operator: Exists
`

	testCases := []struct {
		name               string
		overwriteRegistry  string
		steps              [][]corev1.Toleration
		expectedValues     string
		expectedAnnotation bool
	}{
		{
			name:  "a toleration keeps the private image and the tolerations of the customer",
			steps: [][]corev1.Toleration{tolerations},
			expectedValues: `image:
  repository: private.example.com/cluster-autoscaler
tolerations:
- key: infra
  operator: Exists
- effect: NoSchedule
  key: node-role
  operator: Equal
  value: system
`,
			expectedAnnotation: true,
		},
		{
			name:               "clearing the setting removes only the tolerations KKP added",
			steps:              [][]corev1.Toleration{tolerations, nil},
			expectedValues:     customerValues,
			expectedAnnotation: false,
		},
		{
			name:              "a registry override still rewrites the image",
			overwriteRegistry: "registry.example.com",
			steps:             [][]corev1.Toleration{nil},
			expectedValues: `image:
  repository: registry.example.com/autoscaling/cluster-autoscaler
tolerations:
- key: infra
  operator: Exists
`,
			expectedAnnotation: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			appDef := &appskubermaticv1.ApplicationDefinition{ObjectMeta: metav1.ObjectMeta{Name: "cluster-autoscaler"}}
			app := &appskubermaticv1.ApplicationInstallation{
				ObjectMeta: metav1.ObjectMeta{Name: "cluster-autoscaler", Namespace: "kube-system"},
				Spec:       appskubermaticv1.ApplicationInstallationSpec{ValuesBlock: customerValues},
			}

			r := &reconciler{
				userClient:        kubermaticfake.NewClientBuilder().WithObjects(app).Build(),
				overwriteRegistry: tc.overwriteRegistry,
			}

			for _, step := range tc.steps {
				current := &appskubermaticv1.ApplicationInstallation{}
				require.NoError(t, r.userClient.Get(ctx, types.NamespacedName{Name: app.Name, Namespace: app.Namespace}, current))
				require.NoError(t, r.updateValuesBlock(ctx, appDef, current, step))
			}

			result := &appskubermaticv1.ApplicationInstallation{}
			require.NoError(t, r.userClient.Get(ctx, types.NamespacedName{Name: app.Name, Namespace: app.Namespace}, result))

			require.Equal(t, tc.expectedValues, result.Spec.ValuesBlock)

			_, recorded := result.Annotations[modifier.AppliedValuesTolerationsAnnotation]
			require.Equal(t, tc.expectedAnnotation, recorded)
		})
	}
}
