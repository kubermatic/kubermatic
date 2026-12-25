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

package secureboot

import (
	"context"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/machine/secureboot"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"
	kubevirttypes "k8c.io/machine-controller/sdk/cloudprovider/kubevirt"

	admissionv1 "k8s.io/api/admission/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

func newMD(value string) *clusterv1alpha1.MachineDeployment {
	return &clusterv1alpha1.MachineDeployment{
		Spec: clusterv1alpha1.MachineDeploymentSpec{
			Template: clusterv1alpha1.MachineTemplateSpec{
				Spec: clusterv1alpha1.MachineSpec{
					ProviderSpec: clusterv1alpha1.ProviderSpec{Value: &runtime.RawExtension{Raw: []byte(value)}},
				},
			},
		},
	}
}

func requestContext(op admissionv1.Operation) context.Context {
	return admission.NewContextWithRequest(context.Background(), admission.Request{AdmissionRequest: admissionv1.AdmissionRequest{Operation: op}})
}

func TestMutatorDefault(t *testing.T) {
	const (
		unset   = `{"cloudProvider":"kubevirt","cloudProviderSpec":{"virtualMachine":{"template":{"cpus":"2"}}},"operatingSystem":"ubuntu"}`
		flatcar = `{"cloudProvider":"kubevirt","cloudProviderSpec":{"virtualMachine":{"template":{"cpus":"2"}}},"operatingSystem":"flatcar"}`
		bios    = `{"cloudProvider":"kubevirt","cloudProviderSpec":{"virtualMachine":{"template":{"cpus":"2"},"bootMode":"BIOS"}},"operatingSystem":"ubuntu"}`
	)

	enforce := secureboot.Policy{Enforcement: kubermaticv1.KubeVirtSecureBootEnforcementEnforce}
	setting := secureboot.Policy{ClusterSetting: kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled}

	testcases := []struct {
		name   string
		policy secureboot.Policy
		op     admissionv1.Operation
		value  string
		want   kubevirttypes.BootMode
	}{
		{name: "enforce defaults on create", policy: enforce, op: admissionv1.Create, value: unset, want: kubevirttypes.BootModeUEFISecureBoot},
		{name: "enforce never defaults on update", policy: enforce, op: admissionv1.Update, value: unset},
		{name: "enforce keeps an explicit value", policy: enforce, op: admissionv1.Create, value: bios, want: kubevirttypes.BootModeBIOS},
		{name: "enforce defaults Flatcar", policy: enforce, op: admissionv1.Create, value: flatcar, want: kubevirttypes.BootModeUEFISecureBoot},
		{name: "cluster setting defaults on create", policy: setting, op: admissionv1.Create, value: unset, want: kubevirttypes.BootModeUEFISecureBoot},
		{name: "cluster setting skips Flatcar", policy: setting, op: admissionv1.Create, value: flatcar},
		{name: "no policy does nothing", op: admissionv1.Create, value: unset},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			md := newMD(tc.value)
			if err := NewMutator(tc.policy).Default(requestContext(tc.op), md); err != nil {
				t.Fatal(err)
			}
			spec, err := secureboot.ReadSpec(md.Spec.Template.Spec.ProviderSpec)
			if err != nil {
				t.Fatal(err)
			}
			if spec.BootMode != tc.want {
				t.Errorf("want bootMode %q, got %q", tc.want, spec.BootMode)
			}
		})
	}
}

func TestValidatorUsesPolicy(t *testing.T) {
	md := newMD(`{"cloudProvider":"kubevirt","cloudProviderSpec":{"virtualMachine":{"template":{"cpus":"2"}}},"operatingSystem":"ubuntu"}`)

	if _, err := NewValidator(secureboot.Policy{}).ValidateCreate(context.Background(), md); err != nil {
		t.Errorf("inactive policy must allow, got %v", err)
	}
	if _, err := NewValidator(secureboot.Policy{Enforcement: kubermaticv1.KubeVirtSecureBootEnforcementEnforce}).ValidateCreate(context.Background(), md); err == nil {
		t.Error("enforce must reject a create without Secure Boot")
	}
}
