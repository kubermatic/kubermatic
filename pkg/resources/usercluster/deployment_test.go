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

package usercluster

import (
	"encoding/json"
	"slices"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/features"
	kkpresources "k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/test/diff"
	"k8c.io/kubermatic/v2/pkg/version/kubermatic"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
)

func TestAdminDisabledGatewayAPIProtection(t *testing.T) {
	configWith := func(disabled bool) *kubermaticv1.KubermaticConfiguration {
		return &kubermaticv1.KubermaticConfiguration{
			Spec: kubermaticv1.KubermaticConfigurationSpec{
				UserCluster: kubermaticv1.KubermaticUserClusterConfiguration{
					KubeLB: kubermaticv1.KubeLBConfiguration{DisableGatewayAPIProtection: disabled},
				},
			},
		}
	}
	dcWith := func(disabled bool) *kubermaticv1.Datacenter {
		return &kubermaticv1.Datacenter{
			Spec: kubermaticv1.DatacenterSpec{
				KubeLB: &kubermaticv1.KubeLBDatacenterSettings{DisableGatewayAPIProtection: disabled},
			},
		}
	}

	testCases := []struct {
		name     string
		config   *kubermaticv1.KubermaticConfiguration
		dc       *kubermaticv1.Datacenter
		expected bool
	}{
		{
			name:     "nothing configured keeps the guard",
			config:   configWith(false),
			dc:       dcWith(false),
			expected: false,
		},
		{
			name:     "the KubermaticConfiguration disables it for every datacenter",
			config:   configWith(true),
			dc:       dcWith(false),
			expected: true,
		},
		{
			name:     "a single datacenter disables it",
			config:   configWith(false),
			dc:       dcWith(true),
			expected: true,
		},
		{
			// Neither level can re-enable what the other turned off.
			name:     "both disabling it is still disabled",
			config:   configWith(true),
			dc:       dcWith(true),
			expected: true,
		},
		{
			// The common case.
			name:     "missing kubeLB settings keep the guard",
			config:   &kubermaticv1.KubermaticConfiguration{},
			dc:       &kubermaticv1.Datacenter{},
			expected: false,
		},
		{
			name:     "nil configuration and datacenter keep the guard",
			expected: false,
		},
		{
			name:     "a nil configuration does not hide the datacenter setting",
			dc:       dcWith(true),
			expected: true,
		},
		{
			name:     "a nil datacenter does not hide the configuration setting",
			config:   configWith(true),
			expected: true,
		},
	}

	for _, test := range testCases {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()

			if got := adminDisabledGatewayAPIProtection(test.config, test.dc); got != test.expected {
				t.Errorf("expected %v, got %v", test.expected, got)
			}
		})
	}
}

func TestKubeVirtAcceleratorQuotaArgument(t *testing.T) {
	testCases := []struct {
		name         string
		kubeVirt     bool
		enabled      bool
		wantArgument bool
	}{
		{
			name:     "disabled",
			kubeVirt: true,
		},
		{
			name:         "enabled",
			kubeVirt:     true,
			enabled:      true,
			wantArgument: true,
		},
		{
			name:    "not rendered for another provider",
			enabled: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			data := newDeploymentTestData(tc.kubeVirt, tc.enabled)
			_, reconcile := DeploymentReconciler(data)()

			deployment, err := reconcile(&appsv1.Deployment{})
			if err != nil {
				t.Fatalf("failed to reconcile user-cluster-controller deployment: %v", err)
			}

			hasArgument := deploymentContainsArgument(deployment, "-kubevirt-accelerator-quota")
			if hasArgument != tc.wantArgument {
				t.Fatalf("expected accelerator quota argument present=%t, got %t", tc.wantArgument, hasArgument)
			}
		})
	}
}

func TestWebTerminalServiceAccountArgument(t *testing.T) {
	configWith := func(featureGates map[string]bool) *kubermaticv1.KubermaticConfiguration {
		return &kubermaticv1.KubermaticConfiguration{
			Spec: kubermaticv1.KubermaticConfigurationSpec{FeatureGates: featureGates},
		}
	}

	testCases := []struct {
		name         string
		config       *kubermaticv1.KubermaticConfiguration
		wantArgument bool
	}{
		{
			name: "no configuration",
		},
		{
			name:   "feature gate not set",
			config: configWith(nil),
		},
		{
			name:   "feature gate disabled",
			config: configWith(map[string]bool{features.WebTerminalServiceAccount: false}),
		},
		{
			name:   "another feature gate enabled",
			config: configWith(map[string]bool{features.OpenIDAuthPlugin: true}),
		},
		{
			name:         "feature gate enabled",
			config:       configWith(map[string]bool{features.WebTerminalServiceAccount: true}),
			wantArgument: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			data := newDeploymentTestDataBuilder(false).WithKubermaticConfiguration(tc.config).Build()
			_, reconcile := DeploymentReconciler(data)()

			deployment, err := reconcile(&appsv1.Deployment{})
			if err != nil {
				t.Fatalf("failed to reconcile user-cluster-controller deployment: %v", err)
			}

			hasArgument := deploymentContainsArgument(deployment, "-web-terminal-serviceaccount=true")
			if hasArgument != tc.wantArgument {
				t.Fatalf("expected web terminal ServiceAccount argument present=%t, got %t", tc.wantArgument, hasArgument)
			}
		})
	}
}

func TestDisableFlatcarUpdateOperatorArgument(t *testing.T) {
	const argument = "-disable-flatcar-update-operator=true"

	conf := func(disabled bool) *kubermaticv1.FlatcarUpdateOperatorSettings {
		return &kubermaticv1.FlatcarUpdateOperatorSettings{Disabled: ptr.To(disabled)}
	}

	testCases := []struct {
		name         string
		cluster      *kubermaticv1.FlatcarUpdateOperatorSettings
		dc           *kubermaticv1.FlatcarUpdateOperatorSettings
		seed         *kubermaticv1.FlatcarUpdateOperatorSettings
		global       *kubermaticv1.FlatcarUpdateOperatorSettings
		wantArgument bool
	}{
		{
			name: "operator enabled by default",
		},
		{
			name:         "disabled on the cluster",
			cluster:      conf(true),
			wantArgument: true,
		},
		{
			name:         "disabled globally, cluster unset",
			global:       conf(true),
			wantArgument: true,
		},
		{
			name:         "disabled on the seed, cluster unset",
			seed:         conf(true),
			wantArgument: true,
		},
		{
			name:         "disabled on the datacenter, cluster unset",
			dc:           conf(true),
			wantArgument: true,
		},
		{
			name:    "cluster opts back in against a global disable",
			cluster: conf(false),
			global:  conf(true),
		},
		{
			name: "datacenter opts back in against a seed disable",
			dc:   conf(false),
			seed: conf(true),
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			data := newDeploymentTestData(false, false)
			data.Cluster().Spec.FlatcarUpdateOperator = tc.cluster
			data.DC().Spec.FlatcarUpdateOperator = tc.dc
			data.Seed().Spec.FlatcarUpdateOperator = tc.seed
			if tc.global != nil {
				data.KubermaticConfiguration().Spec.UserCluster.FlatcarUpdateOperator = tc.global
			}

			_, reconcile := DeploymentReconciler(data)()

			deployment, err := reconcile(&appsv1.Deployment{})
			if err != nil {
				t.Fatalf("failed to reconcile user-cluster-controller deployment: %v", err)
			}

			hasArgument := deploymentContainsArgument(deployment, argument)
			if hasArgument != tc.wantArgument {
				t.Fatalf("expected %s present=%t, got %t", argument, tc.wantArgument, hasArgument)
			}
		})
	}
}

func newDeploymentTestData(kubeVirt, acceleratorQuotaEnabled bool) *kkpresources.TemplateData {
	return newDeploymentTestDataBuilder(kubeVirt).
		WithKubeVirtAcceleratorQuota(acceleratorQuotaEnabled).
		Build()
}

func newDeploymentTestDataBuilder(kubeVirt bool) *kkpresources.TemplateDataBuilder {
	cloud := kubermaticv1.CloudSpec{Fake: &kubermaticv1.FakeCloudSpec{}}
	datacenter := kubermaticv1.DatacenterSpec{Fake: &kubermaticv1.DatacenterSpecFake{}}
	if kubeVirt {
		cloud = kubermaticv1.CloudSpec{Kubevirt: &kubermaticv1.KubevirtCloudSpec{}}
		datacenter = kubermaticv1.DatacenterSpec{Kubevirt: &kubermaticv1.DatacenterSpecKubevirt{}}
	}

	cluster := &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name: "test-cluster",
			Labels: map[string]string{
				kubermaticv1.ProjectIDLabelKey: "test-project",
			},
		},
		Spec: kubermaticv1.ClusterSpec{
			Cloud:          cloud,
			ExposeStrategy: kubermaticv1.ExposeStrategyTunneling,
			ClusterNetwork: kubermaticv1.ClusterNetworkingConfig{
				Services: kubermaticv1.NetworkRanges{CIDRBlocks: []string{"10.240.16.0/20"}},
			},
		},
		Status: kubermaticv1.ClusterStatus{
			NamespaceName: "cluster-test",
			Address: kubermaticv1.ClusterAddress{
				Port:         6443,
				ExternalName: "test.example.com",
				InternalName: "apiserver.cluster-test.svc.cluster.local",
			},
		},
	}

	return kkpresources.NewTemplateDataBuilder().
		WithCluster(cluster).
		WithDatacenter(&kubermaticv1.Datacenter{Spec: datacenter}).
		WithSeed(&kubermaticv1.Seed{}).
		WithKubermaticConfiguration(&kubermaticv1.KubermaticConfiguration{}).
		WithKubermaticImage("quay.io/kubermatic/kubermatic").
		WithVersions(kubermatic.GetFakeVersions()).
		WithKonnectivityEnabled(true)
}

func deploymentContainsArgument(deployment *appsv1.Deployment, argument string) bool {
	for _, containers := range [][]corev1.Container{
		deployment.Spec.Template.Spec.InitContainers,
		deployment.Spec.Template.Spec.Containers,
	} {
		for _, container := range containers {
			if slices.Contains(container.Args, argument) {
				return true
			}

			for i := 1; i < len(container.Args); i++ {
				if container.Args[i-1] != "-command" {
					continue
				}

				wrappedCommand := struct {
					Args []string `json:"args"`
				}{}
				if err := json.Unmarshal([]byte(container.Args[i]), &wrappedCommand); err == nil && slices.Contains(wrappedCommand.Args, argument) {
					return true
				}
			}
		}
	}

	return false
}

func TestGetLabelArgsValue(t *testing.T) {
	testCases := []struct {
		name           string
		initialLabels  map[string]string
		expectedLabels map[string]string
	}{
		{
			name:           "Labels get applied",
			initialLabels:  map[string]string{"foo": "bar"},
			expectedLabels: map[string]string{"foo": "bar"},
		},
		{
			name:           "Protected labels do not get applied",
			initialLabels:  map[string]string{"foo": "bar", "project-id": "my-project", "worker-name": "w"},
			expectedLabels: map[string]string{"foo": "bar"},
		},
	}

	for idx := range testCases {
		tc := testCases[idx]
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			cluster := &kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Labels: tc.initialLabels,
				},
			}
			result, err := getLabelsArgValue(cluster)
			if err != nil {
				t.Fatalf("error when calling getLabelsArgValue: %v", err)
			}

			actualLabels := map[string]string{}
			if err := json.Unmarshal([]byte(result), &actualLabels); err != nil {
				t.Fatalf("failed to unmarshal result: %v", err)
			}

			if !diff.SemanticallyEqual(tc.expectedLabels, actualLabels) {
				t.Fatalf("actual labels do not match expected labels:\n%v", diff.ObjectDiff(tc.expectedLabels, actualLabels))
			}
		})
	}
}

func TestKubeVirtSecureBootEnforcementArgument(t *testing.T) {
	for _, tc := range []struct {
		name         string
		enforcement  kubermaticv1.KubeVirtSecureBootEnforcement
		wantArgument string
	}{
		{name: "unset"},
		{name: "audit", enforcement: kubermaticv1.KubeVirtSecureBootEnforcementAudit, wantArgument: "-kubevirt-secure-boot-enforcement=Audit"},
		{name: "enforce", enforcement: kubermaticv1.KubeVirtSecureBootEnforcementEnforce, wantArgument: "-kubevirt-secure-boot-enforcement=Enforce"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data := newDeploymentTestData(true, false)
			data.DC().Spec.Kubevirt.SecureBootEnforcement = tc.enforcement
			_, reconcile := DeploymentReconciler(data)()

			deployment, err := reconcile(&appsv1.Deployment{})
			if err != nil {
				t.Fatalf("failed to reconcile user-cluster-controller deployment: %v", err)
			}

			for _, mode := range []string{"Audit", "Enforce"} {
				argument := "-kubevirt-secure-boot-enforcement=" + mode
				if got, want := deploymentContainsArgument(deployment, argument), argument == tc.wantArgument; got != want {
					t.Errorf("argument %q present=%t, want %t", argument, got, want)
				}
			}
		})
	}
}
