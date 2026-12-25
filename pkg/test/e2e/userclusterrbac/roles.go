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

package userclusterrbac

import (
	"context"
	"errors"
	"fmt"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/test/e2e/e2etest"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/clientcmd"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// the roles of a KKP project. This file does not use the constants and the rules
// of the KKP controllers, because a wrong rule would then also change the test.
const (
	owners          = "owners"
	editors         = "editors"
	viewersRole     = "viewers"
	projectManagers = "projectmanagers"
)

var (
	allRoles = []string{owners, editors, viewersRole, projectManagers}

	canRead  = []string{owners, editors, viewersRole}
	canWrite = []string{owners, editors}
	nobody   []string
)

// userClusterAccess is what the roles can do inside a user cluster.
var userClusterAccess = []access{
	{verbs: "get list", resource: "pods", allowed: canRead},
	{verbs: "get", resource: "pods/log", allowed: canRead},
	{verbs: "get list", resource: "nodes", allowed: canRead},
	{verbs: "get list", resource: "deployments.apps", allowed: canRead},
	{verbs: "get list", resource: "machinedeployments.cluster.k8s.io", allowed: canRead},
	{verbs: "get list", resource: "applicationinstallations.apps.kubermatic.k8c.io", allowed: canRead},

	{verbs: "get list watch", resource: "secrets", allowed: canWrite},
	{verbs: "get create", resource: "pods/exec", allowed: canWrite},
	{verbs: "create delete", resource: "namespaces", allowed: canWrite},
	{verbs: "create update patch delete", resource: "deployments.apps", allowed: canWrite},
	{verbs: "create update patch delete", resource: "machinedeployments.cluster.k8s.io", allowed: canWrite},
	{verbs: "create update patch delete", resource: "applicationinstallations.apps.kubermatic.k8c.io", allowed: canWrite},
}

var createClusters = access{verbs: "create", resource: "clusters.kubermatic.k8c.io", allowed: canWrite}

// seedAccess is what the roles of a project can do on the seed with one of the
// clusters of the project. A typo in a resource that nobody can use would go
// unnoticed, so such a row needs another row that proves the name. For secrets,
// that row is in userClusterAccess.
func seedAccess(cluster, namespace string) []access {
	return []access{
		{verbs: "get", resource: "clusters.kubermatic.k8c.io", name: cluster, allowed: canRead},
		{verbs: "update patch delete", resource: "clusters.kubermatic.k8c.io", name: cluster, allowed: canWrite},

		{verbs: "get list", resource: "addons.kubermatic.k8c.io", namespace: namespace, allowed: canRead},
		{verbs: "create update patch delete", resource: "addons.kubermatic.k8c.io", namespace: namespace, allowed: canWrite},
		{verbs: "get list", resource: "constraints.kubermatic.k8c.io", namespace: namespace, allowed: canRead},
		{verbs: "create update patch delete", resource: "constraints.kubermatic.k8c.io", namespace: namespace, allowed: canWrite},
		{verbs: "get list", resource: "etcdbackupconfigs.kubermatic.k8c.io", namespace: namespace, allowed: canRead},
		{verbs: "create update patch delete", resource: "etcdbackupconfigs.kubermatic.k8c.io", namespace: namespace, allowed: canWrite},
		{verbs: "get list", resource: "etcdrestores.kubermatic.k8c.io", namespace: namespace, allowed: canRead},
		{verbs: "create update patch delete", resource: "etcdrestores.kubermatic.k8c.io", namespace: namespace, allowed: canWrite},

		{verbs: "get list watch", resource: "secrets", namespace: namespace, allowed: nobody},
	}
}

// RunUserClusterRoles checks what the roles of a project can do inside the user
// cluster. It changes nothing and needs no worker nodes. It fails if somebody
// gave the group of a role, or system:authenticated, more access than KKP does.
func RunUserClusterRoles(ctx context.Context, t e2etest.T, env e2etest.Env) {
	e2etest.Step(t, "check the permissions of each role in the user cluster", func() error {
		// inside a user cluster, the group has the name of the role
		return checkAccess(ctx, env.UserClusterClient, func(role string) string { return role }, userClusterAccess)
	})

	e2etest.Step(t, "send requests with the viewer kubeconfig", func() error {
		viewer, err := viewerClient(ctx, env)
		if err != nil {
			return err
		}

		return errors.Join(
			expectAllowed("list pods", viewer.List(ctx, &corev1.PodList{}, ctrlruntimeclient.Limit(1))),
			// this Secret does not exist, so the test never reads a real one
			expectForbidden("get secrets", viewer.Get(ctx, types.NamespacedName{Namespace: metav1.NamespaceDefault, Name: "e2e-viewer"}, &corev1.Secret{})),
			expectForbidden("create configmaps", viewer.Create(ctx, &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Namespace: metav1.NamespaceDefault, GenerateName: "e2e-viewer-"},
			}, ctrlruntimeclient.DryRunAll)),
		)
	})
}

// RunSeedRoles checks what the roles of the project can do with the cluster on
// the seed, and that the roles of another project have no access to it. The
// second check needs a second project on the seed. It changes nothing.
func RunSeedRoles(ctx context.Context, t e2etest.T, env e2etest.Env) {
	project := env.Cluster.Labels[kubermaticv1.ProjectIDLabelKey]
	namespace := env.Cluster.Status.NamespaceName

	e2etest.Step(t, "find the project and the namespace of the cluster", func() error {
		if project == "" || namespace == "" {
			return fmt.Errorf("cluster %s has the project %q and the namespace %q, expected both to be set", env.Cluster.Name, project, namespace)
		}

		return nil
	})

	e2etest.Step(t, "check the permissions of each role on the seed", func() error {
		return checkAccess(ctx, env.SeedClient, groupsOf(project), append(seedAccess(env.Cluster.Name, namespace),
			createClusters,
			access{verbs: "list watch", resource: "clusters.kubermatic.k8c.io", allowed: nobody},
		))
	})

	var other string

	e2etest.Step(t, "find another project", func() (err error) {
		other, err = otherProject(ctx, env.SeedClient, project)
		return err
	})

	if other == "" {
		t.Logf("Skipped: the access of another project was not checked, because the seed has no other active project")
		return
	}

	e2etest.Step(t, fmt.Sprintf("check that the roles of project %s have no access to the cluster", other), func() error {
		// if KKP does not know the groups of the other project, a denied request proves nothing
		if err := checkAccess(ctx, env.SeedClient, groupsOf(other), []access{createClusters}); err != nil {
			return err
		}

		denied := seedAccess(env.Cluster.Name, namespace)
		for i := range denied {
			denied[i].allowed = nobody
		}

		return checkAccess(ctx, env.SeedClient, groupsOf(other), denied)
	})
}

// groupsOf returns a function for the group names of a project. Outside of user
// clusters, they contain the ID of the project.
func groupsOf(project string) func(role string) string {
	return func(role string) string { return role + "-" + project }
}

// otherProject returns the ID of another active project on the seed, or an empty
// string if there is none.
func otherProject(ctx context.Context, client ctrlruntimeclient.Client, project string) (string, error) {
	projects := &kubermaticv1.ProjectList{}
	if err := client.List(ctx, projects); err != nil {
		return "", fmt.Errorf("failed to list projects: %w", err)
	}

	for _, p := range projects.Items {
		if p.Name != project && p.DeletionTimestamp == nil && p.Status.Phase == kubermaticv1.ProjectActive {
			return p.Name, nil
		}
	}

	return "", nil
}

func viewerClient(ctx context.Context, env e2etest.Env) (ctrlruntimeclient.Client, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: env.Cluster.Status.NamespaceName, Name: resources.ViewerKubeconfigSecretName}
	if err := env.SeedClient.Get(ctx, key, secret); err != nil {
		return nil, fmt.Errorf("failed to get the viewer kubeconfig: %w", err)
	}

	config, err := clientcmd.RESTConfigFromKubeConfig(secret.Data[resources.KubeconfigSecretKey])
	if err != nil {
		return nil, fmt.Errorf("failed to load the viewer kubeconfig: %w", err)
	}

	client, err := ctrlruntimeclient.New(config, ctrlruntimeclient.Options{})
	if err != nil {
		return nil, fmt.Errorf("failed to create a client for viewers: %w", err)
	}

	return client, nil
}

func expectAllowed(request string, err error) error {
	if err != nil {
		return fmt.Errorf("%s: %s: expected allowed, actual error: %w", viewersRole, request, err)
	}

	return nil
}

func expectForbidden(request string, err error) error {
	switch {
	case apierrors.IsForbidden(err):
		return nil
	case err == nil:
		return fmt.Errorf("%s: %s: expected forbidden, actual allowed", viewersRole, request)
	default:
		return fmt.Errorf("%s: %s: expected forbidden, actual error: %w", viewersRole, request, err)
	}
}
