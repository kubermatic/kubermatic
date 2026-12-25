//go:build e2e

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
	"flag"
	"testing"

	"github.com/go-logr/zapr"
	"go.uber.org/zap"

	"k8c.io/kubermatic/v2/pkg/log"
	"k8c.io/kubermatic/v2/pkg/test/e2e/e2etest"
	"k8c.io/kubermatic/v2/pkg/test/e2e/jig"
	"k8c.io/kubermatic/v2/pkg/test/e2e/utils"

	ctrlruntimelog "sigs.k8s.io/controller-runtime/pkg/log"
)

var (
	credentials     jig.BYOCredentials
	logOptions      = utils.DefaultLogOptions
	existingCluster string
)

func init() {
	credentials.AddFlags(flag.CommandLine)
	jig.AddFlags(flag.CommandLine)
	logOptions.AddFlags(flag.CommandLine)
	flag.StringVar(&existingCluster, "existing-cluster", "", "name of an existing user cluster to test (it is not deleted; if not given, a new BYO cluster is created)")
}

func TestUserClusterRBAC(t *testing.T) {
	ctx := context.Background()
	rawLogger := log.NewFromOptions(logOptions)
	logger := rawLogger.Sugar()

	ctrlruntimelog.SetLogger(zapr.NewLogger(rawLogger.WithOptions(zap.AddCallerSkip(1))))

	seedClient, _, err := utils.GetClients()
	if err != nil {
		t.Fatalf("Failed to get client for seed cluster: %v", err)
	}

	var clusterJig *jig.ClusterJig

	if existingCluster != "" {
		clusterJig = jig.NewClusterJig(seedClient, logger).WithExistingCluster(existingCluster)
	} else {
		if err := credentials.Parse(); err != nil {
			t.Fatalf("Failed to get credentials: %v", err)
		}

		testJig := jig.NewBYOCluster(seedClient, logger, credentials)
		testJig.ClusterJig.WithTestName("rbac")
		clusterJig = testJig.ClusterJig

		projectGiven := testJig.ProjectJig.ProjectName() != ""

		if !projectGiven {
			// RunSeedRoles needs a second project to check that projects are isolated.
			// with the -project flag, this jig would return and delete the given project
			secondProject := jig.NewProjectJig(seedClient, logger)
			_, err := secondProject.Create(ctx, true)
			t.Cleanup(func() {
				if err := secondProject.Delete(ctx, false); err != nil {
					t.Errorf("Failed to delete second project: %v", err)
				}
			})
			if err != nil {
				t.Fatalf("Failed to create second project: %v", err)
			}
		}

		_, _, err := testJig.Setup(ctx, jig.WaitForNothing)
		if projectGiven {
			// the cleanup would delete the project from the -project flag, and with it all of its clusters
			testJig.ProjectJig = nil
		}
		// with defer, the cluster would be gone before the cleanup of Run
		t.Cleanup(func() { testJig.Cleanup(ctx, t, true) })
		if err != nil {
			t.Fatalf("Failed to set up test environment: %v", err)
		}
	}

	cluster, err := clusterJig.Cluster(ctx)
	if err != nil {
		t.Fatalf("Failed to get user cluster: %v", err)
	}

	userClusterClient, err := clusterJig.ClusterClient(ctx)
	if err != nil {
		t.Fatalf("Failed to create user cluster client: %v", err)
	}

	env := e2etest.Env{
		SeedClient:        seedClient,
		UserClusterClient: userClusterClient,
		Cluster:           cluster,
	}

	t.Run("user cluster roles", func(t *testing.T) { RunUserClusterRoles(ctx, t, env) })
	t.Run("seed roles", func(t *testing.T) { RunSeedRoles(ctx, t, env) })
	t.Run("restore", func(t *testing.T) { Run(ctx, t, env) })
}
