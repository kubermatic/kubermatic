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

package template

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	appskubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/apps.kubermatic/v1"
	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/sdk/v2/semver"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestInstallationTolerations(t *testing.T) {
	chart := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(chart, "Chart.yaml"), []byte("apiVersion: v2\nname: sample\nversion: 1.0.0\n"), 0600))
	require.NoError(t, os.WriteFile(filepath.Join(chart, "values.yaml"), []byte(`operator:
  tolerations:
  - key: chart-default
    operator: Exists
certgen:
  tolerations:
  - operator: Exists
unrelated: default
`), 0600))

	pool := map[string]any{"key": "pool", "operator": "Exists"}
	own := map[string]any{"key": "infra", "operator": "Exists"}
	chartDefault := map[string]any{"key": "chart-default", "operator": "Exists"}
	for _, tc := range []struct {
		name, application, values     string
		managedApp, managedDefinition bool
		expected                      []any
	}{
		{name: "operator inherits the chart", application: "cilium", managedApp: true, expected: []any{chartDefault, pool}},
		{name: "operator uses an explicit list", application: "cilium", managedApp: true, values: "operator: {tolerations: [{key: infra, operator: Exists}]}", expected: []any{own, pool}},
		{name: "explicit empty overrides chart", application: "cilium", managedApp: true, values: "operator: {tolerations: []}", expected: []any{pool}},
		{name: "keep timed tolerations", application: "cilium", managedApp: true, values: "operator: {tolerations: [{operator: Exists, effect: NoExecute, tolerationSeconds: 30}]}",
			expected: []any{map[string]any{"operator": "Exists", "effect": "NoExecute", "tolerationSeconds": int64(30)}, pool}},
		{name: "duplicate", application: "cilium", managedApp: true, values: "operator: {tolerations: [{key: pool, operator: Exists}]}", expected: []any{pool}},
		{name: "Cilium installed by user", application: "cilium", managedDefinition: true},
		{name: "monitoring", application: "kube-state-metrics", managedApp: true, expected: []any{pool}},
		{name: "monitoring installed by user", application: "kube-state-metrics", managedDefinition: true},
		{name: "system autoscaler", application: "cluster-autoscaler", managedDefinition: true, expected: []any{own, pool}},
		{name: "private autoscaler image", application: "cluster-autoscaler", managedDefinition: true, values: "image: {repository: my.registry/autoscaler}", expected: []any{pool}},
		{name: "custom autoscaler", application: "cluster-autoscaler", managedApp: true},
		{name: "node exporter", application: "node-exporter", managedApp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cluster := &kubermaticv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "test"}}
			cluster.Status.Versions.ControlPlane = semver.Semver("v1.34.0")
			cluster.Spec.ComponentsOverride.UserClusterWorkloads = &kubermaticv1.UserClusterWorkloadSettings{Tolerations: []corev1.Toleration{{Key: "pool", Operator: corev1.TolerationOpExists}}}
			h := HelmTemplate{Ctx: ctx, ClusterName: cluster.Name, SeedClient: fake.NewClientBuilder().WithObjects(cluster).Build()}
			app := &appskubermaticv1.ApplicationInstallation{ObjectMeta: metav1.ObjectMeta{Name: tc.application, Namespace: "kube-system"}}
			app.Spec.ApplicationRef.Name = tc.application
			app.Spec.ValuesBlock = tc.values
			def := &appskubermaticv1.ApplicationDefinition{ObjectMeta: metav1.ObjectMeta{Name: tc.application}}
			def.Spec.DefaultValuesBlock = "tolerations: [{key: infra, operator: Exists}]"
			labels := map[string]string{appskubermaticv1.ApplicationManagedByLabel: appskubermaticv1.ApplicationManagedByKKPValue}
			if tc.managedApp {
				app.Labels = labels
			}
			if tc.managedDefinition {
				def.Labels = labels
			}
			before := app.DeepCopy()
			values, err := h.installationValues(chart, def, app)
			require.NoError(t, err)
			path := []string{"tolerations"}
			if tc.application == "cilium" {
				path = []string{"operator", "tolerations"}
			}
			got, _, err := unstructured.NestedSlice(values, path...)
			require.NoError(t, err)
			require.Equal(t, tc.expected, got)
			require.NotContains(t, values, "certgen")
			require.NotContains(t, values, "unrelated")
			if tc.application == "cilium" && tc.managedApp {
				for _, p := range [][]string{{"hubble", "ui", "tolerations"}, {"hubble", "relay", "tolerations"}, {"clustermesh", "apiserver", "tolerations"}} {
					list, _, err := unstructured.NestedSlice(values, p...)
					require.NoError(t, err)
					require.Equal(t, []any{pool}, list)
				}
			}
			if tc.application == "cluster-autoscaler" && tc.values != "" {
				require.Equal(t, map[string]any{"repository": "my.registry/autoscaler"}, values["image"])
			}
			require.Equal(t, before, app)
			cluster.Spec.ComponentsOverride.UserClusterWorkloads = nil
			h.SeedClient = fake.NewClientBuilder().WithObjects(cluster).Build()
			cleared, err := h.installationValues(chart, def, app)
			require.NoError(t, err)
			original, err := app.Spec.GetParsedValues()
			require.NoError(t, err)
			rendered, err := RenderValueTemplate(original, &TemplateData{})
			require.NoError(t, err)
			require.Equal(t, rendered, cleared)
		})
	}
}
