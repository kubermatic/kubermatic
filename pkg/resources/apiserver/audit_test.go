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

package apiserver

import (
	"testing"

	"github.com/stretchr/testify/require"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources"

	corev1 "k8s.io/api/core/v1"
)

func TestFluentBitSecretReconcilerTailInput(t *testing.T) {
	data := resources.NewTemplateDataBuilder().WithCluster(&kubermaticv1.Cluster{}).Build()

	secretName, reconciler := FluentBitSecretReconciler(data)()
	require.Equal(t, resources.FluentBitSecretName, secretName)

	secret, err := reconciler(&corev1.Secret{})
	require.NoError(t, err)

	// The fluent-bit defaults (32k buffer, Skip_Long_Lines off, Read_from_Head off) stop shipping
	// audit.log after one large event and skip events written before fluent-bit starts.
	require.Contains(t, string(secret.Data["fluent-bit.conf"]), `[INPUT]
    Name    tail
    Path    /var/log/kubernetes/audit/audit.log
    DB      /var/log/kubernetes/audit/fluentbit.db
    Buffer_Max_Size 2M
    Skip_Long_Lines On
    Read_from_Head On
`)
}
