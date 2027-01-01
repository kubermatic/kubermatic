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
	kubermaticfake "k8c.io/kubermatic/v2/pkg/test/fake"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

func TestUpdateValuesBlockClusterAutoscaler(t *testing.T) {
	customerValues := `image:
  repository: private.example.com/cluster-autoscaler
tolerations:
- key: infra
  operator: Exists
`

	expectedValues := `image:
  repository: registry.example.com/autoscaling/cluster-autoscaler
tolerations:
- key: infra
  operator: Exists
`

	ctx := context.Background()
	appDef := &appskubermaticv1.ApplicationDefinition{ObjectMeta: metav1.ObjectMeta{Name: "cluster-autoscaler"}}
	app := &appskubermaticv1.ApplicationInstallation{
		ObjectMeta: metav1.ObjectMeta{Name: appDef.Name, Namespace: metav1.NamespaceSystem},
		Spec:       appskubermaticv1.ApplicationInstallationSpec{ValuesBlock: customerValues},
	}

	r := &reconciler{
		userClient:        kubermaticfake.NewClientBuilder().WithObjects(app).Build(),
		overwriteRegistry: "registry.example.com",
	}
	require.NoError(t, r.updateValuesBlock(ctx, appDef, app))

	result := &appskubermaticv1.ApplicationInstallation{}
	require.NoError(t, r.userClient.Get(ctx, types.NamespacedName{Name: app.Name, Namespace: app.Namespace}, result))
	require.YAMLEq(t, expectedValues, result.Spec.ValuesBlock)
}
