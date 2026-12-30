/*
Copyright 2022 The Kubermatic Kubernetes Platform contributors.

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

package main

import (
	"flag"
	"fmt"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	kubermaticlog "k8c.io/kubermatic/v2/pkg/log"
	"k8c.io/kubermatic/v2/pkg/machine/secureboot"
	"k8c.io/kubermatic/v2/pkg/resources/certificates"
	"k8c.io/kubermatic/v2/pkg/util/flagopts"
	"k8c.io/kubermatic/v2/pkg/webhook"

	"k8s.io/klog/v2"
)

type appOptions struct {
	seedWebhook            webhook.Options
	userWebhook            webhook.Options
	pprof                  flagopts.PProf
	log                    kubermaticlog.Options
	caBundle               *certificates.CABundle
	projectID              string
	clusterName            string
	kubeVirtInfraNamespace string
	secureBootPolicy       secureboot.Policy
}

func initApplicationOptions() (appOptions, error) {
	c := appOptions{
		log: kubermaticlog.NewDefaultOptions(),
	}

	klog.InitFlags(nil)

	c.seedWebhook.AddFlags(flag.CommandLine, "seed-webhook")
	c.userWebhook.AddFlags(flag.CommandLine, "user-webhook")

	c.pprof.AddFlags(flag.CommandLine)
	c.log.AddFlags(flag.CommandLine)

	var caBundleFile string
	var projectID string
	var clusterName string
	var kubeVirtInfraNamespace string
	var secureBootEnforcement string
	var machineDeploymentSecureBoot string
	flag.StringVar(&caBundleFile, "ca-bundle", "", "File containing the PEM-encoded CA bundle for all userclusters")
	flag.StringVar(&projectID, "project-id", "", "Project ID in which cluster the webhook is running in")
	flag.StringVar(&clusterName, "cluster-name", "", "Cluster name in which the webhook is running in")
	flag.StringVar(&kubeVirtInfraNamespace, "kubevirt-infra-namespace", "", "KubeVirt infra-cluster namespace that holds the cluster's namespaced VirtualMachineInstancetypes")
	flag.StringVar(&secureBootEnforcement, "kubevirt-secure-boot-enforcement", "", "Secure Boot enforcement mode of the KubeVirt datacenter (Audit or Enforce, empty for none)")
	flag.StringVar(&machineDeploymentSecureBoot, "kubevirt-machine-deployment-secure-boot", "", "Secure Boot setting of the KubeVirt cluster for all MachineDeployments (Enabled, empty for none)")
	flag.Parse()

	caBundle, err := certificates.NewCABundleFromFile(caBundleFile)
	if err != nil {
		return c, fmt.Errorf("invalid CA bundle file (%q): %w", caBundleFile, err)
	}
	c.caBundle = caBundle
	c.projectID = projectID
	c.clusterName = clusterName
	c.kubeVirtInfraNamespace = kubeVirtInfraNamespace

	switch kubermaticv1.KubeVirtSecureBootEnforcement(secureBootEnforcement) {
	case "", kubermaticv1.KubeVirtSecureBootEnforcementAudit, kubermaticv1.KubeVirtSecureBootEnforcementEnforce:
	default:
		return c, fmt.Errorf("invalid -kubevirt-secure-boot-enforcement %q", secureBootEnforcement)
	}
	switch kubermaticv1.KubeVirtMachineDeploymentSecureBoot(machineDeploymentSecureBoot) {
	case "", kubermaticv1.KubeVirtMachineDeploymentSecureBootEnabled:
	default:
		return c, fmt.Errorf("invalid -kubevirt-machine-deployment-secure-boot %q", machineDeploymentSecureBoot)
	}
	c.secureBootPolicy = secureboot.Policy{
		Enforcement:    kubermaticv1.KubeVirtSecureBootEnforcement(secureBootEnforcement),
		ClusterSetting: kubermaticv1.KubeVirtMachineDeploymentSecureBoot(machineDeploymentSecureBoot),
	}

	if err := c.userWebhook.Validate(); err != nil {
		return c, fmt.Errorf("invalid user cluster webhook configuration: %w", err)
	}

	if err := c.seedWebhook.Validate(); err != nil {
		return c, fmt.Errorf("invalid seed webhook configuration: %w", err)
	}

	return c, nil
}
