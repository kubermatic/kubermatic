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

package secureboot

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"
	kubevirttypes "k8c.io/machine-controller/sdk/cloudprovider/kubevirt"
	"k8c.io/machine-controller/sdk/providerconfig"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
)

const (
	ubuntu  = providerconfig.OperatingSystemUbuntu
	flatcar = providerconfig.OperatingSystemFlatcar
)

// kubevirtValue returns a KubeVirt provider spec value. An empty bootMode leaves the key out.
func kubevirtValue(os providerconfig.OperatingSystem, bootMode kubevirttypes.BootMode, image string) string {
	bootModeField := ""
	if bootMode != "" {
		bootModeField = fmt.Sprintf(`,"bootMode":%q`, bootMode)
	}
	return fmt.Sprintf(`{"cloudProvider":"kubevirt","cloudProviderSpec":{"clusterName":"c1","virtualMachine":{"template":{"cpus":"2","memory":"4Gi","primaryDisk":{"osImage":%q,"size":"10Gi","storageClassName":"sc"}}%s}},"operatingSystem":%q,"operatingSystemSpec":{"distUpgradeOnBoot":false},"sshPublicKeys":["ssh-ed25519 AAAA"]}`,
		image, bootModeField, os)
}

func md(value string) *clusterv1alpha1.MachineDeployment {
	return &clusterv1alpha1.MachineDeployment{
		ObjectMeta: metav1.ObjectMeta{Name: "md", Namespace: "kube-system", Generation: 1},
		Spec: clusterv1alpha1.MachineDeploymentSpec{
			Replicas: ptr.To[int32](2),
			Template: clusterv1alpha1.MachineTemplateSpec{
				Spec: clusterv1alpha1.MachineSpec{
					ProviderSpec: clusterv1alpha1.ProviderSpec{Value: &runtime.RawExtension{Raw: []byte(value)}},
					Versions:     clusterv1alpha1.MachineVersionInfo{Kubelet: "1.33.0"},
				},
			},
		},
	}
}

var (
	enforce = Policy{Enforcement: kubermaticv1.KubeVirtSecureBootEnforcementEnforce}
	audit   = Policy{Enforcement: kubermaticv1.KubeVirtSecureBootEnforcementAudit}
	setting = Policy{ClusterSetting: kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled}
	none    = Policy{}
)

func TestValidateCreate(t *testing.T) {
	testcases := []struct {
		name    string
		policy  Policy
		value   string
		wantErr bool
	}{
		{name: "no policy accepts BIOS", policy: none, value: kubevirtValue(ubuntu, kubevirttypes.BootModeBIOS, "img")},
		{name: "audit accepts unset", policy: audit, value: kubevirtValue(ubuntu, "", "img")},
		{name: "enforce rejects unset", policy: enforce, value: kubevirtValue(ubuntu, "", "img"), wantErr: true},
		{name: "enforce rejects BIOS", policy: enforce, value: kubevirtValue(ubuntu, kubevirttypes.BootModeBIOS, "img"), wantErr: true},
		{name: "enforce rejects UEFI", policy: enforce, value: kubevirtValue(ubuntu, kubevirttypes.BootModeUEFI, "img"), wantErr: true},
		{name: "enforce accepts UEFISecureBoot", policy: enforce, value: kubevirtValue(ubuntu, kubevirttypes.BootModeUEFISecureBoot, "img")},
		{name: "enforce accepts Flatcar with UEFISecureBoot", policy: enforce, value: kubevirtValue(flatcar, kubevirttypes.BootModeUEFISecureBoot, "img")},
		{name: "enforce accepts other OS with UEFISecureBoot", policy: enforce, value: kubevirtValue(providerconfig.OperatingSystemRHEL, kubevirttypes.BootModeUEFISecureBoot, "img")},
		{name: "enforce ignores other providers", policy: enforce, value: `{"cloudProvider":"aws","cloudProviderSpec":{},"operatingSystem":"ubuntu"}`},
		{name: "enforce rejects an unreadable spec", policy: enforce, value: `{"cloudProvider":"kubevirt","cloudProviderSpec":{"unknown":true},"operatingSystem":"ubuntu"}`, wantErr: true},
		{name: "cluster setting accepts explicit BIOS", policy: setting, value: kubevirtValue(ubuntu, kubevirttypes.BootModeBIOS, "img")},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.policy.Validate(nil, md(tc.value))
			if (err != nil) != tc.wantErr {
				t.Fatalf("wantErr=%v, got %v", tc.wantErr, err)
			}
		})
	}
}

func TestValidateUpdate(t *testing.T) {
	bios := kubevirtValue(ubuntu, kubevirttypes.BootModeBIOS, "img")
	unset := kubevirtValue(ubuntu, "", "img")
	sb := kubevirtValue(ubuntu, kubevirttypes.BootModeUEFISecureBoot, "img")

	testcases := []struct {
		name    string
		policy  Policy
		old     *clusterv1alpha1.MachineDeployment
		new     func(*clusterv1alpha1.MachineDeployment)
		wantErr bool
	}{
		{
			name: "enforce accepts scaling a legacy MachineDeployment", policy: enforce, old: md(unset),
			new: func(m *clusterv1alpha1.MachineDeployment) { m.Spec.Replicas = ptr.To[int32](5) },
		},
		{
			name: "enforce accepts a kubelet upgrade", policy: enforce, old: md(unset),
			new: func(m *clusterv1alpha1.MachineDeployment) { m.Spec.Template.Spec.Versions.Kubelet = "1.34.0" },
		},
		{
			name: "enforce accepts annotation and finalizer changes", policy: enforce, old: md(bios),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Annotations = map[string]string{"k8c.io/operating-system-profile": "osp-ubuntu", "machinedeployment.clusters.k8s.io/revision": "2"}
				m.Finalizers = []string{"foregroundDeletion"}
				m.Spec.Template.Labels = map[string]string{"a": "b"}
			},
		},
		{
			name: "enforce accepts the same content with other key order and whitespace", policy: enforce, old: md(unset),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = changeEncoding(t, unset)
			},
		},
		{
			name: "enforce accepts a ConfigVarString written as an object", policy: enforce, old: md(unset),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(`{"cloudProvider":"kubevirt","cloudProviderSpec":{"clusterName":{"value":"c1"},"virtualMachine":{"template":{"cpus":"2","memory":"4Gi","primaryDisk":{"osImage":"img","size":"10Gi","storageClassName":"sc"}}}},"operatingSystem":"ubuntu","operatingSystemSpec":{"distUpgradeOnBoot":false},"sshPublicKeys":["ssh-ed25519 AAAA"]}`)
			},
		},
		{
			name: "enforce rejects an image change without Secure Boot", policy: enforce, old: md(unset),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(kubevirtValue(ubuntu, "", "img2"))
			},
			wantErr: true,
		},
		{
			name: "enforce rejects an OS spec change without Secure Boot", policy: enforce, old: md(unset),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(`{"cloudProvider":"kubevirt","cloudProviderSpec":{"clusterName":"c1","virtualMachine":{"template":{"cpus":"2","memory":"4Gi","primaryDisk":{"osImage":"img","size":"10Gi","storageClassName":"sc"}}}},"operatingSystem":"ubuntu","operatingSystemSpec":{"distUpgradeOnBoot":true},"sshPublicKeys":["ssh-ed25519 AAAA"]}`)
			},
			wantErr: true,
		},
		{
			name: "enforce accepts a change that turns Secure Boot on", policy: enforce, old: md(bios),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(kubevirtValue(ubuntu, kubevirttypes.BootModeUEFISecureBoot, "img2"))
			},
		},
		{
			name: "enforce rejects Secure Boot to BIOS", policy: enforce, old: md(sb),
			new:     func(m *clusterv1alpha1.MachineDeployment) { m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(bios) },
			wantErr: true,
		},
		{
			name: "enforce rejects Secure Boot to UEFI", policy: enforce, old: md(sb),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(kubevirtValue(ubuntu, kubevirttypes.BootModeUEFI, "img"))
			},
			wantErr: true,
		},
		{
			name: "enforce rejects Secure Boot to unset", policy: enforce, old: md(sb),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(unset)
			},
			wantErr: true,
		},
		{
			name: "enforce accepts finalizer removal on a deleting object", policy: enforce, old: md(bios),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.DeletionTimestamp = ptr.To(metav1.Now())
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(kubevirtValue(ubuntu, "", "other"))
			},
		},
		{
			name: "audit accepts Secure Boot to BIOS", policy: audit, old: md(sb),
			new: func(m *clusterv1alpha1.MachineDeployment) { m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(bios) },
		},
		{
			name: "cluster setting rejects Secure Boot to BIOS", policy: setting, old: md(sb),
			new:     func(m *clusterv1alpha1.MachineDeployment) { m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(bios) },
			wantErr: true,
		},
		{
			name: "cluster setting rejects Secure Boot to unset", policy: setting, old: md(sb),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(unset)
			},
			wantErr: true,
		},
		{
			name: "cluster setting accepts a BIOS image change", policy: setting, old: md(bios),
			new: func(m *clusterv1alpha1.MachineDeployment) {
				m.Spec.Template.Spec.ProviderSpec.Value.Raw = []byte(kubevirtValue(ubuntu, kubevirttypes.BootModeBIOS, "img2"))
			},
		},
		{
			name: "cluster setting accepts scaling a Secure Boot MachineDeployment", policy: setting, old: md(sb),
			new: func(m *clusterv1alpha1.MachineDeployment) { m.Spec.Replicas = ptr.To[int32](0) },
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			updated := tc.old.DeepCopy()
			tc.new(updated)
			err := tc.policy.Validate(tc.old, updated)
			if (err != nil) != tc.wantErr {
				t.Fatalf("wantErr=%v, got %v", tc.wantErr, err)
			}
		})
	}
}

// changeEncoding returns the same JSON content with sorted keys and indentation.
func changeEncoding(t *testing.T, value string) []byte {
	t.Helper()
	var decoded any
	if err := json.Unmarshal([]byte(value), &decoded); err != nil {
		t.Fatal(err)
	}
	out, err := json.MarshalIndent(decoded, "", "    ")
	if err != nil {
		t.Fatal(err)
	}
	if string(out) == value {
		t.Fatal("re-encoding did not change the bytes")
	}
	return out
}

func TestNeedsDefault(t *testing.T) {
	testcases := []struct {
		name   string
		policy Policy
		spec   Spec
		want   bool
	}{
		{name: "no policy", policy: none, spec: Spec{KubeVirt: true, OperatingSystem: ubuntu}},
		{name: "audit", policy: audit, spec: Spec{KubeVirt: true, OperatingSystem: ubuntu}},
		{name: "enforce, unset", policy: enforce, spec: Spec{KubeVirt: true, OperatingSystem: ubuntu}, want: true},
		{name: "enforce, Flatcar", policy: enforce, spec: Spec{KubeVirt: true, OperatingSystem: flatcar}, want: true},
		{name: "enforce, explicit BIOS", policy: enforce, spec: Spec{KubeVirt: true, OperatingSystem: ubuntu, BootMode: kubevirttypes.BootModeBIOS}},
		{name: "enforce, not KubeVirt", policy: enforce, spec: Spec{OperatingSystem: ubuntu}},
		{name: "cluster setting, unset", policy: setting, spec: Spec{KubeVirt: true, OperatingSystem: ubuntu}, want: true},
		{name: "cluster setting, Flatcar", policy: setting, spec: Spec{KubeVirt: true, OperatingSystem: flatcar}},
		{name: "cluster setting, explicit UEFI", policy: setting, spec: Spec{KubeVirt: true, OperatingSystem: ubuntu, BootMode: kubevirttypes.BootModeUEFI}},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.policy.NeedsDefault(tc.spec); got != tc.want {
				t.Errorf("want %v, got %v", tc.want, got)
			}
		})
	}
}

func TestSetSecureBoot(t *testing.T) {
	m := md(kubevirtValue(ubuntu, "", "img"))

	if err := SetSecureBoot(&m.Spec.Template.Spec.ProviderSpec); err != nil {
		t.Fatal(err)
	}

	spec, err := ReadSpec(m.Spec.Template.Spec.ProviderSpec)
	if err != nil {
		t.Fatal(err)
	}
	if !spec.SecureBoot() {
		t.Fatalf("expected UEFISecureBoot, got %q", spec.BootMode)
	}

	// setting bootMode must be the only change
	changed, err := ProviderSpecChanged(clusterv1alpha1.ProviderSpec{Value: &runtime.RawExtension{Raw: []byte(kubevirtValue(ubuntu, kubevirttypes.BootModeUEFISecureBoot, "img"))}}, m.Spec.Template.Spec.ProviderSpec)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("SetSecureBoot changed more than bootMode")
	}
}

func TestValidateSwitchBackMessage(t *testing.T) {
	old := md(kubevirtValue(ubuntu, kubevirttypes.BootModeUEFISecureBoot, "img"))
	updated := md(kubevirtValue(ubuntu, "", "img"))

	err := setting.Validate(old, updated)
	if err == nil || !strings.HasSuffix(err.Error(), `from "UEFISecureBoot" to unset`) {
		t.Fatalf("want a message naming the unset bootMode, got %v", err)
	}
}
