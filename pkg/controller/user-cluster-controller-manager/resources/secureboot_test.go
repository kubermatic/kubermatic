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

package resources

import (
	"context"
	"crypto/x509"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager/resources/resources/machine"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
)

func TestReconcileSecureBootAdmission(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := admissionregistrationv1.AddToScheme(scheme); err != nil {
		t.Fatalf("add admissionregistration API to scheme: %v", err)
	}
	client := ctrlruntimefakeclient.NewClientBuilder().WithScheme(scheme).Build()

	cluster := &kubermaticv1.Cluster{Spec: kubermaticv1.ClusterSpec{Cloud: kubermaticv1.CloudSpec{Kubevirt: &kubermaticv1.KubevirtCloudSpec{}}}}
	data := reconcileData{
		caCert:            &triple.KeyPair{Cert: &x509.Certificate{Raw: []byte("test-ca")}},
		cloudProviderName: string(kubermaticv1.KubevirtCloudProvider),
		cluster:           cluster,
	}
	r := &reconciler{Client: client, namespace: "cluster-abcd"}

	exists := func() (bool, bool) {
		t.Helper()
		key := ctrlruntimeclient.ObjectKey{Name: machine.SecureBootWebhookName}
		mutating := client.Get(context.Background(), key, &admissionregistrationv1.MutatingWebhookConfiguration{})
		validating := client.Get(context.Background(), key, &admissionregistrationv1.ValidatingWebhookConfiguration{})
		for _, err := range []error{mutating, validating} {
			if err != nil && !apierrors.IsNotFound(err) {
				t.Fatal(err)
			}
		}
		return mutating == nil, validating == nil
	}

	steps := []struct {
		name        string
		enforcement kubermaticv1.KubeVirtSecureBootEnforcement
		setting     kubermaticv1.KubeVirtMachineDeploymentSecureBoot
		want        bool
	}{
		{name: "no policy", want: false},
		{name: "audit", enforcement: kubermaticv1.KubeVirtSecureBootEnforcementAudit, want: false},
		{name: "enforce", enforcement: kubermaticv1.KubeVirtSecureBootEnforcementEnforce, want: true},
		{name: "enforce removed", want: false},
		{name: "cluster setting", setting: kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, want: true},
		{name: "cluster setting removed", want: false},
	}

	for _, step := range steps {
		r.secureBootEnforcement = step.enforcement
		cluster.Spec.Cloud.Kubevirt.MachineDeploymentSecureBoot = step.setting

		if err := r.reconcileSecureBootAdmission(context.Background(), data); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		mutating, validating := exists()
		if mutating != step.want || validating != step.want {
			t.Fatalf("%s: want installed=%t, got mutating=%t validating=%t", step.name, step.want, mutating, validating)
		}
	}
}
