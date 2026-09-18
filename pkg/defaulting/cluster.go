/*
Copyright 2020 The Kubermatic Kubernetes Platform contributors.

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

package defaulting

import (
	"context"
	"fmt"

	"dario.cat/mergo"
	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	kubermaticv1helper "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1/helper"
	"k8c.io/kubermatic/sdk/v2/semver"
	"k8c.io/kubermatic/v2/pkg/cni"
	"k8c.io/kubermatic/v2/pkg/provider"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/util/kyverno"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// restoreKeySpecs undoes the field-wise template merge for every key category
// the cluster configured itself. A KeySpec is only meaningful as a whole: merging
// field by field would, for example, add the template's ECDSA curve to a cluster
// that explicitly asked for RSA, and the result would fail validation. The
// template therefore only applies to categories the cluster left unset.
func restoreKeySpecs(spec *kubermaticv1.ClusterSpec, own *kubermaticv1.KeyConfiguration) {
	if own == nil {
		return
	}

	if own.ServiceAccountKey != nil {
		spec.KeyConfiguration.ServiceAccountKey = own.ServiceAccountKey
	}

	if own.Certificates != nil {
		spec.KeyConfiguration.Certificates = own.Certificates
	}
}

// applyTemplateAndSeedDefaults merges the ClusterTemplate (if any) and the Seed's
// defaultComponentSettings into the Cluster spec.
func applyTemplateAndSeedDefaults(spec *kubermaticv1.ClusterSpec, template *kubermaticv1.ClusterTemplate, seed *kubermaticv1.Seed) error {
	// mergo considers a zero value to be unset, so an explicit skipEvictionAfter: 0
	// (which disables the eviction timeout) would be silently replaced by a
	// ClusterTemplate or Seed default.
	explicitSkipEvictionAfter := copySkipEvictionAfter(spec)
	explicitJoinClusterTimeout := copyJoinClusterTimeout(spec)

	// Konnectivity server args of the template and the Seed are resolved whenever
	// the server is reconciled. Copying them into the Cluster would pin them there,
	// and a later change or removal on the Seed would not reach the Cluster anymore.
	ownKonnectivityServerArgs := spec.ComponentsOverride.KonnectivityProxy.ServerArgs

	// If a ClusterTemplate was configured for the Seed, the caller
	// retrieved it for us already and we can use it as the primary
	// source for defaults.
	if template != nil {
		ownKeyConfig := spec.KeyConfiguration.DeepCopy()

		if err := mergo.Merge(spec, template.Spec); err != nil {
			return fmt.Errorf("failed to apply defaulting template to Cluster spec: %w", err)
		}

		restoreKeySpecs(spec, ownKeyConfig)

		// The Cluster did not set a value, so the template's value (if any) now takes
		// precedence and must not be overwritten by the Seed default below.
		if explicitSkipEvictionAfter == nil {
			explicitSkipEvictionAfter = copySkipEvictionAfter(spec)
		}
		if explicitJoinClusterTimeout == nil {
			explicitJoinClusterTimeout = copyJoinClusterTimeout(spec)
		}
	}

	// Checking and applying each field of the ComponentSettings is tedious,
	// so we reuse mergo as well. Even though DefaultComponentSettings is
	// deprecated, we cannot remove its handling here, as the template can
	// be unconfigured (i.e. nil).
	if err := mergo.Merge(&spec.ComponentsOverride, seed.Spec.DefaultComponentSettings); err != nil {
		return fmt.Errorf("failed to apply defaulting template to Cluster spec: %w", err)
	}

	spec.ComponentsOverride.KonnectivityProxy.ServerArgs = ownKonnectivityServerArgs

	if explicitSkipEvictionAfter != nil && spec.ComponentsOverride.MachineController != nil {
		spec.ComponentsOverride.MachineController.SkipEvictionAfter = explicitSkipEvictionAfter
	}

	if explicitJoinClusterTimeout != nil && spec.ComponentsOverride.MachineController != nil {
		spec.ComponentsOverride.MachineController.JoinClusterTimeout = explicitJoinClusterTimeout
	}

	return nil
}

// copySkipEvictionAfter returns a copy of the spec's skipEvictionAfter, or nil if unset.
// A copy is needed because mergo writes into the metav1.Duration it finds in the spec.
func copySkipEvictionAfter(spec *kubermaticv1.ClusterSpec) *metav1.Duration {
	if mc := spec.ComponentsOverride.MachineController; mc != nil && mc.SkipEvictionAfter != nil {
		return &metav1.Duration{Duration: mc.SkipEvictionAfter.Duration}
	}

	return nil
}

// copyJoinClusterTimeout returns a copy of the spec's joinClusterTimeout, or nil if unset,
// for the same reason as copySkipEvictionAfter.
func copyJoinClusterTimeout(spec *kubermaticv1.ClusterSpec) *metav1.Duration {
	if mc := spec.ComponentsOverride.MachineController; mc != nil && mc.JoinClusterTimeout != nil {
		return &metav1.Duration{Duration: mc.JoinClusterTimeout.Duration}
	}

	return nil
}

// DefaultClusterSpec defaults the cluster spec when creating a new cluster.
// Defaults are taken from, in order:
//  1. ClusterTemplate (if given)
//  2. Seed's spec.componentsOverrides
//  3. KubermaticConfiguration's spec.userCluster
//  4. Constants in pkg/controller/operator/defaults
//
// This function assumes that the KubermaticConfiguration has already been defaulted
// (as the KubermaticConfigurationGetter does that automatically), but the Seed
// does not yet need to be defaulted (to the values of the KubermaticConfiguration).
func DefaultClusterSpec(
	ctx context.Context,
	spec *kubermaticv1.ClusterSpec,
	clusterAnnotations map[string]string,
	template *kubermaticv1.ClusterTemplate,
	seed *kubermaticv1.Seed,
	config *kubermaticv1.KubermaticConfiguration,
	cloudProvider provider.CloudProvider,
) error {
	var err error

	// Apply default values to the Seed, just in case.
	if config != nil {
		seed, err = DefaultSeed(seed, config, zap.NewNop().Sugar())
		if err != nil {
			return fmt.Errorf("failed to apply default values to Seed: %w", err)
		}
	}

	if err := applyTemplateAndSeedDefaults(spec, template, seed); err != nil {
		return err
	}

	// mergo fills a nil pointer with the pointer of the template or Seed itself,
	// so copy the value to keep the Cluster from sharing it with a cached object.
	if workloads := spec.ComponentsOverride.UserClusterWorkloads; workloads != nil {
		spec.ComponentsOverride.UserClusterWorkloads = workloads.DeepCopy()
	}

	// Give cloud providers a chance to default their spec.
	if cloudProvider != nil {
		if err := cloudProvider.DefaultCloudSpec(ctx, spec); err != nil {
			return fmt.Errorf("failed to default cloud spec: %w", err)
		}
	}

	// set expose strategy
	if spec.ExposeStrategy == "" {
		spec.ExposeStrategy = seed.Spec.ExposeStrategy
	}

	// Though the caller probably had already determined the datacenter
	// to construct the cloud provider instance, we do not take the DC
	// as a parameter, to keep this function's signature at least somewhat
	// short. But to enforce certain settings, we still need to have the DC.
	datacenter, fieldErr := DatacenterForClusterSpec(spec, seed)
	if fieldErr != nil {
		return fieldErr
	}

	// Set the audit logging settings (skip if cluster has opt-out annotation)
	if clusterAnnotations[kubermaticv1.SkipAuditLoggingEnforcementAnnotation] != "true" {
		// Only apply seed/datacenter audit logging when enforcement is enabled.
		// Without this guard, the webhook would overwrite changes made by the
		// audit-logging-enforcement controller when enforcement is off.
		if datacenter.Spec.EnforceAuditLogging {
			if seed.Spec.AuditLogging != nil {
				spec.AuditLogging = new(kubermaticv1.AuditLoggingSettings)
				(*seed.Spec.AuditLogging).DeepCopyInto(spec.AuditLogging)
			} else if spec.AuditLogging == nil {
				spec.AuditLogging = &kubermaticv1.AuditLoggingSettings{}
			}
			spec.AuditLogging.Enabled = true

			if datacenter.Spec.EnforcedAuditWebhookSettings != nil {
				spec.AuditLogging.WebhookBackend = datacenter.Spec.EnforcedAuditWebhookSettings
			}
		}
	}

	// Enforce PodSecurityPolicy
	if datacenter.Spec.EnforcePodSecurityPolicy {
		spec.UsePodSecurityPolicyAdmissionPlugin = true
	}

	// Ensure provider name matches the given spec
	providerName, err := kubermaticv1helper.ClusterCloudProviderName(spec.Cloud)
	if err != nil {
		return fmt.Errorf("failed to determine cloud provider: %w", err)
	}

	spec.Cloud.ProviderName = providerName

	// Kubernetes dashboard is enabled by default.
	if spec.KubernetesDashboard == nil {
		spec.KubernetesDashboard = &kubermaticv1.KubernetesDashboard{
			Enabled: true,
		}
	}

	// Enable KubeLB if it is enforced by the datacenter.
	if datacenter.Spec.KubeLB != nil && datacenter.Spec.KubeLB.Enforced != nil && *datacenter.Spec.KubeLB.Enforced {
		if spec.KubeLB == nil {
			spec.KubeLB = &kubermaticv1.KubeLB{
				Enabled:              true,
				UseLoadBalancerClass: ptr.To(datacenter.Spec.KubeLB.UseLoadBalancerClass),
				EnableGatewayAPI:     ptr.To(datacenter.Spec.KubeLB.EnableGatewayAPI),
			}
		} else {
			// Enforcement only ensures that the KubeLB is enabled. Users can still change the other settings for KubeLB.
			spec.KubeLB.Enabled = true
		}
	}

	kyvernoEnforcement := kyverno.GetEnforcement(
		datacenter.Spec.Kyverno,
		seed.Spec.Kyverno,
		config.Spec.UserCluster.Kyverno,
	)
	if kyvernoEnforcement.Enforced {
		if spec.Kyverno == nil {
			spec.Kyverno = &kubermaticv1.KyvernoSettings{}
		}
		spec.Kyverno.Enabled = true
	}

	// Default EventRateLimit admission plugin from global config
	defaultEventRateLimitPlugin(spec, config)

	// Add default CNI plugin settings if not present.
	if spec.CNIPlugin == nil {
		if spec.Cloud.Edge != nil {
			spec.CNIPlugin = &kubermaticv1.CNIPluginSettings{
				Type:    kubermaticv1.CNIPluginTypeCanal,
				Version: cni.GetDefaultCNIPluginVersion(kubermaticv1.CNIPluginTypeCanal),
			}
		} else {
			spec.CNIPlugin = &kubermaticv1.CNIPluginSettings{
				Type:    kubermaticv1.CNIPluginTypeCilium,
				Version: cni.GetDefaultCNIPluginVersion(kubermaticv1.CNIPluginTypeCilium),
			}
		}
	} else if spec.CNIPlugin.Version == "" {
		spec.CNIPlugin.Version = cni.GetDefaultCNIPluginVersion(spec.CNIPlugin.Type)
	}

	// default cluster networking parameters
	spec.ClusterNetwork = DefaultClusterNetwork(spec.ClusterNetwork, kubermaticv1.ProviderType(spec.Cloud.ProviderName), spec.ExposeStrategy, spec.Version)
	return nil
}

// GetDefaultingClusterTemplate returns the ClusterTemplate that is referenced by the Seed.
// Note that this can return nil if no template is configured yet (this is not considered
// an error).
func GetDefaultingClusterTemplate(ctx context.Context, client ctrlruntimeclient.Reader, seed *kubermaticv1.Seed) (*kubermaticv1.ClusterTemplate, error) {
	if seed.Spec.DefaultClusterTemplate == "" {
		return nil, nil
	}

	tpl := kubermaticv1.ClusterTemplate{}
	key := types.NamespacedName{Namespace: seed.Namespace, Name: seed.Spec.DefaultClusterTemplate}
	if err := client.Get(ctx, key, &tpl); err != nil {
		return nil, fmt.Errorf("failed to get ClusterTemplate: %w", err)
	}

	if scope := tpl.Labels["scope"]; scope != kubermaticv1.SeedTemplateScope {
		return nil, fmt.Errorf("invalid scope of default cluster template, is %q but must be %q", scope, kubermaticv1.SeedTemplateScope)
	}

	return &tpl, nil
}

func DatacenterForClusterSpec(spec *kubermaticv1.ClusterSpec, seed *kubermaticv1.Seed) (*kubermaticv1.Datacenter, *field.Error) {
	datacenterName := spec.Cloud.DatacenterName
	if datacenterName == "" {
		return nil, field.Required(field.NewPath("spec", "cloud", "dc"), "no datacenter name specified")
	}

	for dcName, dc := range seed.Spec.Datacenters {
		if dcName == datacenterName {
			return &dc, nil
		}
	}

	return nil, field.Invalid(field.NewPath("spec", "cloud", "dc"), datacenterName, "invalid datacenter name")
}

func DefaultClusterNetwork(specClusterNetwork kubermaticv1.ClusterNetworkingConfig, provider kubermaticv1.ProviderType, exposeStrategy kubermaticv1.ExposeStrategy, clusterVersion semver.Semver) kubermaticv1.ClusterNetworkingConfig {
	if specClusterNetwork.IPFamily == "" {
		if len(specClusterNetwork.Pods.CIDRBlocks) < 2 {
			// single / no pods CIDR means IPv4-only (IPv6-only is not supported yet and not allowed by cluster validation)
			specClusterNetwork.IPFamily = kubermaticv1.IPFamilyIPv4
		} else {
			// more than one pods CIDR means dual-stack (multiple IPv4 CIDRs are not allowed by cluster validation)
			specClusterNetwork.IPFamily = kubermaticv1.IPFamilyDualStack
		}
	}

	if len(specClusterNetwork.Pods.CIDRBlocks) == 0 {
		if specClusterNetwork.IPFamily == kubermaticv1.IPFamilyDualStack {
			specClusterNetwork.Pods.CIDRBlocks = []string{resources.GetDefaultPodCIDRIPv4(provider), resources.DefaultClusterPodsCIDRIPv6}
		} else {
			specClusterNetwork.Pods.CIDRBlocks = []string{resources.GetDefaultPodCIDRIPv4(provider)}
		}
	}
	if len(specClusterNetwork.Services.CIDRBlocks) == 0 {
		if specClusterNetwork.IPFamily == kubermaticv1.IPFamilyDualStack {
			specClusterNetwork.Services.CIDRBlocks = []string{resources.GetDefaultServicesCIDRIPv4(provider), resources.DefaultClusterServicesCIDRIPv6}
		} else {
			specClusterNetwork.Services.CIDRBlocks = []string{resources.GetDefaultServicesCIDRIPv4(provider)}
		}
	}

	if specClusterNetwork.NodeCIDRMaskSizeIPv4 == nil && specClusterNetwork.Pods.HasIPv4CIDR() {
		specClusterNetwork.NodeCIDRMaskSizeIPv4 = ptr.To[int32](resources.DefaultNodeCIDRMaskSizeIPv4)
	}
	if specClusterNetwork.NodeCIDRMaskSizeIPv6 == nil && specClusterNetwork.Pods.HasIPv6CIDR() {
		specClusterNetwork.NodeCIDRMaskSizeIPv6 = ptr.To[int32](resources.DefaultNodeCIDRMaskSizeIPv6)
	}

	if specClusterNetwork.ProxyMode == "" {
		specClusterNetwork.ProxyMode = resources.GetDefaultProxyMode(provider, clusterVersion)
	}

	if specClusterNetwork.ProxyMode == resources.IPVSProxyMode {
		if specClusterNetwork.IPVS == nil {
			specClusterNetwork.IPVS = &kubermaticv1.IPVSConfiguration{}
		}
		if specClusterNetwork.IPVS.StrictArp == nil {
			specClusterNetwork.IPVS.StrictArp = ptr.To(true)
		}
	}

	if specClusterNetwork.NodeLocalDNSCacheEnabled == nil {
		specClusterNetwork.NodeLocalDNSCacheEnabled = ptr.To(resources.DefaultNodeLocalDNSCacheEnabled)
	}

	if specClusterNetwork.DNSDomain == "" {
		specClusterNetwork.DNSDomain = "cluster.local"
	}

	if exposeStrategy == kubermaticv1.ExposeStrategyTunneling {
		if specClusterNetwork.TunnelingAgentIP == "" {
			specClusterNetwork.TunnelingAgentIP = resources.DefaultTunnelingAgentIP
		}
	}

	return specClusterNetwork
}

// defaultEventRateLimitPlugin applies global EventRateLimit admission plugin settings to the cluster spec.
func defaultEventRateLimitPlugin(spec *kubermaticv1.ClusterSpec, config *kubermaticv1.KubermaticConfiguration) {
	if config == nil || config.Spec.UserCluster.AdmissionPlugins == nil ||
		config.Spec.UserCluster.AdmissionPlugins.EventRateLimit == nil {
		return
	}

	erl := config.Spec.UserCluster.AdmissionPlugins.EventRateLimit
	isEnforced := erl.Enforced != nil && *erl.Enforced

	isEnabled := spec.IsEventRateLimitAdmissionPluginEnabled()

	// If enforced, enable the plugin
	if isEnforced {
		spec.UseEventRateLimitAdmissionPlugin = true
		isEnabled = true
	}

	// Apply enabled default if not already enabled
	if !isEnabled && erl.Enabled != nil && *erl.Enabled {
		spec.UseEventRateLimitAdmissionPlugin = true
		isEnabled = true
	}

	// Apply configuration:
	// - If enforced AND defaultConfig is set: always apply (overwrite user config)
	// - If not enforced: only apply if user hasn't specified config
	if isEnabled && erl.DefaultConfig != nil {
		if isEnforced || spec.EventRateLimitConfig == nil {
			spec.EventRateLimitConfig = erl.DefaultConfig.DeepCopy()
		}
	}
}
