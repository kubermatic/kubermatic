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
	"fmt"
	"strings"

	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"

	appskubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/apps.kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources/reconciling/modifier"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const ClusterAutoscaler = "cluster-autoscaler"

var workloadTolerationPaths = map[string][][]string{
	"cilium": {
		{"operator", "tolerations"},
		{"certgen", "tolerations"},
		{"hubble", "relay", "tolerations"},
		{"hubble", "ui", "tolerations"},
		{"clustermesh", "apiserver", "tolerations"},
	},
	"kube-state-metrics": {{"tolerations"}},
	ClusterAutoscaler:    {{"tolerations"}},
}

// UsesWorkloadTolerations selects candidates for the Cluster watch.
// The autoscaler definition determines ownership during reconciliation.
func UsesWorkloadTolerations(app *appskubermaticv1.ApplicationInstallation) bool {
	name := app.Spec.ApplicationRef.Name
	if name == ClusterAutoscaler {
		return true
	}
	return workloadTolerationPaths[name] != nil && app.Name == name && app.Namespace == metav1.NamespaceSystem &&
		app.Labels[appskubermaticv1.ApplicationManagedByLabel] == appskubermaticv1.ApplicationManagedByKKPValue
}

// IsSystemApplication reports whether KKP manages the definition.
func IsSystemApplication(def *appskubermaticv1.ApplicationDefinition) bool {
	return strings.EqualFold(def.Labels[appskubermaticv1.ApplicationManagedByLabel], appskubermaticv1.ApplicationManagedByKKPValue)
}

// ManagesWorkloadTolerations checks ownership before changing Helm values or retrying a release.
func ManagesWorkloadTolerations(app *appskubermaticv1.ApplicationInstallation, def *appskubermaticv1.ApplicationDefinition) bool {
	return UsesWorkloadTolerations(app) && (app.Spec.ApplicationRef.Name != ClusterAutoscaler || IsSystemApplication(def))
}

// Helm replaces lists. Read the effective list for each path, but pass only
// overrides to Helm so it can still apply unrelated defaults.
func applyWorkloadTolerations(chartLoc string, values map[string]any, paths [][]string, extra []corev1.Toleration) error {
	chart, err := loader.Load(chartLoc)
	if err != nil {
		return err
	}
	effective, err := chartutil.CoalesceValues(chart, values)
	if err != nil {
		return err
	}
	for _, path := range paths {
		if err := modifier.SetTolerations(values, effective, path, extra); err != nil {
			return fmt.Errorf("failed to set %s: %w", strings.Join(path, "."), err)
		}
	}
	return nil
}
