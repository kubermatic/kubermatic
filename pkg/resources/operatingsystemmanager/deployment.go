/*
Copyright 2021 The Kubermatic Kubernetes Platform contributors.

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

package operatingsystemmanager

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	semverlib "github.com/Masterminds/semver/v3"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	kubermaticv1helper "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1/helper"
	"k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/apiserver"
	"k8c.io/kubermatic/v2/pkg/resources/registry"
	"k8c.io/machine-controller/sdk/providerconfig"
	"k8c.io/reconciler/pkg/reconciling"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
)

var controllerResourceRequirements = map[string]*corev1.ResourceRequirements{
	resources.OperatingSystemManagerContainerName: {
		Requests: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("128Mi"),
			corev1.ResourceCPU:    resource.MustParse("50m"),
		},
		Limits: corev1.ResourceList{
			corev1.ResourceMemory: resource.MustParse("512Mi"),
			corev1.ResourceCPU:    resource.MustParse("1"),
		},
	},
}

const (
	// v1.12.0-10-gd95684bfff17 (10 commits after v1.12.0), updated by kkp-bump:
	// https://github.com/kubermatic/operating-system-manager/compare/v1.12.0...d95684bfff179e99d23cfbb3be15dd9ab43dee5b
	Tag = "d95684bfff179e99d23cfbb3be15dd9ab43dee5b"
)

type operatingSystemManagerData interface {
	GetGlobalSecretKeySelectorValue(configVar *providerconfig.GlobalSecretKeySelector, key string) (string, error)
	Cluster() *kubermaticv1.Cluster
	RewriteImage(string) (string, error)
	NodeLocalDNSCacheEnabled() bool
	GetCSIMigrationFeatureGates(version *semverlib.Version) []string
	DC() *kubermaticv1.Datacenter
	ComputedNodePortRange() string
	OperatingSystemManagerImageTag() string
	OperatingSystemManagerImageRepository() string
	OperatingSystemManagerDefaultOSPsDisabled() bool
	DRAEnabled() bool
	SupportsFailureDomainZoneAntiAffinity() bool
}

// DeploymentReconciler returns the function to create and update the operating system manager deployment.
func DeploymentReconciler(data operatingSystemManagerData) reconciling.NamedDeploymentReconcilerFactory {
	return func() (string, reconciling.DeploymentReconciler) {
		return resources.OperatingSystemManagerDeploymentName, func(in *appsv1.Deployment) (*appsv1.Deployment, error) {
			_, creator := DeploymentReconcilerWithoutInitWrapper(data)()
			deployment, err := creator(in)
			if err != nil {
				return nil, err
			}

			deployment.Spec.Template, err = apiserver.IsRunningWrapper(data, deployment.Spec.Template, sets.New(resources.OperatingSystemManagerContainerName))
			if err != nil {
				return nil, fmt.Errorf("failed to add apiserver.IsRunningWrapper: %w", err)
			}

			return deployment, nil
		}
	}
}

// DeploymentReconcilerWithoutInitWrapper returns the function to create and update the operating system manager deployment without the
// wrapper that checks for apiserver availability. This allows to adjust the command.
func DeploymentReconcilerWithoutInitWrapper(data operatingSystemManagerData) reconciling.NamedDeploymentReconcilerFactory {
	return func() (string, reconciling.DeploymentReconciler) {
		return resources.OperatingSystemManagerDeploymentName, func(dep *appsv1.Deployment) (*appsv1.Deployment, error) {
			var err error

			baseLabels := resources.BaseAppLabels(resources.OperatingSystemManagerDeploymentName, nil)
			kubernetes.EnsureLabels(dep, baseLabels)

			hostAntiAffinity := kubermaticv1.AntiAffinityType(kubermaticv1.AntiAffinityTypePreferred)
			zoneAntiAffinity := kubermaticv1.AntiAffinityType(kubermaticv1.AntiAffinityTypePreferred)
			dep.Spec.Replicas = resources.Int32(1)
			override := data.Cluster().Spec.ComponentsOverride.OperatingSystemManager
			if override != nil {
				hostAntiAffinity = override.HostAntiAffinity
				zoneAntiAffinity = override.ZoneAntiAffinity
				if override.Replicas != nil {
					dep.Spec.Replicas = override.Replicas
				}
				dep.Spec.Template.Spec.Tolerations = override.Tolerations
			}
			dep.Spec.Selector = &metav1.LabelSelector{
				MatchLabels: baseLabels,
			}

			kubernetes.EnsureAnnotations(&dep.Spec.Template, map[string]string{
				"prometheus.io/scrape":                 "true",
				"prometheus.io/path":                   "/metrics",
				"prometheus.io/port":                   "8080",
				resources.ClusterLastRestartAnnotation: data.Cluster().Annotations[resources.ClusterLastRestartAnnotation],
			})

			clusterDNSIP := resources.NodeLocalDNSCacheAddress
			if !data.NodeLocalDNSCacheEnabled() {
				clusterDNSIP, err = resources.UserClusterDNSResolverIP(data.Cluster())
				if err != nil {
					return nil, err
				}
			}

			envVars, err := getEnvVars(data)
			if err != nil {
				return nil, err
			}

			dep.Spec.Template.Spec.InitContainers = []corev1.Container{}

			cloudProviderName, err := kubermaticv1helper.ClusterCloudProviderName(data.Cluster().Spec.Cloud)
			if err != nil {
				return nil, err
			}

			var podCidr string
			if len(data.Cluster().Spec.ClusterNetwork.Pods.CIDRBlocks) > 0 {
				podCidr = data.Cluster().Spec.ClusterNetwork.Pods.CIDRBlocks[0]
			}

			cs := &clusterSpec{
				Name:             data.Cluster().Name,
				clusterDNSIP:     clusterDNSIP,
				containerRuntime: data.Cluster().Spec.ContainerRuntime,
				cloudProvider:    cloudProviderName,
				podCidr:          podCidr,
				nodePortRange:    data.ComputedNodePortRange(),
			}

			repository := registry.Must(data.RewriteImage(resources.RegistryQuay + "/kubermatic/operating-system-manager"))
			if r := data.OperatingSystemManagerImageRepository(); r != "" {
				repository = r
			}
			tag := Tag
			if t := data.OperatingSystemManagerImageTag(); t != "" {
				tag = t
			}

			dep.Spec.Template.Spec.SecurityContext = &corev1.PodSecurityContext{
				RunAsNonRoot: resources.Bool(true),
				RunAsUser:    resources.Int64(65534),
				RunAsGroup:   resources.Int64(65534),
				FSGroup:      resources.Int64(65534),
				SeccompProfile: &corev1.SeccompProfile{
					Type: corev1.SeccompProfileTypeRuntimeDefault,
				},
			}

			dep.Spec.Template.Spec.Containers = []corev1.Container{
				{
					Name:    resources.OperatingSystemManagerContainerName,
					Image:   repository + ":" + tag,
					Command: []string{"/usr/local/bin/osm-controller"},
					Args:    getFlags(data, cs),
					Env:     envVars,
					LivenessProbe: &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							HTTPGet: &corev1.HTTPGetAction{
								Path:   "/healthz",
								Port:   intstr.FromInt(8085),
								Scheme: corev1.URISchemeHTTP,
							},
						},
						FailureThreshold:    3,
						InitialDelaySeconds: 15,
						PeriodSeconds:       10,
						SuccessThreshold:    1,
						TimeoutSeconds:      15,
					},
					ReadinessProbe: &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							HTTPGet: &corev1.HTTPGetAction{
								Path:   "/readyz",
								Port:   intstr.FromInt(8085),
								Scheme: corev1.URISchemeHTTP,
							},
						},
						FailureThreshold:    3,
						InitialDelaySeconds: 15,
						PeriodSeconds:       10,
						SuccessThreshold:    1,
						TimeoutSeconds:      15,
					},
					VolumeMounts: []corev1.VolumeMount{
						{
							Name:      resources.OperatingSystemManagerKubeconfigSecretName,
							MountPath: "/etc/kubernetes/kubeconfig",
							ReadOnly:  true,
						},
					},
					SecurityContext: &corev1.SecurityContext{
						AllowPrivilegeEscalation: resources.Bool(false),
						ReadOnlyRootFilesystem:   resources.Bool(true),
						Capabilities: &corev1.Capabilities{
							Drop: []corev1.Capability{
								corev1.Capability("ALL"),
							},
						},
					},
				},
			}

			dep.Spec.Template.Spec.Volumes = []corev1.Volume{getKubeconfigVolume()}

			dep.Spec.Template.Spec.ServiceAccountName = serviceAccountName

			err = resources.SetResourceRequirements(dep.Spec.Template.Spec.Containers, controllerResourceRequirements, resources.GetOverrides(data.Cluster().Spec.ComponentsOverride), dep.Annotations)
			if err != nil {
				return nil, fmt.Errorf("failed to set resource requirements: %w", err)
			}

			if dep.Spec.Replicas != nil && *dep.Spec.Replicas > 1 {
				dep.Spec.Template.Spec.Affinity = resources.HostnameAntiAffinity(resources.OperatingSystemManagerDeploymentName, hostAntiAffinity)
				if data.SupportsFailureDomainZoneAntiAffinity() {
					failureDomainZoneAntiAffinity := resources.FailureDomainZoneAntiAffinity(resources.OperatingSystemManagerDeploymentName, zoneAntiAffinity)
					dep.Spec.Template.Spec.Affinity = resources.MergeAffinities(dep.Spec.Template.Spec.Affinity, failureDomainZoneAntiAffinity)
				}
			}

			return dep, nil
		}
	}
}

type clusterSpec struct {
	Name             string
	clusterDNSIP     string
	containerRuntime string
	cloudProvider    string
	nodePortRange    string
	podCidr          string
}

func getFlags(data operatingSystemManagerData, cs *clusterSpec) []string {
	flags := []string{
		"-kubeconfig", "/etc/kubernetes/kubeconfig/kubeconfig",
		"-health-probe-address", "0.0.0.0:8085",
		"-metrics-address", "0.0.0.0:8080",
		"-namespace", "kube-system",
	}

	if cs != nil {
		flags = append(flags, "-cluster-dns", cs.clusterDNSIP)

		if cs.containerRuntime != "" {
			flags = append(flags, "-container-runtime", cs.containerRuntime)
		}
	}

	if extCloudProvider := data.Cluster().Spec.Features[kubermaticv1.ClusterFeatureExternalCloudProvider]; extCloudProvider {
		flags = append(flags, "-external-cloud-provider")
	}

	nodeSettings := data.DC().Node

	flags = appendContainerRuntimeFlags(flags, data)

	flags = appendProxyFlags(flags, nodeSettings, data.Cluster())

	kubeletFeatureGates := []string{}
	if csiMigrationFeatureGates := data.GetCSIMigrationFeatureGates(nil); len(csiMigrationFeatureGates) > 0 {
		kubeletFeatureGates = append(kubeletFeatureGates, csiMigrationFeatureGates...)
	}

	if data.DRAEnabled() {
		kubeletFeatureGates = append(kubeletFeatureGates, "DynamicResourceAllocation=true")
	}

	if len(kubeletFeatureGates) > 0 {
		flags = append(flags, "-node-kubelet-feature-gates", strings.Join(kubeletFeatureGates, ","))
	}

	if imagePullSecret := data.Cluster().Spec.ImagePullSecret; imagePullSecret != nil {
		flags = append(flags, "-node-registry-credentials-secret", fmt.Sprintf("%s/%s", imagePullSecret.Namespace, imagePullSecret.Name))
	}

	if disableDefaultOSP := data.OperatingSystemManagerDefaultOSPsDisabled(); disableDefaultOSP {
		flags = append(flags, "-disable-default-osps")
	}

	return flags
}

const (
	flagHTTPProxy = "-node-http-proxy"
	flagNoProxy   = "-node-no-proxy"
)

// appendProxyFlags adds HTTP and no-proxy flags from nodeSettings and cluster to the
// provided flags slice. Cluster settings take precedence over nodeSettings when both exist.
// Returns the updated flags slice.
func appendProxyFlags(flags []string, nodeSettings *kubermaticv1.NodeSettings, cluster *kubermaticv1.Cluster) []string {
	if nodeSettings == nil && cluster == nil {
		return flags
	}

	flagsMap := make(map[string]string)
	if nodeSettings != nil {
		if httpProxy := nodeSettings.HTTPProxy; !httpProxy.Empty() {
			flagsMap[flagHTTPProxy] = nodeSettings.HTTPProxy.String()
		}
		if noProxy := nodeSettings.NoProxy; !noProxy.Empty() {
			flagsMap[flagNoProxy] = nodeSettings.NoProxy.String()
		}
	}

	if cluster != nil {
		osm := cluster.Spec.ComponentsOverride.OperatingSystemManager
		if osm != nil {
			if httpProxy := osm.Proxy.HTTPProxy; httpProxy != nil && !httpProxy.Empty() {
				flagsMap[flagHTTPProxy] = httpProxy.String()
			}

			if noProxy := osm.Proxy.NoProxy; noProxy != nil && !noProxy.Empty() {
				flagsMap[flagNoProxy] = noProxy.String()
			}
		}
	}

	// sort the flags for a stable order, otherwise the Deployment would be updated
	// whenever the map iteration order changes
	for _, flag := range slices.Sorted(maps.Keys(flagsMap)) {
		flags = append(flags, flag, flagsMap[flag])
	}

	return flags
}

func getEnvVars(data operatingSystemManagerData) ([]corev1.EnvVar, error) {
	refTo := func(key string) *corev1.EnvVarSource {
		return &corev1.EnvVarSource{
			SecretKeyRef: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: resources.ClusterCloudCredentialsSecretName,
				},
				Key: key,
			},
		}
	}

	optionalRefTo := func(key string) *corev1.EnvVarSource {
		ref := refTo(key)
		ref.SecretKeyRef.Optional = ptr.To(true)

		return ref
	}

	var vars []corev1.EnvVar
	if data.Cluster().Spec.Cloud.Azure != nil {
		vars = append(vars, corev1.EnvVar{Name: "AZURE_CLIENT_ID", ValueFrom: refTo(resources.AzureClientID)})
		vars = append(vars, corev1.EnvVar{Name: "AZURE_CLIENT_SECRET", ValueFrom: refTo(resources.AzureClientSecret)})
		vars = append(vars, corev1.EnvVar{Name: "AZURE_TENANT_ID", ValueFrom: refTo(resources.AzureTenantID)})
		vars = append(vars, corev1.EnvVar{Name: "AZURE_SUBSCRIPTION_ID", ValueFrom: refTo(resources.AzureSubscriptionID)})
	}
	if data.Cluster().Spec.Cloud.Baremetal != nil && data.Cluster().Spec.Cloud.Baremetal.Tinkerbell != nil {
		vars = append(vars, corev1.EnvVar{Name: "TINK_KUBECONFIG", ValueFrom: refTo(resources.TinkerbellKubeconfig)})
	}
	if data.Cluster().Spec.Cloud.Openstack != nil {
		vars = append(vars, corev1.EnvVar{Name: "OS_AUTH_URL", Value: data.DC().Spec.Openstack.AuthURL})
		vars = append(vars, corev1.EnvVar{Name: "OS_USER_NAME", ValueFrom: refTo(resources.OpenstackUsername)})
		vars = append(vars, corev1.EnvVar{Name: "OS_PASSWORD", ValueFrom: refTo(resources.OpenstackPassword)})
		vars = append(vars, corev1.EnvVar{Name: "OS_DOMAIN_NAME", ValueFrom: refTo(resources.OpenstackDomain)})
		vars = append(vars, corev1.EnvVar{Name: "OS_PROJECT_NAME", ValueFrom: optionalRefTo(resources.OpenstackProject)})
		vars = append(vars, corev1.EnvVar{Name: "OS_PROJECT_ID", ValueFrom: optionalRefTo(resources.OpenstackProjectID)})
		vars = append(vars, corev1.EnvVar{Name: "OS_APPLICATION_CREDENTIAL_ID", ValueFrom: optionalRefTo(resources.OpenstackApplicationCredentialID)})
		vars = append(vars, corev1.EnvVar{Name: "OS_APPLICATION_CREDENTIAL_SECRET", ValueFrom: optionalRefTo(resources.OpenstackApplicationCredentialSecret)})
	}
	if data.Cluster().Spec.Cloud.VSphere != nil {
		vars = append(vars, corev1.EnvVar{Name: "VSPHERE_ADDRESS", Value: data.DC().Spec.VSphere.Endpoint})
		vars = append(vars, corev1.EnvVar{Name: "VSPHERE_USERNAME", ValueFrom: refTo(resources.VsphereUsername)})
		vars = append(vars, corev1.EnvVar{Name: "VSPHERE_PASSWORD", ValueFrom: refTo(resources.VspherePassword)})
	}
	if data.Cluster().Spec.Cloud.GCP != nil {
		vars = append(vars, corev1.EnvVar{Name: "GOOGLE_SERVICE_ACCOUNT", ValueFrom: refTo(resources.GCPServiceAccount)})
	}
	if data.Cluster().Spec.Cloud.Kubevirt != nil {
		vars = append(vars, corev1.EnvVar{Name: "KUBEVIRT_KUBECONFIG", ValueFrom: refTo(resources.KubeVirtKubeconfig)})
	}

	return resources.SanitizeEnvVars(vars), nil
}

func getContainerdFlags(crid *kubermaticv1.ContainerRuntimeOpts) []string {
	flags := make([]string, 0)
	if crid == nil {
		return flags
	}
	// If enableNonRootDeviceOwnership is true, we add the flag to enable device ownership from security context.
	if crid.EnableNonRootDeviceOwnership {
		flags = append(flags, "-device-ownership-from-security-context")
	}

	if crid.ContainerdRegistryMirrors == nil || len(crid.ContainerdRegistryMirrors.Registries) == 0 {
		return flags
	}

	var registries []string

	// fetch all keys from the map and sort them
	// for stable order.
	for registry := range crid.ContainerdRegistryMirrors.Registries {
		registries = append(registries, registry)
	}

	slices.Sort(registries)

	for _, registry := range registries {
		for _, endpoint := range crid.ContainerdRegistryMirrors.Registries[registry].Mirrors {
			flags = append(flags, fmt.Sprintf("-node-containerd-registry-mirrors=%s=%s", registry, endpoint))
		}
	}

	return flags
}

// appendContainerRuntimeFlags updates given flags array to include OSM flags for container-runtime configurations.
// Individual flags in cluster take precedence over the same flags defined in datacenter.
func appendContainerRuntimeFlags(flags []string, data operatingSystemManagerData) []string {
	containerRuntimeFlags := make(map[string]string)
	var nodeSettings *kubermaticv1.NodeSettings
	if dc := data.DC(); dc != nil {
		nodeSettings = dc.Node
	}

	if nodeSettings != nil {
		if len(nodeSettings.InsecureRegistries) > 0 {
			containerRuntimeFlags["-node-insecure-registries"] = strings.Join(nodeSettings.InsecureRegistries, ",")
		}

		if len(nodeSettings.RegistryMirrors) > 0 {
			containerRuntimeFlags["-node-registry-mirrors"] = strings.Join(nodeSettings.RegistryMirrors, ",")
		}

		if nodeSettings.PauseImage != "" {
			containerRuntimeFlags["-pause-image"] = nodeSettings.PauseImage
		}
	}

	if c := data.Cluster(); c != nil {
		ctrOpts := c.Spec.ContainerRuntimeOpts
		if ctrOpts != nil {
			if len(ctrOpts.InsecureRegistries) > 0 {
				containerRuntimeFlags["-node-insecure-registries"] = strings.Join(ctrOpts.InsecureRegistries, ",")
			}

			if len(ctrOpts.RegistryMirrors) > 0 {
				containerRuntimeFlags["-node-registry-mirrors"] = strings.Join(ctrOpts.RegistryMirrors, ",")
			}

			if ctrOpts.PauseImage != "" {
				containerRuntimeFlags["-pause-image"] = ctrOpts.PauseImage
			}
		}
	}

	for _, flag := range slices.Sorted(maps.Keys(containerRuntimeFlags)) {
		flags = append(flags, flag, containerRuntimeFlags[flag])
	}

	containerdFlags := containerdFlags(nodeSettings, data.Cluster())
	flags = append(flags, containerdFlags...)

	return flags
}

func containerdFlags(nodeSettings *kubermaticv1.NodeSettings, cluster *kubermaticv1.Cluster) []string {
	if cluster != nil && cluster.Spec.ContainerRuntimeOpts != nil {
		return getContainerdFlags(cluster.Spec.ContainerRuntimeOpts)
	}
	if nodeSettings != nil {
		return getContainerdFlags(&nodeSettings.ContainerRuntimeOpts)
	}
	return []string{}
}
