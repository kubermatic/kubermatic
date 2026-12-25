//go:build integration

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
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager/resources/resources/machine"
	machinecontroller "k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager/resources/resources/machine-controller"
	"k8c.io/kubermatic/v2/pkg/machine/secureboot"
	"k8c.io/kubermatic/v2/pkg/resources"
	machinedeploymentsecureboot "k8c.io/kubermatic/v2/pkg/webhook/machinedeployment/secureboot"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"
	kubevirttypes "k8c.io/machine-controller/sdk/cloudprovider/kubevirt"
	"k8c.io/machine-controller/sdk/providerconfig"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	autoscalingv1 "k8s.io/api/autoscaling/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

const legacyImage = "http://images/ubuntu.img"

// dummyCA is replaced by the envtest CA bundle.
var dummyCA = &x509.Certificate{Raw: []byte("ca")}

// legacyProviderSpec uses odd key order and whitespace on purpose, the API server stores the value as sent.
func legacyProviderSpec(bootMode kubevirttypes.BootMode, image string) string {
	bootModeField := ""
	if bootMode != "" {
		bootModeField = fmt.Sprintf(`, "bootMode": %q`, bootMode)
	}
	return fmt.Sprintf(`{"sshPublicKeys": ["ssh-ed25519 AAAA"], "operatingSystem": "ubuntu", "operatingSystemSpec": {"distUpgradeOnBoot": false},
  "cloudProviderSpec": {"virtualMachine": {"template": {"primaryDisk": {"osImage": %q, "size": "10Gi", "storageClassName": "sc"}, "memory": "4Gi", "cpus": "2"}%s}, "clusterName": "c1"},
  "cloudProvider": "kubevirt"}`, image, bootModeField)
}

func newIntegrationMD(name string, bootMode kubevirttypes.BootMode) *clusterv1alpha1.MachineDeployment {
	return &clusterv1alpha1.MachineDeployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: metav1.NamespaceDefault},
		Spec: clusterv1alpha1.MachineDeploymentSpec{
			Replicas: ptr.To[int32](1),
			Selector: metav1.LabelSelector{MatchLabels: map[string]string{"md": name}},
			Template: clusterv1alpha1.MachineTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"md": name}},
				Spec: clusterv1alpha1.MachineSpec{
					ProviderSpec: clusterv1alpha1.ProviderSpec{Value: &runtime.RawExtension{Raw: []byte(legacyProviderSpec(bootMode, legacyImage))}},
					Versions:     clusterv1alpha1.MachineVersionInfo{Kubelet: "1.33.0"},
				},
			},
		},
	}
}

// startEnv starts an API server with the MachineDeployment CRD and the KKP Secure Boot webhooks
// for the given policy, served by the real handlers through the real webhook configurations.
func startEnv(t *testing.T, policy secureboot.Policy) (context.Context, ctrlruntimeclient.Client, func(bool)) {
	t.Helper()

	_, crdReconciler := machinecontroller.MachineDeploymentCRDReconciler()()
	crd, err := crdReconciler(&apiextensionsv1.CustomResourceDefinition{ObjectMeta: metav1.ObjectMeta{Name: resources.MachineDeploymentCRDName}})
	if err != nil {
		t.Fatal(err)
	}

	// the configurations as UCCM renders them; envtest points them at the local server
	_, mutatingReconciler := machine.SecureBootMutatingWebhookConfigurationReconciler(dummyCA, "cluster-test")()
	mutating, err := mutatingReconciler(&admissionregistrationv1.MutatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: machine.SecureBootWebhookName}})
	if err != nil {
		t.Fatal(err)
	}
	_, validatingReconciler := machine.SecureBootValidatingWebhookConfigurationReconciler(dummyCA, "cluster-test")()
	validating, err := validatingReconciler(&admissionregistrationv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: machine.SecureBootWebhookName}})
	if err != nil {
		t.Fatal(err)
	}
	mutating.Webhooks[0].ClientConfig = admissionregistrationv1.WebhookClientConfig{Service: &admissionregistrationv1.ServiceReference{
		Path: ptr.To(strings.TrimPrefix(resources.MachineDeploymentSecureBootMutatingWebhookPath, "/")),
	}}
	validating.Webhooks[0].ClientConfig = admissionregistrationv1.WebhookClientConfig{Service: &admissionregistrationv1.ServiceReference{
		Path: ptr.To(strings.TrimPrefix(resources.MachineDeploymentSecureBootValidatingWebhookPath, "/")),
	}}

	env := &envtest.Environment{
		CRDInstallOptions: envtest.CRDInstallOptions{CRDs: []*apiextensionsv1.CustomResourceDefinition{crd}},
		WebhookInstallOptions: envtest.WebhookInstallOptions{
			MutatingWebhooks:   []*admissionregistrationv1.MutatingWebhookConfiguration{mutating},
			ValidatingWebhooks: []*admissionregistrationv1.ValidatingWebhookConfiguration{validating},
		},
	}
	cfg, err := env.Start()
	if err != nil {
		t.Fatalf("failed to start envtest: %v", err)
	}
	t.Cleanup(func() {
		if err := env.Stop(); err != nil {
			t.Errorf("failed to stop envtest: %v", err)
		}
	})

	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{clusterv1alpha1.AddToScheme, admissionregistrationv1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}

	opts := env.WebhookInstallOptions
	mgr, err := manager.New(cfg, manager.Options{
		Scheme:  scheme,
		Metrics: metricsserver.Options{BindAddress: "0"},
		WebhookServer: webhook.NewServer(webhook.Options{
			Host:    opts.LocalServingHost,
			Port:    opts.LocalServingPort,
			CertDir: opts.LocalServingCertDir,
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := builder.WebhookManagedBy(mgr, &clusterv1alpha1.MachineDeployment{}).
		WithDefaulter(machinedeploymentsecureboot.NewMutator(policy)).
		WithValidator(machinedeploymentsecureboot.NewValidator(policy)).
		WithDefaulterCustomPath(resources.MachineDeploymentSecureBootMutatingWebhookPath).
		WithValidatorCustomPath(resources.MachineDeploymentSecureBootValidatingWebhookPath).
		Complete(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go func() {
		if err := mgr.Start(ctx); err != nil {
			t.Errorf("manager failed: %v", err)
		}
	}()

	addr := net.JoinHostPort(opts.LocalServingHost, fmt.Sprintf("%d", opts.LocalServingPort))
	dialer := &tls.Dialer{Config: &tls.Config{InsecureSkipVerify: true}} //nolint:gosec
	if err := waitFor(10*time.Second, func() bool {
		conn, err := dialer.DialContext(ctx, "tcp", addr)
		if err != nil {
			return false
		}
		conn.Close()
		return true
	}); err != nil {
		t.Fatalf("webhook server did not start: %v", err)
	}

	client, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: scheme})
	if err != nil {
		t.Fatal(err)
	}

	installed := []ctrlruntimeclient.Object{mutating.DeepCopy(), validating.DeepCopy()}
	if err := client.Get(ctx, types.NamespacedName{Name: machine.SecureBootWebhookName}, installed[0]); err != nil {
		t.Fatal(err)
	}
	if err := client.Get(ctx, types.NamespacedName{Name: machine.SecureBootWebhookName}, installed[1]); err != nil {
		t.Fatal(err)
	}

	// setWebhooks removes or restores the configurations, as UCCM does when the policy toggles
	setWebhooks := func(on bool) {
		t.Helper()
		for _, object := range installed {
			obj := object.DeepCopyObject().(ctrlruntimeclient.Object)
			if on {
				obj.SetResourceVersion("")
				obj.SetUID("")
				if err := client.Create(ctx, obj); err != nil {
					t.Fatal(err)
				}
			} else if err := client.Delete(ctx, obj); err != nil {
				t.Fatal(err)
			}
		}
		// admission configuration changes reach the API server asynchronously
		time.Sleep(2 * time.Second)
	}

	return ctx, client, setWebhooks
}

func waitFor(timeout time.Duration, cond func() bool) error {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		if cond() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	return fmt.Errorf("timed out after %s", timeout)
}

func readBootMode(t *testing.T, md *clusterv1alpha1.MachineDeployment) kubevirttypes.BootMode {
	t.Helper()
	spec, err := secureboot.ReadSpec(md.Spec.Template.Spec.ProviderSpec)
	if err != nil {
		t.Fatal(err)
	}
	return spec.BootMode
}

func setImage(t *testing.T, md *clusterv1alpha1.MachineDeployment, bootMode kubevirttypes.BootMode, image string) {
	t.Helper()
	md.Spec.Template.Spec.ProviderSpec.Value = &runtime.RawExtension{Raw: []byte(legacyProviderSpec(bootMode, image))}
}

func TestEnforceAdmission(t *testing.T) {
	ctx, client, setWebhooks := startEnv(t, secureboot.Policy{Enforcement: kubermaticv1.KubeVirtSecureBootEnforcementEnforce})

	// a MachineDeployment from before the datacenter enforced Secure Boot
	setWebhooks(false)
	legacy := newIntegrationMD("legacy", "")
	if err := client.Create(ctx, legacy); err != nil {
		t.Fatal(err)
	}
	setWebhooks(true)

	t.Run("create without bootMode gets UEFISecureBoot", func(t *testing.T) {
		md := newIntegrationMD("new", "")
		if err := client.Create(ctx, md); err != nil {
			t.Fatal(err)
		}
		if mode := readBootMode(t, md); mode != kubevirttypes.BootModeUEFISecureBoot {
			t.Fatalf("want UEFISecureBoot, got %q", mode)
		}
	})

	t.Run("create with BIOS is rejected", func(t *testing.T) {
		if err := client.Create(ctx, newIntegrationMD("bios", kubevirttypes.BootModeBIOS)); err == nil {
			t.Fatal("want rejection")
		}
	})

	t.Run("legacy MachineDeployment can be scaled, upgraded and annotated", func(t *testing.T) {
		md := &clusterv1alpha1.MachineDeployment{}
		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(legacy), md); err != nil {
			t.Fatal(err)
		}
		md.Spec.Replicas = ptr.To[int32](3)
		md.Spec.Template.Spec.Versions.Kubelet = "1.34.0"
		md.Annotations = map[string]string{"k8c.io/operating-system-profile": "osp-ubuntu"}
		md.Finalizers = []string{"test.k8c.io/finalizer"}
		if err := client.Update(ctx, md); err != nil {
			t.Fatalf("update rejected: %v", err)
		}

		scale := &autoscalingv1.Scale{Spec: autoscalingv1.ScaleSpec{Replicas: 0}}
		if err := client.SubResource("scale").Update(ctx, md, ctrlruntimeclient.WithSubResourceBody(scale)); err != nil {
			t.Fatalf("scale rejected: %v", err)
		}

		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(legacy), md); err != nil {
			t.Fatal(err)
		}
		if mode := readBootMode(t, md); mode != "" {
			t.Fatalf("an update must never add bootMode, got %q", mode)
		}
	})

	t.Run("legacy MachineDeployment provider spec change is rejected unless it turns Secure Boot on", func(t *testing.T) {
		md := &clusterv1alpha1.MachineDeployment{}
		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(legacy), md); err != nil {
			t.Fatal(err)
		}
		setImage(t, md, "", "http://images/other.img")
		if err := client.Update(ctx, md); err == nil {
			t.Fatal("want rejection")
		}

		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(legacy), md); err != nil {
			t.Fatal(err)
		}
		setImage(t, md, kubevirttypes.BootModeUEFISecureBoot, "http://images/other.img")
		if err := client.Update(ctx, md); err != nil {
			t.Fatalf("update with Secure Boot rejected: %v", err)
		}
	})

	t.Run("Secure Boot back to BIOS is rejected", func(t *testing.T) {
		md := &clusterv1alpha1.MachineDeployment{}
		if err := client.Get(ctx, types.NamespacedName{Namespace: metav1.NamespaceDefault, Name: "new"}, md); err != nil {
			t.Fatal(err)
		}
		setImage(t, md, kubevirttypes.BootModeBIOS, legacyImage)
		if err := client.Update(ctx, md); err == nil {
			t.Fatal("want rejection")
		}
	})
}

func TestClusterSettingAdmissionAndPatch(t *testing.T) {
	ctx, client, _ := startEnv(t, secureboot.Policy{ClusterSetting: kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled})

	md := newIntegrationMD("bios", kubevirttypes.BootModeBIOS)
	if err := client.Create(ctx, md); err != nil {
		t.Fatalf("explicit BIOS must be accepted under the Cluster setting: %v", err)
	}
	before := md.DeepCopy()

	r := &reconciler{log: zap.NewNop().Sugar(), userClient: client, userRecorder: events.NewFakeRecorder(10)}

	t.Run("stale object conflicts", func(t *testing.T) {
		stale := md.DeepCopy()
		fresh := md.DeepCopy()
		fresh.Labels = map[string]string{"changed": "true"}
		if err := client.Update(ctx, fresh); err != nil {
			t.Fatal(err)
		}
		err := r.enableSecureBoot(ctx, stale)
		if !apierrors.IsConflict(err) {
			t.Fatalf("want a conflict, got %v", err)
		}
		before = fresh
	})

	t.Run("merge patch changes only bootMode and the annotation", func(t *testing.T) {
		if err := r.enableSecureBoot(ctx, before.DeepCopy()); err != nil {
			t.Fatal(err)
		}

		after := &clusterv1alpha1.MachineDeployment{}
		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(md), after); err != nil {
			t.Fatal(err)
		}
		if after.Annotations[secureboot.RolloutAnnotationKey] != "true" {
			t.Errorf("annotation missing: %v", after.Annotations)
		}
		if after.Generation != before.Generation+1 {
			t.Errorf("want one spec change, generation %d -> %d", before.Generation, after.Generation)
		}

		var beforeValue, afterValue map[string]any
		if err := json.Unmarshal(before.Spec.Template.Spec.ProviderSpec.Value.Raw, &beforeValue); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(after.Spec.Template.Spec.ProviderSpec.Value.Raw, &afterValue); err != nil {
			t.Fatal(err)
		}
		vm := afterValue["cloudProviderSpec"].(map[string]any)["virtualMachine"].(map[string]any)
		if vm["bootMode"] != string(kubevirttypes.BootModeUEFISecureBoot) {
			t.Fatalf("want UEFISecureBoot, got %v", vm["bootMode"])
		}
		beforeValue["cloudProviderSpec"].(map[string]any)["virtualMachine"].(map[string]any)["bootMode"] = string(kubevirttypes.BootModeUEFISecureBoot)
		beforeJSON, _ := json.Marshal(beforeValue)
		afterJSON, _ := json.Marshal(afterValue)
		if string(beforeJSON) != string(afterJSON) {
			t.Errorf("provider spec changed beyond bootMode:\nbefore %s\nafter  %s", beforeJSON, afterJSON)
		}
	})

	t.Run("switching back is rejected", func(t *testing.T) {
		current := &clusterv1alpha1.MachineDeployment{}
		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(md), current); err != nil {
			t.Fatal(err)
		}
		setImage(t, current, "", legacyImage)
		if err := client.Update(ctx, current); err == nil {
			t.Fatal("want rejection")
		}
	})

	t.Run("Flatcar create keeps bootMode unset", func(t *testing.T) {
		flatcar := newIntegrationMD("flatcar", "")
		flatcar.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(strings.Replace(legacyProviderSpec("", legacyImage), `"ubuntu"`, fmt.Sprintf("%q", providerconfig.OperatingSystemFlatcar), 1))
		if err := client.Create(ctx, flatcar); err != nil {
			t.Fatal(err)
		}
		if mode := readBootMode(t, flatcar); mode != "" {
			t.Fatalf("want unset, got %q", mode)
		}
	})
}
