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

package nodeportproxy

import (
	"maps"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/test/diff"

	corev1 "k8s.io/api/core/v1"
)

func TestFrontLoadBalancerServiceAnnotations(t *testing.T) {
	const poolKey = "metallb.io/address-pool"

	testCases := []struct {
		name                      string
		existingAnnotations       map[string]string
		deprecatedSeedAnnotations map[string]string
		seedAnnotations           map[string]string
		clusterAnnotations        map[string]string
		allowedIPRanges           []string
		aws                       bool
		expected                  map[string]string
	}{
		{
			name:     "no annotations configured",
			expected: map[string]string{},
		},
		{
			name:            "seed annotations only",
			seedAnnotations: map[string]string{poolKey: "seed"},
			expected:        map[string]string{poolKey: "seed", appliedAnnotationsAnnotationKey: poolKey},
		},
		{
			name:               "cluster annotations only",
			clusterAnnotations: map[string]string{poolKey: "cluster"},
			expected:           map[string]string{poolKey: "cluster", appliedAnnotationsAnnotationKey: poolKey},
		},
		{
			name:                      "cluster takes precedence over both seed fields and other keys are merged",
			deprecatedSeedAnnotations: map[string]string{poolKey: "deprecated", "a": "deprecated", "b": "deprecated"},
			seedAnnotations:           map[string]string{poolKey: "seed", "b": "seed", "c": "seed"},
			clusterAnnotations:        map[string]string{poolKey: "cluster", "d": "cluster"},
			expected:                  map[string]string{poolKey: "cluster", "a": "deprecated", "b": "seed", "c": "seed", "d": "cluster", appliedAnnotationsAnnotationKey: "a,b,c,d," + poolKey},
		},
		{
			name:                "existing annotations on the service are kept",
			existingAnnotations: map[string]string{"foreign": "value", poolKey: "old"},
			clusterAnnotations:  map[string]string{poolKey: "cluster"},
			expected:            map[string]string{"foreign": "value", poolKey: "cluster", appliedAnnotationsAnnotationKey: poolKey},
		},
		{
			name:               "source ranges cannot be overridden",
			clusterAnnotations: map[string]string{loadBalancerSourceRangesAnnotationKey: "0.0.0.0/0"},
			allowedIPRanges:    []string{"10.0.0.0/8"},
			expected:           map[string]string{loadBalancerSourceRangesAnnotationKey: "10.0.0.0/8", appliedAnnotationsAnnotationKey: loadBalancerSourceRangesAnnotationKey},
		},
		{
			name:               "KKP-managed AWS annotations cannot be overridden",
			clusterAnnotations: map[string]string{"service.beta.kubernetes.io/aws-load-balancer-type": "clb"},
			aws:                true,
			expected: map[string]string{
				"service.beta.kubernetes.io/aws-load-balancer-type":                              "nlb",
				"service.beta.kubernetes.io/aws-load-balancer-connection-idle-timeout":           "3600",
				"service.beta.kubernetes.io/aws-load-balancer-cross-zone-load-balancing-enabled": "true",
				appliedAnnotationsAnnotationKey:                                                  "service.beta.kubernetes.io/aws-load-balancer-type",
			},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			seed := &kubermaticv1.Seed{}
			seed.Spec.NodeportProxy.Annotations = maps.Clone(tc.deprecatedSeedAnnotations)
			seed.Spec.NodeportProxy.Envoy.LoadBalancerService.Annotations = maps.Clone(tc.seedAnnotations)

			cluster := &kubermaticv1.Cluster{}
			cluster.Spec.ComponentsOverride.NodePortProxyEnvoy.LoadBalancerService.Annotations = maps.Clone(tc.clusterAnnotations)
			if tc.allowedIPRanges != nil {
				cluster.Spec.APIServerAllowedIPRanges = &kubermaticv1.NetworkRanges{CIDRBlocks: tc.allowedIPRanges}
			}
			if tc.aws {
				cluster.Spec.Cloud.AWS = &kubermaticv1.AWSCloudSpec{}
			}

			originalSeed := seed.DeepCopy()
			originalCluster := cluster.DeepCopy()

			data := resources.NewTemplateDataBuilder().WithSeed(seed).WithCluster(cluster).Build()
			_, reconcile := FrontLoadBalancerServiceReconciler(data)()

			service := &corev1.Service{}
			service.Annotations = maps.Clone(tc.existingAnnotations)

			service, err := reconcile(service)
			if err != nil {
				t.Fatalf("failed to reconcile service: %v", err)
			}

			if d := diff.ObjectDiff(tc.expected, service.Annotations); d != "" {
				t.Errorf("unexpected annotations (-want +got):\n%s", d)
			}

			// The Seed is shared between clusters, so one cluster's annotations must never end up in it.
			if d := diff.ObjectDiff(originalSeed, seed); d != "" {
				t.Errorf("reconciler modified the Seed (-want +got):\n%s", d)
			}
			if d := diff.ObjectDiff(originalCluster, cluster); d != "" {
				t.Errorf("reconciler modified the Cluster (-want +got):\n%s", d)
			}
		})
	}
}

func TestFrontLoadBalancerServiceAnnotationRemoval(t *testing.T) {
	const poolKey = "metallb.io/address-pool"

	seed := &kubermaticv1.Seed{}
	cluster := &kubermaticv1.Cluster{}
	service := &corev1.Service{}

	// Each step changes the configuration and reconciles the Service left behind by the previous step.
	steps := []struct {
		name                      string
		deprecatedSeedAnnotations map[string]string
		seedAnnotations           map[string]string
		clusterAnnotations        map[string]string
		// foreignAnnotations are set on the Service by someone else before reconciling.
		foreignAnnotations map[string]string
		expected           map[string]string
	}{
		{
			name:               "cluster overrides the seed and adds its own annotation",
			seedAnnotations:    map[string]string{poolKey: "seed"},
			clusterAnnotations: map[string]string{poolKey: "cluster", "extra": "cluster"},
			expected:           map[string]string{poolKey: "cluster", "extra": "cluster", appliedAnnotationsAnnotationKey: "extra," + poolKey},
		},
		{
			name:               "removing one cluster annotation keeps foreign annotations",
			seedAnnotations:    map[string]string{poolKey: "seed"},
			clusterAnnotations: map[string]string{poolKey: "cluster"},
			foreignAnnotations: map[string]string{"foreign": "value"},
			expected:           map[string]string{poolKey: "cluster", "foreign": "value", appliedAnnotationsAnnotationKey: poolKey},
		},
		{
			name:            "removing the cluster override falls back to the seed",
			seedAnnotations: map[string]string{poolKey: "seed"},
			expected:        map[string]string{poolKey: "seed", "foreign": "value", appliedAnnotationsAnnotationKey: poolKey},
		},
		{
			name:     "removing the seed annotation removes it from the service",
			expected: map[string]string{"foreign": "value"},
		},
		{
			name:                      "deprecated seed annotations are applied",
			deprecatedSeedAnnotations: map[string]string{poolKey: "deprecated"},
			expected:                  map[string]string{poolKey: "deprecated", appliedAnnotationsAnnotationKey: poolKey},
		},
		{
			name:     "removing the deprecated seed annotations removes them from the service",
			expected: map[string]string{},
		},
	}

	// The steps build on each other, so stop at the first failure.
	for _, step := range steps {
		seed.Spec.NodeportProxy.Annotations = step.deprecatedSeedAnnotations
		seed.Spec.NodeportProxy.Envoy.LoadBalancerService.Annotations = step.seedAnnotations
		cluster.Spec.ComponentsOverride.NodePortProxyEnvoy.LoadBalancerService.Annotations = step.clusterAnnotations
		maps.Copy(service.Annotations, step.foreignAnnotations)

		data := resources.NewTemplateDataBuilder().WithSeed(seed).WithCluster(cluster).Build()
		_, reconcile := FrontLoadBalancerServiceReconciler(data)()

		var err error
		if service, err = reconcile(service); err != nil {
			t.Fatalf("%s: failed to reconcile service: %v", step.name, err)
		}

		if d := diff.ObjectDiff(step.expected, service.Annotations); d != "" {
			t.Fatalf("%s: unexpected annotations:\n%s", step.name, d)
		}
	}
}
