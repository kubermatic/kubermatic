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

// Package testenv starts a real kube-apiserver and etcd with all KKP CRDs installed, for
// integration tests of controllers and webhooks.
//
// No other Kubernetes component runs, so nothing garbage collects owned objects or finishes
// the deletion of a namespace.
//
// The test creates its own manager from Environment.Config and Environment.Scheme. Tests that
// create more than one manager in a package should turn off the metrics server (BindAddress "0")
// and set SkipNameValidation in the controller options. The metrics port and the controller
// names are otherwise shared by the whole test binary.
package testenv

import (
	"sync"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/crd"
	"k8c.io/kubermatic/v2/pkg/test/testcleanup"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	"sigs.k8s.io/controller-runtime/pkg/webhook"
)

// Environment is a running control plane.
type Environment struct {
	// Config has cluster-admin permissions.
	Config *rest.Config
	// Client reads and writes directly, without a cache.
	Client ctrlruntimeclient.Client
	// Scheme belongs to this environment only. It knows the built-in Kubernetes types and
	// kubermatic.k8c.io/v1. Add other types before creating a manager.
	Scheme *runtime.Scheme
	// WebhookOptions holds the host, port and certificate directory for webhook.NewServer.
	// The configurations given to WithValidatingWebhooks point to this address.
	WebhookOptions webhook.Options
}

// Option changes how Start sets up the environment.
type Option func(*envtest.Environment)

// WithValidatingWebhooks installs the given configurations. The test must run the webhook
// server itself, see Environment.WebhookOptions.
//
// Start changes the configurations in place: the service reference becomes the URL of the local
// webhook server and the CA bundle is set. To install a configuration again after deleting it,
// clear its resourceVersion and create the same object.
func WithValidatingWebhooks(configs ...*admissionregistrationv1.ValidatingWebhookConfiguration) Option {
	return func(env *envtest.Environment) {
		env.WebhookInstallOptions.ValidatingWebhooks = append(env.WebhookInstallOptions.ValidatingWebhooks, configs...)
	}
}

// Start starts a control plane and stops it when the test ends, or when the process receives
// SIGINT or SIGTERM. Each call returns an independent environment, so a test can call it twice
// to get a master and a seed cluster.
func Start(t testing.TB, opts ...Option) *Environment {
	t.Helper()

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add Kubernetes types to scheme: %v", err)
	}
	if err := kubermaticv1.AddToScheme(scheme); err != nil {
		t.Fatalf("failed to add kubermaticv1 to scheme: %v", err)
	}

	env := &envtest.Environment{
		Scheme: scheme,
		// without this, USE_EXISTING_CLUSTER=true runs the test against the current kubeconfig
		UseExistingCluster: ptr.To(false),
	}

	groups, err := crd.Groups()
	if err != nil {
		t.Fatalf("failed to list CRD groups: %v", err)
	}
	for _, group := range groups {
		crds, err := crd.CRDsForGroup(group)
		if err != nil {
			t.Fatalf("failed to load CRDs for group %s: %v", group, err)
		}
		for i := range crds {
			env.CRDs = append(env.CRDs, &crds[i])
		}
	}

	for _, opt := range opts {
		opt(env)
	}

	cfg, err := startUntilTestEnds(t, env)
	if err != nil {
		t.Fatalf("failed to start test environment (KUBEBUILDER_ASSETS must point to the envtest binaries): %v", err)
	}

	client, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: scheme})
	if err != nil {
		t.Fatalf("failed to create client: %v", err)
	}

	return &Environment{
		Config: cfg,
		Client: client,
		Scheme: scheme,
		WebhookOptions: webhook.Options{
			Host:    env.WebhookInstallOptions.LocalServingHost,
			Port:    env.WebhookInstallOptions.LocalServingPort,
			CertDir: env.WebhookInstallOptions.LocalServingCertDir,
		},
	}
}

func startUntilTestEnds(t testing.TB, env *envtest.Environment) (*rest.Config, error) {
	var starting sync.Mutex
	starting.Lock()
	defer starting.Unlock()

	// registered before Start, because a failed Start can leave etcd or kube-apiserver running
	testcleanup.Register(t, func() error {
		starting.Lock()
		defer starting.Unlock()

		return env.Stop()
	})

	return env.Start()
}
