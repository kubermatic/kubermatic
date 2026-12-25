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

// Package secureboot contains the admission handlers that default and check Secure Boot on
// KubeVirt MachineDeployments.
package secureboot

import (
	"context"
	"fmt"

	"k8c.io/kubermatic/v2/pkg/machine/secureboot"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"

	admissionv1 "k8s.io/api/admission/v1"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// Mutator fills an unset bootMode on new KubeVirt MachineDeployments.
type Mutator struct {
	policy secureboot.Policy
}

// NewMutator returns a MachineDeployment Secure Boot mutator for the given policy.
func NewMutator(policy secureboot.Policy) *Mutator {
	return &Mutator{policy: policy}
}

var _ admission.Defaulter[*clusterv1alpha1.MachineDeployment] = &Mutator{}

// Default sets bootMode UEFISecureBoot on CREATE only. Defaulting on UPDATE would change the
// template of existing MachineDeployments and replace their nodes.
func (m *Mutator) Default(ctx context.Context, md *clusterv1alpha1.MachineDeployment) error {
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return fmt.Errorf("failed to get admission request: %w", err)
	}
	if req.Operation != admissionv1.Create {
		return nil
	}

	spec, err := secureboot.ReadSpec(md.Spec.Template.Spec.ProviderSpec)
	if err != nil {
		return err
	}
	if !m.policy.NeedsDefault(spec) {
		return nil
	}

	return secureboot.SetSecureBoot(&md.Spec.Template.Spec.ProviderSpec)
}

// Validator rejects MachineDeployment writes that break the Secure Boot policy.
type Validator struct {
	policy secureboot.Policy
}

// NewValidator returns a MachineDeployment Secure Boot validator for the given policy.
func NewValidator(policy secureboot.Policy) *Validator {
	return &Validator{policy: policy}
}

var _ admission.Validator[*clusterv1alpha1.MachineDeployment] = &Validator{}

// ValidateCreate checks a new MachineDeployment.
func (v *Validator) ValidateCreate(_ context.Context, md *clusterv1alpha1.MachineDeployment) (admission.Warnings, error) {
	return nil, v.policy.Validate(nil, md)
}

// ValidateUpdate checks a changed MachineDeployment.
func (v *Validator) ValidateUpdate(_ context.Context, oldMD, newMD *clusterv1alpha1.MachineDeployment) (admission.Warnings, error) {
	return nil, v.policy.Validate(oldMD, newMD)
}

// ValidateDelete allows every deletion.
func (v *Validator) ValidateDelete(_ context.Context, _ *clusterv1alpha1.MachineDeployment) (admission.Warnings, error) {
	return nil, nil
}
