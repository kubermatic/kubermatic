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

package cniapplicationinstallationcontroller

import (
	"testing"

	"github.com/stretchr/testify/require"

	appskubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/apps.kubermatic/v1"
	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources/reconciling/modifier"

	corev1 "k8s.io/api/core/v1"
	metav1unstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestCiliumTolerations(t *testing.T) {
	configured := []corev1.Toleration{{Key: "node-role", Operator: corev1.TolerationOpEqual, Value: "system", Effect: corev1.TaintEffectNoSchedule}}
	configuredRaw := map[string]any{"key": "node-role", "operator": "Equal", "value": "system", "effect": "NoSchedule"}
	customerRaw := map[string]any{"key": "infra", "operator": "Exists"}

	operatorDefaultsRaw := []any{
		map[string]any{"key": "node-role.kubernetes.io/control-plane", "operator": "Exists"},
		map[string]any{"key": "node-role.kubernetes.io/master", "operator": "Exists"},
		map[string]any{"key": "node.kubernetes.io/not-ready", "operator": "Exists"},
		map[string]any{"key": "node.cloudprovider.kubernetes.io/uninitialized", "operator": "Exists"},
	}

	otherPaths := [][]string{
		{"certgen", "tolerations"},
		{"hubble", "ui", "tolerations"},
		{"clustermesh", "apiserver", "tolerations"},
	}

	testCases := []struct {
		name             string
		ciliumVersion    string
		configured       []corev1.Toleration
		existingValues   string
		expectedOperator []any
		expectedOthers   []any
		expectedRelay    []any
		expectRecord     bool
	}{
		{
			name:          "nothing configured: no tolerations are written",
			ciliumVersion: "1.19.8",
		},
		{
			name:             "operator keeps the chart defaults",
			ciliumVersion:    "1.19.8",
			configured:       configured,
			expectedOperator: append(append([]any{}, operatorDefaultsRaw...), configuredRaw),
			expectedOthers:   []any{configuredRaw},
			expectedRelay:    []any{configuredRaw},
			expectRecord:     true,
		},
		{
			name:           "operator tolerating everything is left alone",
			ciliumVersion:  "1.17.16",
			configured:     configured,
			expectedOthers: []any{configuredRaw},
			expectedRelay:  []any{configuredRaw},
			expectRecord:   true,
		},
		{
			name:             "tolerations of the customer are kept",
			ciliumVersion:    "1.19.8",
			configured:       configured,
			existingValues:   "hubble:\n  relay:\n    tolerations:\n    - key: infra\n      operator: Exists\n",
			expectedOperator: append(append([]any{}, operatorDefaultsRaw...), configuredRaw),
			expectedOthers:   []any{configuredRaw},
			expectedRelay:    []any{customerRaw, configuredRaw},
			expectRecord:     true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			cluster := ciliumCluster(tc.ciliumVersion, tc.configured)

			app := &appskubermaticv1.ApplicationInstallation{}
			app.Spec.ValuesBlock = tc.existingValues

			values := reconcileCiliumValues(t, cluster, app)

			require.Equal(t, tc.expectedOperator, nestedSlice(t, values, "operator", "tolerations"))
			require.Equal(t, tc.expectedRelay, nestedSlice(t, values, "hubble", "relay", "tolerations"))
			for _, path := range otherPaths {
				require.Equal(t, tc.expectedOthers, nestedSlice(t, values, path...))
			}
			require.NotContains(t, values, "tolerations")
			require.NotContains(t, values["envoy"], "tolerations")

			_, recorded := app.Annotations[modifier.AppliedValuesTolerationsAnnotation]
			require.Equal(t, tc.expectRecord, recorded)
		})
	}
}

func TestCiliumTolerationsCleared(t *testing.T) {
	configured := []corev1.Toleration{{Key: "node-role", Operator: corev1.TolerationOpEqual, Value: "system", Effect: corev1.TaintEffectNoSchedule}}

	app := &appskubermaticv1.ApplicationInstallation{}
	app.Spec.ValuesBlock = "hubble:\n  relay:\n    tolerations:\n    - key: infra\n      operator: Exists\n"

	reconcileCiliumValues(t, ciliumCluster("1.19.8", configured), app)
	values := reconcileCiliumValues(t, ciliumCluster("1.19.8", nil), app)

	require.Equal(t, []any{map[string]any{"key": "infra", "operator": "Exists"}}, nestedSlice(t, values, "hubble", "relay", "tolerations"))
	require.Nil(t, nestedSlice(t, values, "operator", "tolerations"))
	require.Nil(t, nestedSlice(t, values, "certgen", "tolerations"))
	require.Nil(t, nestedSlice(t, values, "hubble", "ui", "tolerations"))
	require.Nil(t, nestedSlice(t, values, "clustermesh", "apiserver", "tolerations"))
	require.NotContains(t, app.Annotations, modifier.AppliedValuesTolerationsAnnotation)
}

func ciliumCluster(version string, tolerations []corev1.Toleration) *kubermaticv1.Cluster {
	cluster := &kubermaticv1.Cluster{
		Spec: kubermaticv1.ClusterSpec{
			CNIPlugin: &kubermaticv1.CNIPluginSettings{
				Type:    kubermaticv1.CNIPluginTypeCilium,
				Version: version,
			},
		},
	}
	if tolerations != nil {
		cluster.Spec.ComponentsOverride.UserClusterWorkloads = &kubermaticv1.UserClusterWorkloadSettings{Tolerations: tolerations}
	}

	return cluster
}

func reconcileCiliumValues(t *testing.T, cluster *kubermaticv1.Cluster, app *appskubermaticv1.ApplicationInstallation) map[string]any {
	t.Helper()

	_, reconcile := ApplicationInstallationReconciler(cluster, "", map[string]any{})()

	reconciled, err := reconcile(app)
	require.NoError(t, err)
	*app = *reconciled

	values, err := app.Spec.GetParsedValues()
	require.NoError(t, err)

	return values
}

func nestedSlice(t *testing.T, values map[string]any, path ...string) []any {
	t.Helper()

	slice, _, err := metav1unstructured.NestedSlice(values, path...)
	require.NoError(t, err)

	return slice
}
