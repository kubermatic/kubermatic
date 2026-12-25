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

// Package secureboot holds the Secure Boot rules for KubeVirt MachineDeployments that the
// user-cluster webhook and the user-cluster-controller-manager share.
package secureboot

import (
	"encoding/json"
	"errors"
	"fmt"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"
	kubevirttypes "k8c.io/machine-controller/sdk/cloudprovider/kubevirt"
	"k8c.io/machine-controller/sdk/providerconfig"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
)

const (
	// RolloutAnnotationKey marks a MachineDeployment whose bootMode was set to UEFISecureBoot by the
	// Cluster setting spec.cloud.kubevirt.machineDeploymentSecureBoot. It is set on the
	// MachineDeployment metadata, never on the template, so it does not replace any node.
	RolloutAnnotationKey = "kubermatic.k8c.io/secure-boot-enabled-by-cluster-setting"

	// FlatcarUnsupportedMessage explains why Flatcar MachineDeployments are skipped or non-compliant.
	FlatcarUnsupportedMessage = "Flatcar does not support Secure Boot on KubeVirt"
)

// Policy is the Secure Boot configuration of one KubeVirt user cluster.
type Policy struct {
	// Enforcement is the datacenter's Secure Boot enforcement mode.
	Enforcement kubermaticv1.KubeVirtSecureBootEnforcement
	// ClusterSetting is the cluster's spec.cloud.kubevirt.machineDeploymentSecureBoot.
	ClusterSetting kubermaticv1.KubeVirtMachineDeploymentSecureBoot
}

// PolicyFor returns the Secure Boot policy of a cluster. Non-KubeVirt clusters get an empty policy.
func PolicyFor(cluster *kubermaticv1.Cluster, enforcement kubermaticv1.KubeVirtSecureBootEnforcement) Policy {
	if cluster == nil || cluster.Spec.Cloud.Kubevirt == nil {
		return Policy{}
	}
	return Policy{
		Enforcement:    enforcement,
		ClusterSetting: cluster.Spec.Cloud.Kubevirt.MachineDeploymentSecureBoot,
	}
}

// Enforced reports whether the datacenter enforces Secure Boot.
func (p Policy) Enforced() bool {
	return p.Enforcement == kubermaticv1.KubeVirtSecureBootEnforcementEnforce
}

// Audited reports whether the SecureBootCompliant condition must be reported.
func (p Policy) Audited() bool {
	return p.Enforcement == kubermaticv1.KubeVirtSecureBootEnforcementAudit || p.Enforced()
}

// RolloutEnabled reports whether the Cluster setting asks KKP to switch MachineDeployments to Secure Boot.
func (p Policy) RolloutEnabled() bool {
	return p.ClusterSetting == kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled
}

// AdmissionActive reports whether the MachineDeployment webhooks must be installed.
func (p Policy) AdmissionActive() bool {
	return p.Enforced() || p.RolloutEnabled()
}

// Spec is the Secure Boot relevant part of a MachineDeployment provider spec.
type Spec struct {
	KubeVirt        bool
	BootMode        kubevirttypes.BootMode
	OperatingSystem providerconfig.OperatingSystem
}

// SecureBoot reports whether the spec explicitly selects UEFISecureBoot. Secure Boot that comes
// only from a KubeVirt preference does not count.
func (s Spec) SecureBoot() bool {
	return s.BootMode == kubevirttypes.BootModeUEFISecureBoot
}

// Flatcar reports whether the spec uses Flatcar.
func (s Spec) Flatcar() bool {
	return s.OperatingSystem == providerconfig.OperatingSystemFlatcar
}

// ReadSpec decodes the Secure Boot relevant fields of a provider spec.
func ReadSpec(providerSpec clusterv1alpha1.ProviderSpec) (Spec, error) {
	config, err := providerconfig.GetConfig(providerSpec)
	if err != nil {
		return Spec{}, fmt.Errorf("failed to read providerSpec: %w", err)
	}
	if config.CloudProvider != providerconfig.CloudProviderKubeVirt {
		return Spec{OperatingSystem: config.OperatingSystem}, nil
	}

	rawConfig, err := kubevirttypes.GetConfig(*config)
	if err != nil {
		return Spec{}, fmt.Errorf("failed to read KubeVirt cloudProviderSpec: %w", err)
	}

	return Spec{
		KubeVirt:        true,
		BootMode:        rawConfig.VirtualMachine.BootMode,
		OperatingSystem: config.OperatingSystem,
	}, nil
}

// NeedsDefault reports whether a new MachineDeployment with this spec gets bootMode UEFISecureBoot.
// Only an unset bootMode is filled. Under the Cluster setting alone Flatcar is left alone, because
// its nodes would never join.
func (p Policy) NeedsDefault(spec Spec) bool {
	if !spec.KubeVirt || spec.BootMode != "" {
		return false
	}
	return p.Enforced() || (p.RolloutEnabled() && !spec.Flatcar())
}

// Validate is the single admission rule for MachineDeployments. old is nil on CREATE.
func (p Policy) Validate(old, updated *clusterv1alpha1.MachineDeployment) error {
	if !p.AdmissionActive() || updated.DeletionTimestamp != nil {
		return nil
	}

	newSpec, err := ReadSpec(updated.Spec.Template.Spec.ProviderSpec)
	if err != nil {
		return err
	}
	if !newSpec.KubeVirt {
		return nil
	}

	if old == nil {
		if p.Enforced() && !newSpec.SecureBoot() {
			return fmt.Errorf("the datacenter enforces Secure Boot: spec.template.spec.providerSpec.value.cloudProviderSpec.virtualMachine.bootMode must be %q", kubevirttypes.BootModeUEFISecureBoot)
		}
		return nil
	}

	// only provider spec changes are checked, so scaling, kubelet upgrades, annotation and
	// finalizer updates keep working for MachineDeployments created before the policy
	changed, err := ProviderSpecChanged(old.Spec.Template.Spec.ProviderSpec, updated.Spec.Template.Spec.ProviderSpec)
	if err != nil {
		return err
	}
	if !changed || newSpec.SecureBoot() {
		return nil
	}

	if p.Enforced() {
		return fmt.Errorf("the datacenter enforces Secure Boot: a provider spec change must set spec.template.spec.providerSpec.value.cloudProviderSpec.virtualMachine.bootMode to %q", kubevirttypes.BootModeUEFISecureBoot)
	}

	// the Cluster setting only blocks switching back, so users and the rollout controller do not
	// overwrite each other; explicit BIOS or UEFI is accepted and later switched by the controller
	if p.RolloutEnabled() {
		oldSpec, err := ReadSpec(old.Spec.Template.Spec.ProviderSpec)
		if err == nil && oldSpec.SecureBoot() {
			target := "unset"
			if newSpec.BootMode != "" {
				target = fmt.Sprintf("%q", newSpec.BootMode)
			}
			return fmt.Errorf("Secure Boot is enabled for all MachineDeployments of this cluster: bootMode cannot change from %q to %s", kubevirttypes.BootModeUEFISecureBoot, target)
		}
	}

	return nil
}

// normalizedProviderSpec is a provider spec decoded so that two encodings of the same content
// compare equal, independent of key order, whitespace or ConfigVar notation.
type normalizedProviderSpec struct {
	config            providerconfig.Config
	cloudProviderSpec any
	osSpec            any
}

func normalize(providerSpec clusterv1alpha1.ProviderSpec) (*normalizedProviderSpec, error) {
	config, err := providerconfig.GetConfig(providerSpec)
	if err != nil {
		return nil, err
	}

	n := &normalizedProviderSpec{}

	if config.CloudProvider == providerconfig.CloudProviderKubeVirt {
		rawConfig, err := kubevirttypes.GetConfig(*config)
		if err != nil {
			return nil, err
		}
		n.cloudProviderSpec = rawConfig
	} else if n.cloudProviderSpec, err = decodeGeneric(config.CloudProviderSpec.Raw); err != nil {
		return nil, err
	}

	if n.osSpec, err = decodeGeneric(config.OperatingSystemSpec.Raw); err != nil {
		return nil, err
	}

	config.CloudProviderSpec.Raw = nil
	config.CloudProviderSpec.Object = nil
	config.OperatingSystemSpec.Raw = nil
	config.OperatingSystemSpec.Object = nil
	n.config = *config

	return n, nil
}

func decodeGeneric(raw []byte) (any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var out any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, err
	}
	return out, nil
}

// ProviderSpecChanged compares two provider specs by decoded content, never by raw bytes. The new
// spec must decode; an old spec that does not decode counts as changed.
func ProviderSpecChanged(old, updated clusterv1alpha1.ProviderSpec) (bool, error) {
	newNormalized, err := normalize(updated)
	if err != nil {
		return false, fmt.Errorf("failed to read providerSpec: %w", err)
	}
	oldNormalized, err := normalize(old)
	if err != nil {
		return true, nil
	}

	return !apiequality.Semantic.DeepEqual(oldNormalized.config, newNormalized.config) ||
		!apiequality.Semantic.DeepEqual(oldNormalized.cloudProviderSpec, newNormalized.cloudProviderSpec) ||
		!apiequality.Semantic.DeepEqual(oldNormalized.osSpec, newNormalized.osSpec), nil
}

// SetSecureBoot sets cloudProviderSpec.virtualMachine.bootMode to UEFISecureBoot in a provider spec
// value and leaves every other key as it is.
func SetSecureBoot(providerSpec *clusterv1alpha1.ProviderSpec) error {
	if providerSpec.Value == nil {
		return errors.New("providerSpec.value is nil")
	}

	var value map[string]any
	if err := json.Unmarshal(providerSpec.Value.Raw, &value); err != nil {
		return fmt.Errorf("failed to decode providerSpec.value: %w", err)
	}

	cloudProviderSpec, ok := value["cloudProviderSpec"].(map[string]any)
	if !ok {
		return errors.New("providerSpec.value.cloudProviderSpec is not an object")
	}
	virtualMachine, ok := cloudProviderSpec["virtualMachine"].(map[string]any)
	if !ok {
		return errors.New("providerSpec.value.cloudProviderSpec.virtualMachine is not an object")
	}
	virtualMachine["bootMode"] = string(kubevirttypes.BootModeUEFISecureBoot)

	raw, err := json.Marshal(value)
	if err != nil {
		return fmt.Errorf("failed to encode providerSpec.value: %w", err)
	}
	providerSpec.Value.Raw = raw
	providerSpec.Value.Object = nil

	return nil
}
