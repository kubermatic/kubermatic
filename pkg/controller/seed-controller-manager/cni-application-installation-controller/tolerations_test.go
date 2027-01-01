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

	corev1 "k8s.io/api/core/v1"
	metav1unstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestCiliumTolerationsStayOutOfValuesBlock(t *testing.T) {
	app := &appskubermaticv1.ApplicationInstallation{}
	app.Spec.ValuesBlock = "hubble:\n  relay:\n    tolerations:\n    - key: infra\n      operator: Exists\n"
	cluster := &kubermaticv1.Cluster{Spec: kubermaticv1.ClusterSpec{
		CNIPlugin: &kubermaticv1.CNIPluginSettings{Type: kubermaticv1.CNIPluginTypeCilium, Version: "1.19.8"},
		ComponentsOverride: kubermaticv1.ComponentSettings{UserClusterWorkloads: &kubermaticv1.UserClusterWorkloadSettings{
			Tolerations: []corev1.Toleration{{Key: "pool", Operator: corev1.TolerationOpExists}},
		}},
	}}
	_, reconcile := ApplicationInstallationReconciler(cluster, "", map[string]any{})()
	result, err := reconcile(app)
	require.NoError(t, err)
	values, err := result.Spec.GetParsedValues()
	require.NoError(t, err)
	operator, _, err := metav1unstructured.NestedSlice(values, "operator", "tolerations")
	require.NoError(t, err)
	require.Nil(t, operator)
	relay, _, err := metav1unstructured.NestedSlice(values, "hubble", "relay", "tolerations")
	require.NoError(t, err)
	require.Equal(t, []any{map[string]any{"key": "infra", "operator": "Exists"}}, relay)
}
