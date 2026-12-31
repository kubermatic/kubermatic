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

package kubernetes

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/apiserver"
	"k8c.io/kubermatic/v2/pkg/resources/certificates"
	"k8c.io/kubermatic/v2/pkg/resources/cloudcontroller"
	"k8c.io/kubermatic/v2/pkg/resources/usercluster"
	"k8c.io/kubermatic/v2/pkg/test/fake"
	"k8c.io/kubermatic/v2/pkg/util/edition"
	"k8c.io/kubermatic/v2/pkg/version/kubermatic"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

func TestKubeVirtAcceleratorQuotaEnabledForCluster(t *testing.T) {
	const projectID = "project-a"

	activeQuota := projectResourceQuota("quota-a", projectID, resources.AcceleratorAccountingEnabledAnnotationValue)

	t.Run("community edition remains inactive", func(t *testing.T) {
		r := &Reconciler{
			Client: fake.NewClientBuilder().WithObjects(activeQuota.DeepCopy()).Build(),
		}

		active, err := r.kubeVirtAcceleratorQuotaEnabledForCluster(context.Background(), kubeVirtCluster("cluster-a", projectID))
		require.NoError(t, err)
		require.False(t, active)
	})

	testCases := []struct {
		name           string
		cluster        *kubermaticv1.Cluster
		resourceQuotas []*kubermaticv1.ResourceQuota
		wantActive     bool
	}{
		{
			name:           "annotation absent does not activate project",
			cluster:        kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{projectResourceQuota("quota-a", projectID, "")},
		},
		{
			name:           "exact activation enables KubeVirt cluster",
			cluster:        kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{activeQuota},
			wantActive:     true,
		},
		{
			name:           "annotation value is exact",
			cluster:        kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{projectResourceQuota("quota-a", projectID, "True")},
		},
		{
			name:           "non KubeVirt cluster remains inactive",
			cluster:        awsCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{activeQuota},
		},
		{
			name:           "missing project label remains inactive",
			cluster:        kubeVirtCluster("cluster-a", ""),
			resourceQuotas: []*kubermaticv1.ResourceQuota{activeQuota},
		},
		{
			name:    "missing synchronized quota remains inactive",
			cluster: kubeVirtCluster("cluster-a", projectID),
		},
		{
			name:    "duplicate active project quotas do not block activation",
			cluster: kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{
				activeQuota,
				projectResourceQuota("quota-b", projectID, resources.AcceleratorAccountingEnabledAnnotationValue),
			},
			wantActive: true,
		},
		{
			name:    "malformed duplicate does not block valid activation",
			cluster: kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{
				activeQuota,
				projectResourceQuota("quota-b", projectID, "True"),
			},
			wantActive: true,
		},
		{
			name:    "terminating quota is inactive",
			cluster: kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{func() *kubermaticv1.ResourceQuota {
				quota := projectResourceQuota("quota-a", projectID, resources.AcceleratorAccountingEnabledAnnotationValue)
				now := metav1.Now()
				quota.DeletionTimestamp = &now
				quota.Finalizers = []string{"test.kubermatic.io/cleanup"}
				return quota
			}()},
		},
		{
			name:    "terminating duplicate does not block valid activation",
			cluster: kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{
				activeQuota,
				func() *kubermaticv1.ResourceQuota {
					quota := projectResourceQuota("quota-b", projectID, resources.AcceleratorAccountingEnabledAnnotationValue)
					now := metav1.Now()
					quota.DeletionTimestamp = &now
					quota.Finalizers = []string{"test.kubermatic.io/cleanup"}
					return quota
				}(),
			},
			wantActive: true,
		},
		{
			name:    "label-spoofed subject mismatch is ignored",
			cluster: kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{func() *kubermaticv1.ResourceQuota {
				quota := projectResourceQuota("quota-a", projectID, resources.AcceleratorAccountingEnabledAnnotationValue)
				quota.Spec.Subject.Name = "project-b"
				return quota
			}()},
		},
		{
			name:    "label-spoofed candidate does not block valid activation",
			cluster: kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{
				activeQuota,
				func() *kubermaticv1.ResourceQuota {
					quota := projectResourceQuota("quota-b", projectID, resources.AcceleratorAccountingEnabledAnnotationValue)
					quota.Spec.Subject.Name = "project-b"
					return quota
				}(),
			},
			wantActive: true,
		},
		{
			name:           "other project activation remains isolated",
			cluster:        kubeVirtCluster("cluster-a", projectID),
			resourceQuotas: []*kubermaticv1.ResourceQuota{projectResourceQuota("quota-b", "project-b", resources.AcceleratorAccountingEnabledAnnotationValue)},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			builder := fake.NewClientBuilder()
			for _, quota := range tc.resourceQuotas {
				builder.WithObjects(quota.DeepCopy())
			}
			r := &Reconciler{
				Client: builder.Build(),
				features: Features{
					KubeVirtAcceleratorAccounting: true,
				},
			}

			got, err := r.kubeVirtAcceleratorQuotaEnabledForCluster(context.Background(), tc.cluster)
			require.NoError(t, err)
			require.Equal(t, tc.wantActive, got)
		})
	}
}

func projectResourceQuota(name, projectID, activationValue string) *kubermaticv1.ResourceQuota {
	annotations := map[string]string(nil)
	if activationValue != "" {
		annotations = map[string]string{resources.AcceleratorAccountingEnabledAnnotation: activationValue}
	}

	return &kubermaticv1.ResourceQuota{
		ObjectMeta: metav1.ObjectMeta{
			Name: name,
			Labels: map[string]string{
				kubermaticv1.ResourceQuotaSubjectNameLabelKey: projectID,
				kubermaticv1.ResourceQuotaSubjectKindLabelKey: kubermaticv1.ProjectSubjectKind,
			},
			Annotations: annotations,
		},
		Spec: kubermaticv1.ResourceQuotaSpec{Subject: kubermaticv1.Subject{
			Name: projectID,
			Kind: kubermaticv1.ProjectSubjectKind,
		}},
	}
}

func kubeVirtCluster(name, projectID string) *kubermaticv1.Cluster {
	labels := map[string]string{}
	if projectID != "" {
		labels[kubermaticv1.ProjectIDLabelKey] = projectID
	}
	return &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels},
		Spec: kubermaticv1.ClusterSpec{Cloud: kubermaticv1.CloudSpec{
			Kubevirt: &kubermaticv1.KubevirtCloudSpec{},
		}},
	}
}

func awsCluster(name, projectID string) *kubermaticv1.Cluster {
	return &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:   name,
			Labels: map[string]string{kubermaticv1.ProjectIDLabelKey: projectID},
		},
		Spec: kubermaticv1.ClusterSpec{Cloud: kubermaticv1.CloudSpec{
			AWS: &kubermaticv1.AWSCloudSpec{},
		}},
	}
}

func TestCloudControllerManagerDeployment(t *testing.T) {
	// these tests use openstack as an example for a provider that has
	// a CCM; the logic tested here is independent of the provider itself

	testCases := []struct {
		name                string
		cluster             *kubermaticv1.Cluster
		kcmDeploymentConfig KCMDeploymentConfig
		wantCCMReconciler   bool
	}{
		{
			name: "KCM ready and cloud-provider disabled",
			cluster: &kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "cluster-a",
					Annotations: map[string]string{
						kubermaticv1.CCMMigrationNeededAnnotation: "",
						kubermaticv1.CSIMigrationNeededAnnotation: "",
					},
				},
				Spec: kubermaticv1.ClusterSpec{
					Features: map[string]bool{
						kubermaticv1.ClusterFeatureExternalCloudProvider: true,
					},
					Cloud: kubermaticv1.CloudSpec{
						Openstack: &kubermaticv1.OpenstackCloudSpec{},
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "test",
				},
			},
			kcmDeploymentConfig: KCMDeploymentConfig{
				Flags: []string{},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					AvailableReplicas:  1,
					UpdatedReplicas:    1,
				},
				Generation: 1,
				Replicas:   1,
				Namespace:  "test",
			},
			wantCCMReconciler: true,
		},
		{
			name: "KCM ready and cloud controllers disabled",
			cluster: &kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "cluster-a",
					Annotations: map[string]string{
						kubermaticv1.CCMMigrationNeededAnnotation: "",
						kubermaticv1.CSIMigrationNeededAnnotation: "",
					},
				},
				Spec: kubermaticv1.ClusterSpec{
					Features: map[string]bool{
						kubermaticv1.ClusterFeatureExternalCloudProvider: true,
					},
					Cloud: kubermaticv1.CloudSpec{
						Openstack: &kubermaticv1.OpenstackCloudSpec{},
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "test",
				},
			},
			kcmDeploymentConfig: KCMDeploymentConfig{
				Flags: []string{"--cloud-provider", "openstack", "--controllers", "-cloud-node-lifecycle,-route,-service"},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					AvailableReplicas:  1,
					UpdatedReplicas:    1,
				},
				Generation: 1,
				Replicas:   1,
				Namespace:  "test",
			},
			wantCCMReconciler: true,
		},
		{
			name: "KCM ready and service controller not disabled",
			cluster: &kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "cluster-a",
					Annotations: map[string]string{
						kubermaticv1.CCMMigrationNeededAnnotation: "",
						kubermaticv1.CSIMigrationNeededAnnotation: "",
					},
				},
				Spec: kubermaticv1.ClusterSpec{
					Features: map[string]bool{
						kubermaticv1.ClusterFeatureExternalCloudProvider: true,
					},
					Cloud: kubermaticv1.CloudSpec{
						Openstack: &kubermaticv1.OpenstackCloudSpec{},
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "test",
				},
			},
			kcmDeploymentConfig: KCMDeploymentConfig{
				Flags: []string{"--cloud-provider", "openstack", "--controllers", "-cloud-node-lifecycle,-route"},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					AvailableReplicas:  1,
					UpdatedReplicas:    1,
				},
				Generation: 1,
				Replicas:   1,
				Namespace:  "test",
			},
			wantCCMReconciler: false,
		},
		{
			// If the KCM deployment rollout is not completed we do not deploy the
			// CCM as there could be old KCM pods with cloud controllers
			// running.
			name: "KCM not ready and cloud-provider disabled",
			cluster: &kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "cluster-a",
					Annotations: map[string]string{
						kubermaticv1.CCMMigrationNeededAnnotation: "",
						kubermaticv1.CSIMigrationNeededAnnotation: "",
					},
				},
				Spec: kubermaticv1.ClusterSpec{
					Features: map[string]bool{
						kubermaticv1.ClusterFeatureExternalCloudProvider: true,
					},
					Cloud: kubermaticv1.CloudSpec{
						Openstack: &kubermaticv1.OpenstackCloudSpec{},
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "test",
				},
			},
			kcmDeploymentConfig: KCMDeploymentConfig{
				Flags: []string{},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           2,
					AvailableReplicas:  1,
					UpdatedReplicas:    1,
				},
				Generation: 1,
				Replicas:   2,
				Namespace:  "test",
			},
			wantCCMReconciler: false,
		},
		{
			name: "KCM ready and cloud-provider enabled",
			cluster: &kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "cluster-a",
					Annotations: map[string]string{
						kubermaticv1.CCMMigrationNeededAnnotation: "",
						kubermaticv1.CSIMigrationNeededAnnotation: "",
					},
				},
				Spec: kubermaticv1.ClusterSpec{
					Features: map[string]bool{
						kubermaticv1.ClusterFeatureExternalCloudProvider: true,
					},
					Cloud: kubermaticv1.CloudSpec{
						Openstack: &kubermaticv1.OpenstackCloudSpec{},
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "test",
				},
			},
			kcmDeploymentConfig: KCMDeploymentConfig{
				Flags: []string{"--cloud-provider", "openstack"},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					AvailableReplicas:  1,
					UpdatedReplicas:    1,
				},
				Generation: 1,
				Replicas:   1,
				Namespace:  "test",
			},
			wantCCMReconciler: false,
		},
		{
			name: "No CCM migration ongoing",
			cluster: &kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "cluster-a",
				},
				Spec: kubermaticv1.ClusterSpec{
					Features: map[string]bool{
						kubermaticv1.ClusterFeatureExternalCloudProvider: true,
					},
					Cloud: kubermaticv1.CloudSpec{
						Openstack: &kubermaticv1.OpenstackCloudSpec{},
					},
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "test",
				},
			},
			kcmDeploymentConfig: KCMDeploymentConfig{
				Flags: []string{},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           2,
					AvailableReplicas:  1,
					UpdatedReplicas:    1,
				},
				Generation: 1,
				Replicas:   2,
				Namespace:  "test",
			},
			wantCCMReconciler: true,
		},
		{
			name: "No external cloud-provider",
			cluster: &kubermaticv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name: "cluster-a",
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: "test",
				},
				Spec: kubermaticv1.ClusterSpec{
					Cloud: kubermaticv1.CloudSpec{
						Openstack: &kubermaticv1.OpenstackCloudSpec{},
					},
				},
			},
			kcmDeploymentConfig: KCMDeploymentConfig{
				Flags: []string{},
				Status: appsv1.DeploymentStatus{
					ObservedGeneration: 1,
					Replicas:           1,
					AvailableReplicas:  1,
					UpdatedReplicas:    1,
				},
				Generation: 1,
				Replicas:   1,
				Namespace:  "test",
			},
			wantCCMReconciler: false,
		},
	}

	caBundle := certificates.NewFakeCABundle()

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()

			caBundleConfigMap := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: tc.cluster.Status.NamespaceName,
					Name:      resources.CABundleConfigMapName,
				},
				Data: map[string]string{
					resources.CABundleConfigMapKey: caBundle.String(),
				},
			}

			fc := fake.NewClientBuilder().WithObjects(caBundleConfigMap).Build()
			td := resources.NewTemplateDataBuilder().
				WithContext(ctx).
				WithClient(fc).
				WithCluster(tc.cluster).
				WithCABundle(caBundle).
				Build()
			// Add the KCM deployment
			if err := fc.Create(ctx, tc.kcmDeploymentConfig.Create(td)); err != nil {
				t.Fatalf("error occurred while creating KCM deployment: %v", err)
			}
			creators := GetDeploymentReconcilers(td, kubermatic.GetFakeVersions())
			var ccmDeploymentFound bool
			for _, c := range creators {
				name, _ := c()
				if name == cloudcontroller.OpenstackCCMDeploymentName {
					ccmDeploymentFound = true
				}
			}
			if a, e := tc.wantCCMReconciler, ccmDeploymentFound; a != e {
				t.Errorf("want CCM creator: %t got: %t", a, e)
			}
		})
	}
}

type KCMDeploymentConfig struct {
	Flags      []string
	Generation int64
	Namespace  string
	Replicas   int32
	Status     appsv1.DeploymentStatus
}

func (k KCMDeploymentConfig) Create(td *resources.TemplateData) *appsv1.Deployment {
	d := appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:       resources.ControllerManagerDeploymentName,
			Namespace:  k.Namespace,
			Generation: k.Generation,
		},
		Spec: appsv1.DeploymentSpec{
			Replicas: &k.Replicas,
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:    resources.ControllerManagerDeploymentName,
							Image:   "my-registry.io/kube-controller-manager:v1.18",
							Command: []string{"/usr/local/bin/kube-controller-manager"},
							Args:    k.Flags,
						},
					},
				},
			},
		},
		Status: k.Status,
	}
	d.Spec.Template, _ = apiserver.IsRunningWrapper(td, d.Spec.Template, sets.New(resources.ControllerManagerDeploymentName))
	return &d
}

func TestEnsureLegacyTokenSecretsAreRemoved(t *testing.T) {
	const namespace = "cluster-test"

	// apiserverDeployment returns a completely rolled out Deployment, modified by the given function.
	apiserverDeployment := func(modify func(*appsv1.Deployment)) *appsv1.Deployment {
		replicas := int32(2)
		d := &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name:       resources.ApiserverDeploymentName,
				Namespace:  namespace,
				Generation: 2,
			},
			Spec: appsv1.DeploymentSpec{Replicas: &replicas},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration: 2,
				Replicas:           2,
				UpdatedReplicas:    2,
				ReadyReplicas:      2,
				AvailableReplicas:  2,
			},
		}
		if modify != nil {
			modify(d)
		}
		return d
	}

	testCases := []struct {
		name        string
		deployment  *appsv1.Deployment
		wantRemoved bool
	}{
		{
			name: "apiserver does not exist",
		},
		{
			name: "rolled out, but still mounts the tokens secret",
			deployment: apiserverDeployment(func(d *appsv1.Deployment) {
				d.Spec.Template.Spec.Volumes = []corev1.Volume{{
					Name: resources.LegacyTokensSecretName,
					VolumeSource: corev1.VolumeSource{
						Secret: &corev1.SecretVolumeSource{SecretName: resources.LegacyTokensSecretName},
					},
				}}
			}),
		},
		{
			name: "new generation not observed yet",
			deployment: apiserverDeployment(func(d *appsv1.Deployment) {
				d.Status.ObservedGeneration = 1
			}),
		},
		{
			name: "old replicas still running",
			deployment: apiserverDeployment(func(d *appsv1.Deployment) {
				d.Status.Replicas = 3
			}),
		},
		{
			name: "updated replicas not available",
			deployment: apiserverDeployment(func(d *appsv1.Deployment) {
				d.Status.AvailableReplicas = 1
			}),
		},
		{
			name: "progress deadline exceeded",
			deployment: apiserverDeployment(func(d *appsv1.Deployment) {
				d.Status.Replicas = 3
				d.Status.UpdatedReplicas = 1
				d.Status.Conditions = []appsv1.DeploymentCondition{{
					Type:   appsv1.DeploymentProgressing,
					Status: corev1.ConditionFalse,
					Reason: "ProgressDeadlineExceeded",
				}}
			}),
		},
		{
			name:        "rollout complete",
			deployment:  apiserverDeployment(nil),
			wantRemoved: true,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			secretNames := []string{resources.LegacyTokensSecretName, resources.LegacyViewerTokenSecretName}

			builder := fake.NewClientBuilder()
			for _, name := range secretNames {
				builder.WithObjects(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
			}
			if tc.deployment != nil {
				builder.WithObjects(tc.deployment)
			}
			client := builder.Build()

			r := &Reconciler{Client: client, log: zap.NewNop().Sugar()}
			data := resources.NewTemplateDataBuilder().
				WithContext(ctx).
				WithClient(client).
				WithCluster(&kubermaticv1.Cluster{
					ObjectMeta: metav1.ObjectMeta{Name: "test"},
					Status:     kubermaticv1.ClusterStatus{NamespaceName: namespace},
				}).
				Build()

			// Run twice, because already removed Secrets must not cause an error.
			for range 2 {
				require.NoError(t, r.ensureLegacyTokenSecretsAreRemoved(ctx, data))

				for _, name := range secretNames {
					err := client.Get(ctx, types.NamespacedName{Namespace: namespace, Name: name}, &corev1.Secret{})
					if tc.wantRemoved {
						require.True(t, apierrors.IsNotFound(err), "expected Secret %s to be removed, got error: %v", name, err)
					} else {
						require.NoError(t, err, "expected Secret %s to be kept", name)
					}
				}
			}
		})
	}
}

func TestResolveAuthenticationConfigurationYAML(t *testing.T) {
	clusterNamespace := "cluster-xyz"
	seedLevelYAML := []byte("seed-level-auth-config")
	dcLevelYAML := []byte("datacenter-level-auth-config")
	clusterLevelYAML := []byte("cluster-level-auth-config")
	fakeSecrets := []ctrlruntimeclient.Object{
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "seed-auth-secret",
				Namespace: resources.KubermaticNamespace,
			},
			Data: map[string][]byte{
				"config.yaml": seedLevelYAML,
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "dc-auth-secret",
				Namespace: resources.KubermaticNamespace,
			},
			Data: map[string][]byte{
				"config.yaml": dcLevelYAML,
			},
		},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-auth-secret",
				Namespace: clusterNamespace,
			},
			Data: map[string][]byte{
				"config.yaml": clusterLevelYAML,
			},
		},
	}

	tests := []struct {
		name           string
		clusterConf    *kubermaticv1.AuthenticationConfiguration
		datacenterConf *kubermaticv1.AuthenticationConfiguration
		seedConf       *kubermaticv1.AuthenticationConfiguration
		expectedResult []byte
		expectError    string
	}{
		{
			name: "no cluster config, no datacenter config and no seed config returns nil",
		},
		{
			name: "seed-level config is returned when no datacenter config specified",
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "seed-auth-secret",
				SecretKey:  "config.yaml",
			},
			expectedResult: seedLevelYAML,
		},
		{
			name: "datacenter config takes precedence over seed-level",
			datacenterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "dc-auth-secret",
				SecretKey:  "config.yaml",
			},
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "seed-auth-secret",
				SecretKey:  "config.yaml",
			},
			expectedResult: dcLevelYAML,
		},
		{
			name: "cluster config takes precedence over seed-level",
			clusterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "cluster-auth-secret",
				SecretKey:  "config.yaml",
			},
			datacenterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "dc-auth-secret",
				SecretKey:  "config.yaml",
			},
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "seed-auth-secret",
				SecretKey:  "config.yaml",
			},
			expectedResult: clusterLevelYAML,
		},
		{
			name: "cluster config with missing secret returns error",
			clusterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "nonexistent-secret",
				SecretKey:  "config.yaml",
			},
			datacenterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "dc-auth-secret",
				SecretKey:  "config.yaml",
			},
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "seed-auth-secret",
				SecretKey:  "config.yaml",
			},
			expectError: "failed to read authentication configuration secret",
		},
		{
			name: "cluster config with missing key in secret returns error",
			clusterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "cluster-auth-secret",
				SecretKey:  "missing-key",
			},
			datacenterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "dc-auth-secret",
				SecretKey:  "config.yaml",
			},
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "seed-auth-secret",
				SecretKey:  "config.yaml",
			},
			expectError: "does not contain key",
		},
		{
			name: "datacenter config with missing secret returns error",
			datacenterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "nonexistent-secret",
				SecretKey:  "config.yaml",
			},
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "seed-auth-secret",
				SecretKey:  "config.yaml",
			},
			expectError: "failed to read authentication configuration secret",
		},
		{
			name: "datacenter config with missing key in secret returns error",
			datacenterConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "dc-auth-secret",
				SecretKey:  "missing-key",
			},
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "seed-auth-secret",
				SecretKey:  "config.yaml",
			},
			expectError: "does not contain key",
		},
		{
			name: "seed config with missing secret returns error",
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "nonexistent-secret",
				SecretKey:  "config.yaml",
			},
			expectError: "failed to read authentication configuration secret",
		},
		{
			name: "seed config with missing key in secret returns error",
			seedConf: &kubermaticv1.AuthenticationConfiguration{
				SecretName: "seed-auth-secret",
				SecretKey:  "missing-key",
			},
			expectError: "does not contain key",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			client := fake.NewClientBuilder().WithObjects(fakeSecrets...).Build()

			r := &Reconciler{
				Client: client,
			}

			cluster := &kubermaticv1.Cluster{
				Spec: kubermaticv1.ClusterSpec{
					AuthenticationConfiguration: tt.clusterConf,
				},
				Status: kubermaticv1.ClusterStatus{
					NamespaceName: clusterNamespace,
				},
			}
			datacenter := &kubermaticv1.Datacenter{
				Spec: kubermaticv1.DatacenterSpec{
					Fake:                        &kubermaticv1.DatacenterSpecFake{},
					AuthenticationConfiguration: tt.datacenterConf,
				},
			}
			seed := &kubermaticv1.Seed{
				Spec: kubermaticv1.SeedSpec{
					AuthenticationConfiguration: tt.seedConf,
				},
			}

			result, err := r.resolveAuthenticationConfigurationYAML(ctx, cluster, datacenter, seed)
			if tt.expectError != "" {
				require.ErrorContains(t, err, tt.expectError)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.expectedResult, result)
		})
	}
}

func TestIssuerURLsFromAuthenticationConfigurationYAML(t *testing.T) {
	tests := []struct {
		name        string
		yaml        []byte
		expected    []string
		expectError string
	}{
		{
			name: "v1 extracts issuer URLs",
			yaml: []byte(`apiVersion: apiserver.config.k8s.io/v1
kind: AuthenticationConfiguration
jwt:
  - issuer:
      url: https://issuer-1.example
  - issuer:
      url: https://issuer-2.example
`),
			expected: []string{"https://issuer-1.example", "https://issuer-2.example"},
		},
		{
			name: "v1beta1 extracts issuer URLs",
			yaml: []byte(`apiVersion: apiserver.config.k8s.io/v1beta1
kind: AuthenticationConfiguration
jwt:
  - issuer:
      url: https://issuer-beta.example
`),
			expected: []string{"https://issuer-beta.example"},
		},
		{
			name: "missing apiVersion returns error",
			yaml: []byte(`kind: AuthenticationConfiguration
jwt:
  - issuer:
      url: https://issuer.example
`),
			expectError: "failed to decode AuthenticationConfiguration YAML",
		},
		{
			name: "unsupported apiVersion returns error",
			yaml: []byte(`apiVersion: apiserver.config.k8s.io/v1alpha1
kind: AuthenticationConfiguration
jwt:
  - issuer:
      url: https://issuer.example
`),
			expectError: "failed to decode AuthenticationConfiguration YAML",
		},
		{
			name:        "invalid yaml returns error",
			yaml:        []byte(`jwt: [bad`),
			expectError: "failed to decode AuthenticationConfiguration YAML",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			issuerURLs, err := issuerURLsFromAuthenticationConfigurationYAML(tt.yaml)
			if tt.expectError != "" {
				require.ErrorContains(t, err, tt.expectError)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.expected, issuerURLs)
		})
	}
}

func TestOIDCIssuerLoadBalancerBackendPeers(t *testing.T) {
	ctx := context.Background()

	objects := []ctrlruntimeclient.Object{
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "issuer-gateway",
				Namespace: "tenant-a",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Selector: map[string]string{
					"app.kubernetes.io/name": "tenant-a",
				},
				Ports: []corev1.ServicePort{
					{Port: 443},
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{IP: "10.10.45.0"},
					},
				},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "issuer-gateway-duplicate",
				Namespace: "tenant-a",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Selector: map[string]string{
					"app.kubernetes.io/name": "tenant-a",
				},
				Ports: []corev1.ServicePort{
					{Port: 443},
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{IP: "10.10.45.0"},
					},
				},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "issuer-hostname",
				Namespace: "tenant-b",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Selector: map[string]string{
					"app.kubernetes.io/name": "tenant-b",
				},
				Ports: []corev1.ServicePort{
					{Port: 443},
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{Hostname: "oidc.example.com"},
					},
				},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "cluster-ip",
				Namespace: "tenant-c",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeClusterIP,
				Selector: map[string]string{
					"app.kubernetes.io/name": "tenant-c",
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{IP: "10.10.45.0"},
					},
				},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "shared-ip-unrelated-port",
				Namespace: "tenant-c",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Selector: map[string]string{
					"app.kubernetes.io/name": "tenant-c",
				},
				Ports: []corev1.ServicePort{
					{Port: 80},
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{IP: "10.10.45.0"},
					},
				},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "shared-ip-udp-issuer-port",
				Namespace: "tenant-c",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Selector: map[string]string{
					"app.kubernetes.io/name": "tenant-c-udp",
				},
				Ports: []corev1.ServicePort{
					{Port: 443, Protocol: corev1.ProtocolUDP},
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{IP: "10.10.45.0"},
					},
				},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "shared-ip-sctp-issuer-port",
				Namespace: "tenant-c",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Selector: map[string]string{
					"app.kubernetes.io/name": "tenant-c-sctp",
				},
				Ports: []corev1.ServicePort{
					{Port: 443, Protocol: corev1.ProtocolSCTP},
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{IP: "10.10.45.0"},
					},
				},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "missing-selector",
				Namespace: "tenant-d",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Ports: []corev1.ServicePort{
					{Port: 443},
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{IP: "10.10.45.0"},
					},
				},
			},
		},
		&corev1.Service{
			ObjectMeta: metav1.ObjectMeta{
				Name:      "unrelated",
				Namespace: "tenant-e",
			},
			Spec: corev1.ServiceSpec{
				Type: corev1.ServiceTypeLoadBalancer,
				Selector: map[string]string{
					"app.kubernetes.io/name": "tenant-e",
				},
			},
			Status: corev1.ServiceStatus{
				LoadBalancer: corev1.LoadBalancerStatus{
					Ingress: []corev1.LoadBalancerIngress{
						{IP: "192.0.2.1"},
					},
				},
			},
		},
	}

	r := &Reconciler{
		Client: fake.NewClientBuilder().WithObjects(objects...).Build(),
	}

	peers, err := r.oidcIssuerLoadBalancerBackendPeers(ctx, []oidcIssuerDestination{
		{
			hostname: "issuer.example.com",
			port:     443,
			ips: []net.IP{
				net.ParseIP("10.10.45.0"),
			},
		},
		{
			hostname: "oidc.example.com",
			port:     443,
			ips: []net.IP{
				net.ParseIP("203.0.113.10"),
			},
		},
	})

	require.NoError(t, err)
	require.Equal(t, []networkingv1.NetworkPolicyPeer{
		{
			NamespaceSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					corev1.LabelMetadataName: "tenant-a",
				},
			},
			PodSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"app.kubernetes.io/name": "tenant-a",
				},
			},
		},
		{
			NamespaceSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					corev1.LabelMetadataName: "tenant-b",
				},
			},
			PodSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					"app.kubernetes.io/name": "tenant-b",
				},
			},
		},
	}, peers)
}

func TestURLsToOIDCIssuerDestinationsPreservesAbsoluteHostnameLookup(t *testing.T) {
	ctx := context.Background()
	resolvedHostnames := []string{}

	destinations, err := urlsToOIDCIssuerDestinationsWithResolver(
		ctx,
		[]string{
			"https://issuer.example.com/path-a",
			"https://Issuer.Example.com./path-b",
		},
		func(ctx context.Context, hostname string) ([]net.IP, error) {
			resolvedHostnames = append(resolvedHostnames, hostname)
			return []net.IP{net.ParseIP("198.51.100.25")}, nil
		},
	)

	require.NoError(t, err)
	require.Equal(t, []string{"Issuer.Example.com."}, resolvedHostnames)
	require.Equal(t, []oidcIssuerDestination{
		{
			hostname: "issuer.example.com",
			port:     443,
			ips: []net.IP{
				net.ParseIP("198.51.100.25"),
			},
		},
	}, destinations)
}

func TestURLsToOIDCIssuerDestinations(t *testing.T) {
	tests := []struct {
		name                 string
		urls                 []string
		expectedDestinations []oidcIssuerDestination
		expectError          string
	}{
		{
			name: "deduplicates repeated hosts",
			urls: []string{
				"https://10.10.10.10/path-a",
				"https://10.10.10.10/path-b",
				"https://20.20.20.20",
			},
			expectedDestinations: []oidcIssuerDestination{
				{
					hostname: "10.10.10.10",
					port:     443,
					ips: []net.IP{
						net.ParseIP("10.10.10.10"),
					},
				},
				{
					hostname: "20.20.20.20",
					port:     443,
					ips: []net.IP{
						net.ParseIP("20.20.20.20"),
					},
				},
			},
		},
		{
			name: "supports ipv6 hosts",
			urls: []string{
				"https://[2001:db8::1]",
				"https://[2001:db8::2]",
			},
			expectedDestinations: []oidcIssuerDestination{
				{
					hostname: "2001:db8::1",
					port:     443,
					ips: []net.IP{
						net.ParseIP("2001:db8::1"),
					},
				},
				{
					hostname: "2001:db8::2",
					port:     443,
					ips: []net.IP{
						net.ParseIP("2001:db8::2"),
					},
				},
			},
		},
		{
			name: "keeps explicit ports distinct",
			urls: []string{
				"https://10.10.10.10",
				"https://10.10.10.10:8443",
			},
			expectedDestinations: []oidcIssuerDestination{
				{
					hostname: "10.10.10.10",
					port:     443,
					ips: []net.IP{
						net.ParseIP("10.10.10.10"),
					},
				},
				{
					hostname: "10.10.10.10",
					port:     8443,
					ips: []net.IP{
						net.ParseIP("10.10.10.10"),
					},
				},
			},
		},
		{
			name:        "invalid URL returns error",
			urls:        []string{"://not-a-url"},
			expectError: "failed to parse URL",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			destinations, err := urlsToOIDCIssuerDestinations(context.Background(), tt.urls)
			if tt.expectError != "" {
				require.ErrorContains(t, err, tt.expectError)
				return
			}

			require.NoError(t, err)
			require.Equal(t, tt.expectedDestinations, destinations)
		})
	}
}

// The flags for an existing CBSL are covered by the fixtures in pkg/resources/test.
func TestClusterBackupFlagsWithMissingLocation(t *testing.T) {
	cluster := &kubermaticv1.Cluster{}
	cluster.Spec.Cloud = kubermaticv1.CloudSpec{DatacenterName: "dc", ProviderName: "aws", AWS: &kubermaticv1.AWSCloudSpec{}}
	cluster.Spec.ExposeStrategy = kubermaticv1.ExposeStrategyTunneling
	cluster.Spec.ClusterNetwork = kubermaticv1.ClusterNetworkingConfig{
		KonnectivityEnabled: ptr.To(true),
		Services:            kubermaticv1.NetworkRanges{CIDRBlocks: []string{"10.240.16.0/20"}},
	}
	cluster.Spec.BackupConfig = &kubermaticv1.BackupConfig{BackupStorageLocation: &corev1.LocalObjectReference{Name: "loc"}}

	seed := &kubermaticv1.Seed{Spec: kubermaticv1.SeedSpec{Datacenters: map[string]kubermaticv1.Datacenter{"dc": {}}}}

	for _, e := range []edition.Type{edition.CE, edition.EE} {
		t.Run(e.ShortString(), func(t *testing.T) {
			r := &Reconciler{
				Client:          fake.NewClientBuilder().Build(),
				kubermaticImage: "quay.io/kubermatic/kubermatic",
				versions:        kubermatic.Versions{KubermaticEdition: e},
			}
			data, err := r.getClusterTemplateData(t.Context(), cluster, seed, &kubermaticv1.KubermaticConfiguration{})
			require.NoError(t, err)

			_, reconciler := usercluster.DeploymentReconciler(data)()
			deployment, err := reconciler(&appsv1.Deployment{})
			require.NoError(t, err)

			// the http-prober wraps all args in a JSON string
			args := strings.Join(deployment.Spec.Template.Spec.Containers[0].Args, " ")
			require.NotContains(t, args, "-cluster-backup-credential-secret")
			if e.IsEE() {
				require.Contains(t, args, "-cluster-backup-storage-location=loc")
			} else {
				// the CE manager does not know this flag and would exit
				require.NotContains(t, args, "-cluster-backup-storage-location")
			}
		})
	}
}
