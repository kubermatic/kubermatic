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

package kubevirtsecureboot

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/machine/secureboot"
	"k8c.io/kubermatic/v2/pkg/test/fake"
	"k8c.io/kubermatic/v2/pkg/version/kubermatic"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"
	kubevirttypes "k8c.io/machine-controller/sdk/cloudprovider/kubevirt"
	"k8c.io/machine-controller/sdk/providerconfig"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimefakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const clusterName = "c1"

var testNow = time.Date(2026, 11, 30, 12, 0, 0, 0, time.UTC)

func providerValue(os providerconfig.OperatingSystem, bootMode kubevirttypes.BootMode) string {
	bootModeField := ""
	if bootMode != "" {
		bootModeField = fmt.Sprintf(`,"bootMode":%q`, bootMode)
	}
	return fmt.Sprintf(`{"cloudProvider":"kubevirt","cloudProviderSpec":{"virtualMachine":{"template":{"cpus":"2"}%s}},"operatingSystem":%q}`, bootModeField, os)
}

type mdOption func(*clusterv1alpha1.MachineDeployment)

func rollingOut(md *clusterv1alpha1.MachineDeployment) {
	md.Status.UpdatedReplicas = 0
}

// switchedByKKP marks a MachineDeployment the Cluster setting has switched to Secure Boot.
func switchedByKKP(md *clusterv1alpha1.MachineDeployment) {
	md.Annotations = map[string]string{secureboot.RolloutAnnotationKey: "true"}
}

func inNamespace(ns string) mdOption {
	return func(md *clusterv1alpha1.MachineDeployment) { md.Namespace = ns }
}

func newMD(name string, os providerconfig.OperatingSystem, bootMode kubevirttypes.BootMode, opts ...mdOption) *clusterv1alpha1.MachineDeployment {
	md := &clusterv1alpha1.MachineDeployment{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			Namespace:         metav1.NamespaceSystem,
			UID:               types.UID("uid-" + name),
			Generation:        1,
			CreationTimestamp: metav1.NewTime(testNow.Add(-24 * time.Hour)),
		},
		Spec: clusterv1alpha1.MachineDeploymentSpec{
			Replicas: ptr.To[int32](2),
			Template: clusterv1alpha1.MachineTemplateSpec{
				Spec: clusterv1alpha1.MachineSpec{
					ProviderSpec: clusterv1alpha1.ProviderSpec{Value: &runtime.RawExtension{Raw: []byte(providerValue(os, bootMode))}},
				},
			},
		},
		Status: clusterv1alpha1.MachineDeploymentStatus{
			ObservedGeneration: 1,
			Replicas:           2,
			UpdatedReplicas:    2,
			AvailableReplicas:  2,
		},
	}
	for _, opt := range opts {
		opt(md)
	}
	return md
}

func newCluster(setting kubermaticv1.KubeVirtMachineDeploymentSecureBoot, healthy bool) *kubermaticv1.Cluster {
	health := kubermaticv1.HealthStatusUp
	if !healthy {
		health = kubermaticv1.HealthStatusDown
	}
	return &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: clusterName},
		Spec: kubermaticv1.ClusterSpec{
			Cloud: kubermaticv1.CloudSpec{
				ProviderName: string(kubermaticv1.KubevirtCloudProvider),
				Kubevirt:     &kubermaticv1.KubevirtCloudSpec{MachineDeploymentSecureBoot: setting},
			},
		},
		Status: kubermaticv1.ClusterStatus{
			ExtendedHealth: kubermaticv1.ExtendedClusterHealth{
				Apiserver:                    health,
				Scheduler:                    health,
				Controller:                   health,
				MachineController:            health,
				Etcd:                         health,
				CloudProviderInfrastructure:  health,
				UserClusterControllerManager: health,
			},
			Conditions: map[kubermaticv1.ClusterConditionType]kubermaticv1.ClusterCondition{
				kubermaticv1.ClusterConditionSeedResourcesUpToDate: {Status: corev1.ConditionTrue},
			},
		},
	}
}

type testEnv struct {
	r          *reconciler
	seedClient ctrlruntimeclient.Client
	userClient ctrlruntimeclient.Client
	recorder   *events.FakeRecorder
}

func newTestEnv(t *testing.T, cluster *kubermaticv1.Cluster, enforcement kubermaticv1.KubeVirtSecureBootEnforcement, objects ...ctrlruntimeclient.Object) *testEnv {
	t.Helper()

	userScheme := runtime.NewScheme()
	if err := clusterv1alpha1.AddToScheme(userScheme); err != nil {
		t.Fatal(err)
	}

	env := &testEnv{
		seedClient: fake.NewClientBuilder().WithObjects(cluster).Build(),
		userClient: ctrlruntimefakeclient.NewClientBuilder().WithScheme(userScheme).WithObjects(objects...).
			WithStatusSubresource(&clusterv1alpha1.MachineDeployment{}).Build(),
		recorder: events.NewFakeRecorder(100),
	}
	env.r = &reconciler{
		log:             zap.NewNop().Sugar(),
		seedClient:      env.seedClient,
		userClient:      env.userClient,
		userRecorder:    env.recorder,
		versions:        kubermatic.GetFakeVersions(),
		clusterName:     clusterName,
		enforcement:     enforcement,
		clusterIsPaused: func(context.Context) (bool, error) { return false, nil },
		now:             func() time.Time { return testNow },
		sentEvents:      map[sentEventKey]sentEvent{},
	}
	return env
}

func (e *testEnv) reconcile(t *testing.T) {
	t.Helper()
	if _, err := e.r.Reconcile(context.Background(), reconcile.Request{}); err != nil {
		t.Fatalf("reconcile failed: %v", err)
	}
}

func (e *testEnv) cluster(t *testing.T) *kubermaticv1.Cluster {
	t.Helper()
	cluster := &kubermaticv1.Cluster{}
	if err := e.seedClient.Get(context.Background(), types.NamespacedName{Name: clusterName}, cluster); err != nil {
		t.Fatal(err)
	}
	return cluster
}

func (e *testEnv) bootMode(t *testing.T, name string) (kubevirttypes.BootMode, bool) {
	t.Helper()
	md := &clusterv1alpha1.MachineDeployment{}
	if err := e.userClient.Get(context.Background(), types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: name}, md); err != nil {
		t.Fatal(err)
	}
	spec, err := secureboot.ReadSpec(md.Spec.Template.Spec.ProviderSpec)
	if err != nil {
		t.Fatal(err)
	}
	_, annotated := md.Annotations[secureboot.RolloutAnnotationKey]
	return spec.BootMode, annotated
}

func (e *testEnv) events() []string {
	var out []string
	for {
		select {
		case ev := <-e.recorder.Events:
			out = append(out, ev)
		default:
			return out
		}
	}
}

func expectCondition(t *testing.T, cluster *kubermaticv1.Cluster, conditionType kubermaticv1.ClusterConditionType, status corev1.ConditionStatus, reason string, messageParts ...string) {
	t.Helper()
	cond, ok := cluster.Status.Conditions[conditionType]
	if !ok {
		t.Fatalf("condition %s missing", conditionType)
	}
	if cond.Status != status || cond.Reason != reason {
		t.Fatalf("condition %s: want %s/%s, got %s/%s (%s)", conditionType, status, reason, cond.Status, cond.Reason, cond.Message)
	}
	for _, part := range messageParts {
		if !strings.Contains(cond.Message, part) {
			t.Errorf("condition %s message %q does not contain %q", conditionType, cond.Message, part)
		}
	}
}

func expectNoCondition(t *testing.T, cluster *kubermaticv1.Cluster, conditionType kubermaticv1.ClusterConditionType) {
	t.Helper()
	if cond, ok := cluster.Status.Conditions[conditionType]; ok {
		t.Fatalf("condition %s must not exist, got %+v", conditionType, cond)
	}
}

func TestNoPolicyNoConditions(t *testing.T) {
	cluster := newCluster("", true)
	cluster.Status.Conditions[kubermaticv1.ClusterConditionSecureBootCompliant] = kubermaticv1.ClusterCondition{Status: corev1.ConditionFalse}
	cluster.Status.Conditions[kubermaticv1.ClusterConditionSecureBootRolloutCompleted] = kubermaticv1.ClusterCondition{Status: corev1.ConditionTrue}

	env := newTestEnv(t, cluster, "", newMD("a", providerconfig.OperatingSystemUbuntu, ""))
	env.reconcile(t)

	got := env.cluster(t)
	expectNoCondition(t, got, kubermaticv1.ClusterConditionSecureBootCompliant)
	expectNoCondition(t, got, kubermaticv1.ClusterConditionSecureBootRolloutCompleted)
	if mode, _ := env.bootMode(t, "a"); mode != "" {
		t.Errorf("no MachineDeployment may change without the Cluster setting, got bootMode %q", mode)
	}
}

func TestCompliance(t *testing.T) {
	env := newTestEnv(t, newCluster("", true), kubermaticv1.KubeVirtSecureBootEnforcementAudit,
		newMD("sb", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot),
		newMD("bios", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeBIOS),
		newMD("fc", providerconfig.OperatingSystemFlatcar, ""),
		newMD("other-ns", providerconfig.OperatingSystemUbuntu, "", inNamespace("team-a")),
	)
	env.reconcile(t)

	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootCompliant, corev1.ConditionFalse,
		kubermaticv1.ReasonMachineDeploymentsWithoutSecureBoot,
		"3 of 4", "kube-system/bios", "kube-system/fc ("+secureboot.FlatcarUnsupportedMessage+")", "team-a/other-ns")
	expectNoCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted)

	if got := len(env.events()); got != 3 {
		t.Errorf("want 3 warning events, got %d", got)
	}

	// the same state sends no new events
	env.reconcile(t)
	if got := env.events(); len(got) != 0 {
		t.Errorf("want no repeated events, got %v", got)
	}

	// audit never changes a MachineDeployment
	if mode, _ := env.bootMode(t, "bios"); mode != kubevirttypes.BootModeBIOS {
		t.Errorf("audit changed bootMode to %q", mode)
	}
}

func TestComplianceAllSecureBoot(t *testing.T) {
	env := newTestEnv(t, newCluster("", true), kubermaticv1.KubeVirtSecureBootEnforcementEnforce,
		newMD("sb", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot),
	)
	env.reconcile(t)

	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootCompliant, corev1.ConditionTrue,
		kubermaticv1.ReasonAllMachineDeploymentsSecureBoot)
}

// TestComplianceFlatcarWithSecureBoot covers a Flatcar MachineDeployment that Enforce defaulted to
// Secure Boot: its nodes never boot, so it must not count as compliant.
func TestComplianceFlatcarWithSecureBoot(t *testing.T) {
	env := newTestEnv(t, newCluster("", true), kubermaticv1.KubeVirtSecureBootEnforcementEnforce,
		newMD("sb", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot),
		newMD("fc", providerconfig.OperatingSystemFlatcar, kubevirttypes.BootModeUEFISecureBoot),
	)
	env.reconcile(t)

	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootCompliant, corev1.ConditionFalse,
		kubermaticv1.ReasonMachineDeploymentsWithoutSecureBoot,
		"1 of 2", "kube-system/fc ("+secureboot.FlatcarUnsupportedMessage+")")

	got := env.events()
	if len(got) != 1 || !strings.Contains(got[0], "new machines will not join the cluster") {
		t.Errorf("want one warning event for the Flatcar MachineDeployment, got %v", got)
	}
}

func TestComplianceMessageCap(t *testing.T) {
	var objects []ctrlruntimeclient.Object
	for i := range 15 {
		objects = append(objects, newMD(fmt.Sprintf("md-%02d", i), providerconfig.OperatingSystemUbuntu, ""))
	}
	env := newTestEnv(t, newCluster("", true), kubermaticv1.KubeVirtSecureBootEnforcementAudit, objects...)
	env.reconcile(t)

	cond := env.cluster(t).Status.Conditions[kubermaticv1.ClusterConditionSecureBootCompliant]
	if !strings.Contains(cond.Message, "and 5 more") || strings.Contains(cond.Message, "md-10") {
		t.Errorf("message not capped: %q", cond.Message)
	}
}

func TestRolloutAllAtOnce(t *testing.T) {
	env := newTestEnv(t, newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true), "",
		newMD("b", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeBIOS),
		newMD("a", providerconfig.OperatingSystemUbuntu, ""),
		newMD("fc", providerconfig.OperatingSystemFlatcar, ""),
		newMD("other-ns", providerconfig.OperatingSystemUbuntu, "", inNamespace("team-a")),
	)

	env.reconcile(t)
	for _, name := range []string{"a", "b"} {
		if mode, annotated := env.bootMode(t, name); mode != kubevirttypes.BootModeUEFISecureBoot || !annotated {
			t.Fatalf("%s: want UEFISecureBoot with annotation, got %q annotated=%v", name, mode, annotated)
		}
	}
	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionFalse,
		kubermaticv1.ReasonSecureBootRolloutInProgress, "enabling Secure Boot on kube-system/a, kube-system/b")

	// machine-controller rolls out a with a new MachineSet; b is already done
	a := &clusterv1alpha1.MachineDeployment{}
	if err := env.userClient.Get(context.Background(), types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: "a"}, a); err != nil {
		t.Fatal(err)
	}
	if err := env.userClient.Create(context.Background(), newMachineSet(a, testNow.Add(-time.Minute))); err != nil {
		t.Fatal(err)
	}
	setRollingOut(t, env, "a")
	setComplete(t, env, "b")
	env.reconcile(t)
	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionFalse,
		kubermaticv1.ReasonSecureBootRolloutInProgress, "waiting for the rollout of: kube-system/a;")

	setComplete(t, env, "a")
	env.reconcile(t)

	got := env.cluster(t)
	expectCondition(t, got, kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionTrue,
		kubermaticv1.ReasonSecureBootRolloutCompleted, "updated: kube-system/a, kube-system/b", "skipped: kube-system/fc (Flatcar)")
	if mode, _ := env.bootMode(t, "fc"); mode != "" {
		t.Errorf("Flatcar must keep its firmware, got %q", mode)
	}
	other := &clusterv1alpha1.MachineDeployment{}
	if err := env.userClient.Get(context.Background(), types.NamespacedName{Namespace: "team-a", Name: "other-ns"}, other); err != nil {
		t.Fatal(err)
	}
	if spec, _ := secureboot.ReadSpec(other.Spec.Template.Spec.ProviderSpec); spec.BootMode != "" {
		t.Errorf("MachineDeployments outside kube-system must not be rolled, got %q", spec.BootMode)
	}

	var skippedEvent bool
	for _, ev := range env.events() {
		if strings.Contains(ev, eventReasonSecureBootSkipped) && strings.Contains(ev, secureboot.FlatcarUnsupportedMessage) {
			skippedEvent = true
		}
	}
	if !skippedEvent {
		t.Error("want a skipped warning event for the Flatcar MachineDeployment")
	}
}

// TestRolloutAndComplianceTogether covers a cluster with Ubuntu and Flatcar MachineDeployments and
// the Cluster setting on: the rollout is finished while compliance is not met.
func TestRolloutAndComplianceTogether(t *testing.T) {
	ubuntu := newMD("ubuntu", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot)
	ubuntu.Annotations = map[string]string{secureboot.RolloutAnnotationKey: "true"}
	env := newTestEnv(t, newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true), kubermaticv1.KubeVirtSecureBootEnforcementAudit,
		ubuntu,
		newMD("fc", providerconfig.OperatingSystemFlatcar, ""),
	)
	env.reconcile(t)

	got := env.cluster(t)
	expectCondition(t, got, kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionTrue, kubermaticv1.ReasonSecureBootRolloutCompleted, "updated: kube-system/ubuntu", "skipped: kube-system/fc (Flatcar)")
	expectCondition(t, got, kubermaticv1.ClusterConditionSecureBootCompliant, corev1.ConditionFalse, kubermaticv1.ReasonMachineDeploymentsWithoutSecureBoot, "kube-system/fc")
}

// TestRolloutDoesNotWaitForOtherMachineDeployments covers MachineDeployments that are busy for
// reasons unrelated to Secure Boot: a rollout a user started, or missing machines. machine-controller
// paces each MachineDeployment on its own, so KKP switches the pending ones right away.
func TestRolloutDoesNotWaitForOtherMachineDeployments(t *testing.T) {
	userRollout := newMD("user-rollout", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot, rollingOut)
	env := newTestEnv(t, newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true), "",
		newMD("a", providerconfig.OperatingSystemUbuntu, ""),
		newMD("short", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeBIOS, func(md *clusterv1alpha1.MachineDeployment) {
			md.Status.AvailableReplicas = 1
		}),
		userRollout,
		newMachineSet(userRollout, testNow.Add(-time.Minute)),
	)
	env.reconcile(t)

	for _, name := range []string{"a", "short"} {
		if mode, _ := env.bootMode(t, name); mode != kubevirttypes.BootModeUEFISecureBoot {
			t.Fatalf("%s: want UEFISecureBoot, got %q", name, mode)
		}
	}

	// a rollout KKP did not start does not hold the condition
	setComplete(t, env, "a")
	setComplete(t, env, "short")
	updateStatus(t, env, "short", func(md *clusterv1alpha1.MachineDeployment) { md.Status.AvailableReplicas = 2 })
	env.reconcile(t)
	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionTrue,
		kubermaticv1.ReasonSecureBootRolloutCompleted, "updated: kube-system/a, kube-system/short")
}

func TestRolloutHealthGate(t *testing.T) {
	testcases := []struct {
		name    string
		cluster func() *kubermaticv1.Cluster
	}{
		{name: "unhealthy", cluster: func() *kubermaticv1.Cluster {
			return newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, false)
		}},
		{name: "seed resources not up to date", cluster: func() *kubermaticv1.Cluster {
			c := newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true)
			c.Status.Conditions[kubermaticv1.ClusterConditionSeedResourcesUpToDate] = kubermaticv1.ClusterCondition{Status: corev1.ConditionFalse}
			return c
		}},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			env := newTestEnv(t, tc.cluster(), "", newMD("a", providerconfig.OperatingSystemUbuntu, ""))
			env.reconcile(t)

			if mode, _ := env.bootMode(t, "a"); mode != "" {
				t.Fatalf("no change allowed, got %q", mode)
			}
			expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionFalse,
				kubermaticv1.ReasonSecureBootRolloutWaitingForHealthyCluster)
		})
	}
}

// TestRolloutNotCompletedWithoutAvailableMachines covers a MachineDeployment with maxUnavailable
// above 0: its old machine is already gone, but the new one never joins the cluster.
func TestRolloutNotCompletedWithoutAvailableMachines(t *testing.T) {
	broken := newMD("a", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot, switchedByKKP, func(md *clusterv1alpha1.MachineDeployment) {
		md.Status.AvailableReplicas = 0
	})
	env := newTestEnv(t, newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true), "",
		broken, newMachineSet(broken, testNow.Add(-2*time.Hour)))
	env.reconcile(t)

	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionFalse,
		kubermaticv1.ReasonSecureBootRolloutInProgress, "waiting for the rollout of: kube-system/a (not all machines are available);")

	updateStatus(t, env, "a", func(md *clusterv1alpha1.MachineDeployment) { md.Status.AvailableReplicas = 2 })
	env.reconcile(t)
	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionTrue,
		kubermaticv1.ReasonSecureBootRolloutCompleted, "updated: kube-system/a")
}

func TestRolloutStall(t *testing.T) {
	stuck := newMD("a", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot, rollingOut, switchedByKKP)
	env := newTestEnv(t, newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true), "",
		stuck,
		newMachineSet(stuck, testNow.Add(-2*time.Hour)),
		newMachineSet(stuck, testNow.Add(-stallTimeout-time.Minute)),
		newMD("b", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot, switchedByKKP))
	env.reconcile(t)

	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionFalse,
		kubermaticv1.ReasonSecureBootRolloutStalled, "no rollout progress for 30m0s on: kube-system/a;")
}

func TestRolloutSettingRemoved(t *testing.T) {
	cluster := newCluster("", true)
	cluster.Status.Conditions[kubermaticv1.ClusterConditionSecureBootRolloutCompleted] = kubermaticv1.ClusterCondition{Status: corev1.ConditionTrue}
	sb := newMD("a", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot)

	env := newTestEnv(t, cluster, "", sb)
	env.reconcile(t)

	expectNoCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted)
	if mode, _ := env.bootMode(t, "a"); mode != kubevirttypes.BootModeUEFISecureBoot {
		t.Errorf("removing the setting must switch nothing back, got %q", mode)
	}
}

func TestRolloutStaleCacheConflicts(t *testing.T) {
	env := newTestEnv(t, newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true), "",
		newMD("a", providerconfig.OperatingSystemUbuntu, ""))

	stale := &clusterv1alpha1.MachineDeployment{}
	if err := env.userClient.Get(context.Background(), types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: "a"}, stale); err != nil {
		t.Fatal(err)
	}
	fresh := stale.DeepCopy()
	fresh.Labels = map[string]string{"changed": "true"}
	if err := env.userClient.Update(context.Background(), fresh); err != nil {
		t.Fatal(err)
	}

	if err := env.r.enableSecureBoot(context.Background(), stale); err == nil {
		t.Fatal("patching a stale MachineDeployment must fail")
	}
}

var machineSetCount int

func newMachineSet(owner *clusterv1alpha1.MachineDeployment, created time.Time) *clusterv1alpha1.MachineSet {
	machineSetCount++
	name := fmt.Sprintf("%s-%d", owner.Name, machineSetCount)
	return &clusterv1alpha1.MachineSet{
		ObjectMeta: metav1.ObjectMeta{
			Name:              name,
			UID:               types.UID("uid-" + name),
			Namespace:         owner.Namespace,
			CreationTimestamp: metav1.NewTime(created),
			OwnerReferences: []metav1.OwnerReference{{
				APIVersion: clusterv1alpha1.SchemeGroupVersion.String(), Kind: "MachineDeployment",
				Name: owner.Name, UID: owner.UID, Controller: ptr.To(true),
			}},
		},
	}
}

func setRollingOut(t *testing.T, env *testEnv, name string) {
	t.Helper()
	updateStatus(t, env, name, func(md *clusterv1alpha1.MachineDeployment) { md.Status.UpdatedReplicas = 1 })
}

func setComplete(t *testing.T, env *testEnv, name string) {
	t.Helper()
	updateStatus(t, env, name, func(md *clusterv1alpha1.MachineDeployment) {
		md.Status.ObservedGeneration = md.Generation
		md.Status.UpdatedReplicas = 2
	})
}

func updateStatus(t *testing.T, env *testEnv, name string, mutate func(*clusterv1alpha1.MachineDeployment)) {
	t.Helper()
	md := &clusterv1alpha1.MachineDeployment{}
	if err := env.userClient.Get(context.Background(), types.NamespacedName{Namespace: metav1.NamespaceSystem, Name: name}, md); err != nil {
		t.Fatal(err)
	}
	mutate(md)
	if err := env.userClient.Status().Update(context.Background(), md); err != nil {
		t.Fatal(err)
	}
}

// TestRolloutReplacingOldMachineSet checks that old machines in an older MachineSet count as a
// template rollout even when the MachineDeployment status has not caught up.
func TestRolloutReplacingOldMachineSet(t *testing.T) {
	rolling := newMD("a", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot, switchedByKKP)
	old := newMachineSet(rolling, testNow.Add(-24*time.Hour))
	old.Status.Replicas = 1
	env := newTestEnv(t, newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true), "",
		rolling, old, newMachineSet(rolling, testNow.Add(-time.Minute)))
	env.reconcile(t)

	expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionFalse,
		kubermaticv1.ReasonSecureBootRolloutInProgress, "waiting for the rollout of: kube-system/a;")
}

// TestRolloutSlowButProgressing covers a rollout of a larger MachineDeployment that runs longer
// than stallTimeout but keeps replacing nodes: it is stalled only when no new Machine was created
// in the newest MachineSet for stallTimeout.
func TestRolloutSlowButProgressing(t *testing.T) {
	testcases := []struct {
		name          string
		newestMachine time.Duration
		wantReason    string
	}{
		{name: "progressing", newestMachine: 5 * time.Minute, wantReason: kubermaticv1.ReasonSecureBootRolloutInProgress},
		{name: "no progress", newestMachine: stallTimeout + time.Minute, wantReason: kubermaticv1.ReasonSecureBootRolloutStalled},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			big := newMD("a", providerconfig.OperatingSystemUbuntu, kubevirttypes.BootModeUEFISecureBoot, switchedByKKP, func(md *clusterv1alpha1.MachineDeployment) {
				md.Spec.Replicas = ptr.To[int32](5)
				md.Status.Replicas = 6
				md.Status.UpdatedReplicas = 4 // four of five nodes already replaced
				md.Status.AvailableReplicas = 5
			})
			old := newMachineSet(big, testNow.Add(-48*time.Hour))
			old.Spec.Replicas = ptr.To[int32](1)
			current := newMachineSet(big, testNow.Add(-90*time.Minute))

			objects := []ctrlruntimeclient.Object{big, old, current}
			for i, age := range []time.Duration{90 * time.Minute, 75 * time.Minute, 60 * time.Minute, tc.newestMachine} {
				objects = append(objects, &clusterv1alpha1.Machine{ObjectMeta: metav1.ObjectMeta{
					Name:              fmt.Sprintf("a-new-%d", i),
					Namespace:         metav1.NamespaceSystem,
					CreationTimestamp: metav1.NewTime(testNow.Add(-age)),
					OwnerReferences: []metav1.OwnerReference{{
						APIVersion: clusterv1alpha1.SchemeGroupVersion.String(), Kind: "MachineSet",
						Name: current.Name, UID: current.UID, Controller: ptr.To(true),
					}},
				}})
			}

			env := newTestEnv(t, newCluster(kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled, true), "", objects...)
			result, err := env.r.Reconcile(context.Background(), reconcile.Request{})
			if err != nil {
				t.Fatal(err)
			}

			expectCondition(t, env.cluster(t), kubermaticv1.ClusterConditionSecureBootRolloutCompleted, corev1.ConditionFalse, tc.wantReason, "kube-system/a")
			if want := stallTimeout - tc.newestMachine; want > 0 && result.RequeueAfter != want {
				t.Errorf("want a requeue at the stall deadline in %s, got %s", want, result.RequeueAfter)
			}
		})
	}
}
