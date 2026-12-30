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

package v1

// SeedComponentDowngradeAnnotation can be set on a Seed to allow KKP to install an older version of a
// component than the one that runs on the Seed cluster. Its value is the name of the component. It should
// be removed after the downgrade.
const SeedComponentDowngradeAnnotation = "kubermatic.k8c.io/unsafe-component-downgrade"

// ComponentCustomization allows to change a component that KKP installs on a Seed cluster. Everybody who can
// change the Secrets can get full access to the Seed cluster.
type ComponentCustomization struct {
	// ValuesSecretRef names a Secret in the KKP namespace on the master cluster. Its key "values.yaml"
	// contains changes to the values of the Helm chart that KKP installs.
	// +optional
	ValuesSecretRef *SecretNameReference `json:"valuesSecretRef,omitempty"`

	// ManifestsSecretRef names a Secret in the KKP namespace on the master cluster. Its key
	// "manifests.yaml" contains all objects of the component. KKP installs them instead of its own
	// Helm chart, and does not update them. This excludes all other settings of the component.
	// +optional
	ManifestsSecretRef *SecretNameReference `json:"manifestsSecretRef,omitempty"`
}

// SecretNameReference references a Secret by its name.
type SecretNameReference struct {
	// Name is the name of the Secret.
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MinLength=1
	// +kubebuilder:validation:MaxLength=253
	// +kubebuilder:validation:Pattern=`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`
	Name string `json:"name"`
}

// SeedComponentName is the name of a component that KKP installs on a Seed cluster.
type SeedComponentName string

// SeedComponentStatus describes a component that KKP installs on a Seed cluster.
type SeedComponentStatus struct {
	// ObservedGeneration is the generation of the Seed that this status is based on.
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// ManifestSecretName is the name of the Secret with the manifest that KKP installed. It is in
	// the KKP namespace on the Seed cluster.
	// +optional
	ManifestSecretName string `json:"manifestSecretName,omitempty"`

	// ManifestSource tells where the installed manifest comes from. Chart uses the KKP chart
	// with the Seed settings. ChartWithValues also uses values from a Secret. Custom uses
	// a complete manifest from a Secret that KKP leaves unchanged.
	// +optional
	ManifestSource SeedComponentManifestSource `json:"manifestSource,omitempty"`

	// Version is the installed version, or "unknown" if the image has no tag.
	// +optional
	Version string `json:"version,omitempty"`

	// ShippedVersion is the version that belongs to this version of KKP.
	// +optional
	ShippedVersion string `json:"shippedVersion,omitempty"`

	// Warnings are problems that do not stop the component.
	// +optional
	Warnings []SeedComponentWarning `json:"warnings,omitempty"`
}

// +kubebuilder:validation:Enum=Chart;ChartWithValues;Custom

// SeedComponentManifestSource tells where the manifest of a component comes from.
type SeedComponentManifestSource string

const (
	// SeedComponentManifestChart is the Helm chart of KKP with the settings from the Seed.
	SeedComponentManifestChart SeedComponentManifestSource = "Chart"
	// SeedComponentManifestChartWithValues is the Helm chart of KKP with values from a Secret.
	SeedComponentManifestChartWithValues SeedComponentManifestSource = "ChartWithValues"
	// SeedComponentManifestCustom is a complete manifest from a Secret. KKP does not update it.
	SeedComponentManifestCustom SeedComponentManifestSource = "Custom"

	// SeedComponentUnknownVersion is used if the image of a component has no tag.
	SeedComponentUnknownVersion = "unknown"
)

// SeedComponentWarning is a problem that does not stop a component.
type SeedComponentWarning struct {
	// Reason is a short, machine readable name of the problem.
	Reason string `json:"reason"`
	// Message describes the problem and what to do.
	Message string `json:"message"`
}

const (
	// SeedComponentCRDNotReplaced means that a CRD on the Seed cluster has fields or values that
	// the CRD in the manifest does not have, so KKP keeps it.
	SeedComponentCRDNotReplaced = "CRDNotReplaced"
	// SeedComponentCRDLeftBehind means that the component does not need a CRD anymore. KKP keeps it,
	// because Kubernetes would delete all objects of that kind together with the CRD.
	SeedComponentCRDLeftBehind = "CRDLeftBehind"
	// SeedComponentVersionDiffers means that the installed version is not the one that KKP ships.
	SeedComponentVersionDiffers = "VersionDiffers"
	// SeedComponentVersionUnknown means that KKP cannot tell which version is installed.
	SeedComponentVersionUnknown = "VersionUnknown"
	// SeedComponentValueIgnored means that a Helm value has no effect.
	SeedComponentValueIgnored = "ValueIgnored"
)
