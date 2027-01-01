//go:build integration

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

package applicationinstallationcontroller

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/go-logr/zapr"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"

	appskubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/apps.kubermatic/v1"
	"k8c.io/kubermatic/sdk/v2/apis/equality"
	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/applications/fake"
	kubermaticlog "k8c.io/kubermatic/v2/pkg/log"
	"k8c.io/kubermatic/v2/pkg/test/diff"
	"k8c.io/kubermatic/v2/pkg/test/e2e/utils"
	"k8c.io/kubermatic/v2/pkg/test/generator"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/scheme"
	ctrl "sigs.k8s.io/controller-runtime"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	ctrlruntimeconfig "sigs.k8s.io/controller-runtime/pkg/config"
	"sigs.k8s.io/controller-runtime/pkg/envtest"
	ctrlruntimelog "sigs.k8s.io/controller-runtime/pkg/log"
	metricsserver "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

const (
	timeout  = time.Second * 10
	interval = time.Second * 1
)

func TestTolerationRetryOnClusterUpdate(t *testing.T) {
	ctx, client := startTestEnvWithCleanup(t, &fake.ApplicationInstallerRecorder{})
	createNode(t, ctx, client)

	// persist the exhausted counter before the definition makes installation possible
	app := genApplicationInstallation("cilium", &defaultApplicationNamespace, "cilium", "1.0.0", 0, 1, 0)
	app.Namespace = metav1.NamespaceSystem
	app.Labels = map[string]string{appskubermaticv1.ApplicationManagedByLabel: appskubermaticv1.ApplicationManagedByKKPValue}
	app.Spec.ValuesBlock = "operator: {replicas: 1}"
	require.NoError(t, client.Create(ctx, app))
	key := ctrlruntimeclient.ObjectKeyFromObject(app)
	original := app.DeepCopy()
	app.Status.Method = appskubermaticv1.HelmTemplateMethod
	app.Status.Failures = maxRetries + 1
	app.SetCondition(appskubermaticv1.Ready, corev1.ConditionFalse, "InstallationFailed", "failed")
	require.NoError(t, client.Status().Patch(ctx, app, ctrlruntimeclient.MergeFrom(original)))
	createApplicationDef(t, ctx, client, "cilium")

	require.True(t, utils.WaitFor(ctx, interval, timeout, func() bool {
		return client.Get(ctx, key, app) == nil && app.Status.Conditions[appskubermaticv1.Ready].Reason == installationFailedRetriesExceededReason
	}), "expected the controller to stop at the retry limit")

	cluster := &kubermaticv1.Cluster{}
	require.NoError(t, client.Get(ctx, types.NamespacedName{Name: "testcluster"}, cluster))
	cluster.Spec.ComponentsOverride.UserClusterWorkloads = &kubermaticv1.UserClusterWorkloadSettings{
		Tolerations: []corev1.Toleration{{Key: "pool", Operator: corev1.TolerationOpExists}},
	}
	require.NoError(t, client.Update(ctx, cluster))
	require.True(t, utils.WaitFor(ctx, interval, timeout, func() bool {
		return client.Get(ctx, key, app) == nil && app.Status.Conditions[appskubermaticv1.Ready].Status == corev1.ConditionTrue
	}), "expected the cluster update to restart installation")
	require.Zero(t, app.Status.Failures)
	require.Equal(t, original.Generation, app.Generation)
	require.Equal(t, original.Spec, app.Spec)
}

func TestController(t *testing.T) {
	applicationInstallerRecorder := fake.ApplicationInstallerRecorder{}
	ctx, client := startTestEnvWithCleanup(t, &applicationInstallerRecorder)

	tests := []struct {
		name     string
		testFunc func(t *testing.T)
	}{
		{
			name: "when app is created, it should install it and update application.Status with applicationVersion",
			testFunc: func(t *testing.T) {
				appDefName := "app-def-1"
				appInstallName := "app-1"

				_ = createNode(t, ctx, client)
				def := createApplicationDef(t, ctx, client, appDefName)
				app := createApplicationInstallation(t, ctx, client, appInstallName, appDefName, "1.0.0")

				if !utils.WaitFor(ctx, interval, timeout, func() bool {
					if err := client.Get(ctx, types.NamespacedName{Name: appInstallName, Namespace: applicationNamespaceName}, &app); err != nil {
						return false
					}
					return equality.Semantic.DeepEqual(&def.Spec.Versions[0], app.Status.ApplicationVersion)
				}) {
					t.Fatalf("app.Status.ApplicationVersion differs from expected: %s", diff.ObjectDiff(def.Spec.Versions[0], app.Status.ApplicationVersion))
				}

				expectApplicationInstalledWithVersion(t, ctx, &applicationInstallerRecorder, app.Name, def.Spec.Versions[0])
				expectStatusHasConditions(t, ctx, client, app.Name)
			},
		},
		{
			name: "when creating an application that references an ApplicationDefinton that does not exist then nothing should happen",
			testFunc: func(t *testing.T) {
				appDefName := "app-def-2"
				appInstallName := "app-2"

				_ = createNode(t, ctx, client)
				createApplicationDef(t, ctx, client, appDefName)
				app := createApplicationInstallation(t, ctx, client, appInstallName, "app-def-not-exist", "1.0.0")

				// Ensure application is not deleted.
				if utils.WaitFor(ctx, interval, timeout, func() bool {
					err := client.Get(ctx, types.NamespacedName{Name: appInstallName, Namespace: applicationNamespaceName}, &app)
					return err != nil && apierrors.IsNotFound(err)
				}) {
					t.Fatal("applicationInstallation should not have deen deleted")
				}

				if _, found := applicationInstallerRecorder.ApplyEvents.Load(appInstallName); found {
					t.Fatal("application should not have been uninstalled")
				}
			},
		},
		{
			name: "when creating an application that references an applicationVersion that does not exist then nothing should happen",
			testFunc: func(t *testing.T) {
				appDefName := "app-def-3"
				appInstallName := "app-3"

				_ = createNode(t, ctx, client)
				createApplicationDef(t, ctx, client, appDefName)
				app := createApplicationInstallation(t, ctx, client, appInstallName, appDefName, "1.0.0-not-exist")

				// Ensure application is not deleted.
				if utils.WaitFor(ctx, interval, timeout, func() bool {
					err := client.Get(ctx, types.NamespacedName{Name: appInstallName, Namespace: applicationNamespaceName}, &app)
					return err != nil && apierrors.IsNotFound(err)
				}) {
					t.Fatal("applicationInstallation should not have deen deleted")
				}

				if _, found := applicationInstallerRecorder.ApplyEvents.Load(appInstallName); found {
					t.Fatal("application should not have been uninstalled")
				}
			},
		},
		{
			name: "when an applicationDefinition is removed then it should remove the application using this ApplicationDefinition",
			testFunc: func(t *testing.T) {
				appDefName := "app-def-5"
				appInstallName := "app-5"

				_ = createNode(t, ctx, client)
				def := createApplicationDef(t, ctx, client, appDefName)
				createApplicationInstallation(t, ctx, client, appInstallName, appDefName, "1.0.0")
				expectApplicationInstalledWithVersion(t, ctx, &applicationInstallerRecorder, appInstallName, def.Spec.Versions[0])

				// Removing applicationDefinition.
				if err := client.Delete(ctx, def); err != nil {
					t.Fatal("failed to delete applicationDefinition")
				}

				// Checking application Installation CR is removed.
				if !utils.WaitFor(ctx, interval, timeout, func() bool {
					err := client.Get(ctx, types.NamespacedName{Name: appInstallName, Namespace: applicationNamespaceName}, &appskubermaticv1.ApplicationInstallation{})
					return err != nil && apierrors.IsNotFound(err)
				}) {
					t.Fatal("applicationInstallation CR should have been deleted but was not")
				}

				expectApplicationUninstalledWithVersion(t, ctx, &applicationInstallerRecorder, appInstallName, def.Spec.Versions[0])
			},
		},
		{
			name: "when an applicationVersion is removed it should remove the application using this appVersion",
			testFunc: func(t *testing.T) {
				appDefName := "app-def-4"
				appInstallName := "app-4"

				_ = createNode(t, ctx, client)
				def := createApplicationDef(t, ctx, client, appDefName)
				createApplicationInstallation(t, ctx, client, appInstallName, appDefName, "1.0.0")
				expectApplicationInstalledWithVersion(t, ctx, &applicationInstallerRecorder, appInstallName, def.Spec.Versions[0])

				previousVersion := def.Spec.Versions[0]

				// Removing applicationVersion from applicationDefinition.
				def.Spec.Versions = []appskubermaticv1.ApplicationVersion{
					{
						Version: "3.0.0",
						Template: appskubermaticv1.ApplicationTemplate{
							Source: appskubermaticv1.ApplicationSource{
								Helm: &appskubermaticv1.HelmSource{
									URL:          "http://helmrepo.local",
									ChartName:    "someChartName",
									ChartVersion: "12",
									Credentials:  nil,
								},
							},
						},
					}}
				if err := client.Update(ctx, def); err != nil {
					t.Fatalf("failed to update applicationDefinition: %s", err)
				}

				// Checking application Installation CR is removed.
				if !utils.WaitFor(ctx, interval, timeout, func() bool {
					err := client.Get(ctx, types.NamespacedName{Name: appInstallName, Namespace: applicationNamespaceName}, &appskubermaticv1.ApplicationInstallation{})
					return err != nil && apierrors.IsNotFound(err)
				}) {
					t.Fatal("applicationInstallation CR should have been deleted but was not")
				}

				expectApplicationUninstalledWithVersion(t, ctx, &applicationInstallerRecorder, appInstallName, previousVersion)
			},
		},
		{
			name: "when app is updated, it should update app and update application.Status with new applicationVersion",
			testFunc: func(t *testing.T) {
				appDefName := "app-def-6"
				appInstallName := "app-6"

				_ = createNode(t, ctx, client)
				def := createApplicationDef(t, ctx, client, appDefName)
				app := createApplicationInstallation(t, ctx, client, appInstallName, appDefName, "1.0.0")

				if !utils.WaitFor(ctx, interval, timeout, func() bool {
					if err := client.Get(ctx, types.NamespacedName{Name: appInstallName, Namespace: applicationNamespaceName}, &app); err != nil {
						return false
					}
					return equality.Semantic.DeepEqual(&def.Spec.Versions[0], app.Status.ApplicationVersion)
				}) {
					t.Fatalf("app.Status.ApplicationVersion differs from expected: %s", diff.ObjectDiff(def.Spec.Versions[0], app.Status.ApplicationVersion))
				}

				expectApplicationInstalledWithVersion(t, ctx, &applicationInstallerRecorder, app.Name, def.Spec.Versions[0])
				expectStatusHasConditions(t, ctx, client, app.Name)

				// Update application Installation.
				oldApp := app.DeepCopy()
				app.Spec.ApplicationRef.Version = "2.0.0"
				if err := client.Patch(ctx, &app, ctrlruntimeclient.MergeFrom(oldApp)); err != nil {
					t.Fatalf("failed to patch applicationInstallation: %s", err)
				}

				if !utils.WaitFor(ctx, interval, timeout, func() bool {
					if err := client.Get(ctx, types.NamespacedName{Name: appInstallName, Namespace: applicationNamespaceName}, &app); err != nil {
						return false
					}
					return equality.Semantic.DeepEqual(&def.Spec.Versions[1], app.Status.ApplicationVersion)
				}) {
					t.Fatalf("app.Status.ApplicationVersion differs from expected: %s", diff.ObjectDiff(def.Spec.Versions[1], app.Status.ApplicationVersion))
				}

				expectApplicationInstalledWithVersion(t, ctx, &applicationInstallerRecorder, app.Name, def.Spec.Versions[1])
				expectStatusHasConditions(t, ctx, client, app.Name)
			},
		},
		{
			name: "when no node object is available no application event should be stored and therefore no helm release should be installed",
			testFunc: func(t *testing.T) {
				appDefName := "app-def-7"
				appInstallName := "app-7"

				_ = createApplicationDef(t, ctx, client, appDefName)
				_ = createApplicationInstallation(t, ctx, client, appInstallName, appDefName, "1.0.0")

				reason, found := applicationInstallerRecorder.DownloadEvents.Load(appInstallName)
				if found {
					t.Fatalf("found app download events but didn't expect one. %v", reason)
				}

				reason, found = applicationInstallerRecorder.ApplyEvents.Load(appInstallName)
				if found {
					t.Fatalf("found app apply events but didn't expect one. %v", reason)
				}
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, tt.testFunc)
	}
}

// The user-cluster-controller-manager installs the ApplicationInstallation CRD itself,
// so on a new user cluster this controller is added and started before the CRD exists.
func TestStartOnUserClusterWithoutCRDs(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())

	seedEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{"../../../crd/k8c.io"},
		ErrorIfCRDPathMissing: true,
	}
	seedCfg, err := seedEnv.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, seedEnv.Stop()) })

	userEnv := &envtest.Environment{}
	userCfg, err := userEnv.Start()
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, userEnv.Stop()) })

	require.NoError(t, kubermaticv1.AddToScheme(scheme.Scheme))
	options := ctrl.Options{
		// controller-runtime remembers names across test managers in the same process
		Controller: ctrlruntimeconfig.Controller{SkipNameValidation: new(true)},
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Scheme:     scheme.Scheme,
	}
	seedMgr, err := ctrl.NewManager(seedCfg, options)
	require.NoError(t, err)
	userMgr, err := ctrl.NewManager(userCfg, options)
	require.NoError(t, err)
	require.NoError(t, userMgr.Add(seedMgr))

	seedClient, err := ctrlruntimeclient.New(seedCfg, ctrlruntimeclient.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)
	userClient, err := ctrlruntimeclient.New(userCfg, ctrlruntimeclient.Options{Scheme: scheme.Scheme})
	require.NoError(t, err)

	cluster := generator.GenCluster("testcluster", "testcluster", "projectName", time.Date(2013, 02, 03, 19, 54, 0, 0, time.UTC))
	require.NoError(t, seedClient.Create(ctx, cluster))

	installer := &fake.ApplicationInstallerRecorder{}
	isClusterPausedFunc := func(ctx context.Context) (bool, error) { return false, nil }
	log := kubermaticlog.New(true, kubermaticlog.FormatJSON).Sugar()
	require.NoError(t, Add(ctx, log, seedMgr, userMgr, isClusterPausedFunc, applicationNamespaceName, cluster.Name, "", installer))

	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := userMgr.Start(ctx); err != nil {
			t.Errorf("failed to start manager: %s", err)
		}
	}()
	t.Cleanup(func() {
		cancel()
		<-done
	})

	require.NoError(t, userClient.Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: applicationNamespaceName}}))
	createNode(t, ctx, userClient)
	createApplicationDef(t, ctx, seedClient, "app-def-1")

	_, err = envtest.InstallCRDs(userCfg, envtest.CRDInstallOptions{
		Paths:              []string{"../../../crd/k8c.io/apps.kubermatic.k8c.io_applicationinstallations.yaml"},
		ErrorIfPathMissing: true,
	})
	require.NoError(t, err)
	createApplicationInstallation(t, ctx, userClient, "app-1", "app-def-1", "1.0.0")

	// the controller retries its watch every 10 seconds until the CRD is served
	require.True(t, utils.WaitFor(ctx, interval, 3*timeout, func() bool {
		_, found := installer.ApplyEvents.Load("app-1")
		return found
	}), "expected the application to be installed once the CRD exists")
}

func expectApplicationInstalledWithVersion(t *testing.T, ctx context.Context, applicationInstallerRecorder *fake.ApplicationInstallerRecorder, appName string, expectedVersion appskubermaticv1.ApplicationVersion) {
	var errReason string
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		if _, found := applicationInstallerRecorder.DownloadEvents.Load(appName); !found {
			errReason = "Application " + appName + "'s sources have not been download"
			return false
		}

		result, found := applicationInstallerRecorder.ApplyEvents.Load(appName)
		if !found {
			errReason = "Application " + appName + " has not been installed"
			return false
		}

		currentVersion := *result.(appskubermaticv1.ApplicationInstallation).Status.ApplicationVersion
		if !equality.Semantic.DeepEqual(expectedVersion, currentVersion) {
			errReason = "app.Status.ApplicationVersion differs from the one that has been installed: " + diff.ObjectDiff(expectedVersion, currentVersion)
			return false
		}
		return true
	}) {
		t.Fatal(errReason)
	}
}

func expectApplicationUninstalledWithVersion(t *testing.T, ctx context.Context, applicationInstallerRecorder *fake.ApplicationInstallerRecorder, appName string, expectedVersion appskubermaticv1.ApplicationVersion) {
	var errReason string
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		result, found := applicationInstallerRecorder.DeleteEvents.Load(appName)
		if !found {
			errReason = "Application " + appName + " has not been uninstalled"
			return false
		}

		currentVersion := *result.(appskubermaticv1.ApplicationInstallation).Status.ApplicationVersion
		if !equality.Semantic.DeepEqual(expectedVersion, currentVersion) {
			errReason = "version selected for the deletion differ from expected " + diff.ObjectDiff(expectedVersion, currentVersion)
			return false
		}
		return true
	}) {
		t.Fatal(errReason)
	}
}

func expectStatusHasConditions(t *testing.T, ctx context.Context, client ctrlruntimeclient.Client, appName string) {
	app := &appskubermaticv1.ApplicationInstallation{}
	var errReason string
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		if err := client.Get(ctx, types.NamespacedName{Name: appName, Namespace: applicationNamespaceName}, app); err != nil {
			errReason = err.Error()
			return false
		}
		if cond, found := app.Status.Conditions[appskubermaticv1.ManifestsRetrieved]; !found || cond.Status != corev1.ConditionTrue {
			errReason = fmt.Sprintf("condition %s is not True", appskubermaticv1.ManifestsRetrieved)
			return false
		}
		if cond, found := app.Status.Conditions[appskubermaticv1.Ready]; !found || cond.Status != corev1.ConditionTrue {
			errReason = fmt.Sprintf("condition %s is not True", appskubermaticv1.Ready)
			return false
		}
		return true
	}) {
		t.Fatal(errReason)
	}
}

func createApplicationDef(t *testing.T, ctx context.Context, client ctrlruntimeclient.Client, appDefName string) *appskubermaticv1.ApplicationDefinition {
	if err := client.Create(ctx, genApplicationDefinition(appDefName, nil)); err != nil {
		t.Fatalf("failed to create applicationDefinition: %s", err)
	}

	def := &appskubermaticv1.ApplicationDefinition{}
	if !utils.WaitFor(ctx, interval, timeout, func() bool {
		return client.Get(ctx, types.NamespacedName{Name: appDefName}, def) == nil
	}) {
		t.Fatal("failed to get applicationDefinition")
	}
	return def
}

func createApplicationInstallation(t *testing.T, ctx context.Context, client ctrlruntimeclient.Client, appInstallName string, appDefName string, version string) appskubermaticv1.ApplicationInstallation {
	// Create applicationInstallation.
	if err := client.Create(ctx, genApplicationInstallation(appInstallName, &defaultApplicationNamespace, appDefName, version, 0, 1, 0)); err != nil {
		t.Fatalf("failed to create applicationInstallation: %s", err)
	}

	// Wait for application to be created.
	app := appskubermaticv1.ApplicationInstallation{}
	if !utils.WaitFor(ctx, interval, 3*time.Second, func() bool {
		return client.Get(ctx, types.NamespacedName{Name: appInstallName, Namespace: applicationNamespaceName}, &app) == nil
	}) {
		t.Fatal("failed to get applicationInstallation")
	}
	return app
}

func createNode(t *testing.T, ctx context.Context, client ctrlruntimeclient.Client) corev1.Node {
	// Create node.
	if err := client.Create(ctx, genNode("application-test-node")); err != nil {
		t.Fatalf("failed to create node: %s", err)
	}

	// Wait for node to be created.
	node := corev1.Node{}
	if !utils.WaitFor(ctx, interval, 3*time.Second, func() bool {
		return client.Get(ctx, types.NamespacedName{Name: "application-test-node"}, &node) == nil
	}) {
		t.Fatal("failed to get node")
	}

	t.Cleanup(func() {
		if err := client.Delete(ctx, &node); err != nil {
			t.Fatalf("failed to cleanup test node: %v", err)
		}
	})

	return node
}

func startTestEnvWithCleanup(t *testing.T, applicationInstaller *fake.ApplicationInstallerRecorder) (context.Context, ctrlruntimeclient.Client) {
	ctx, cancel := context.WithCancel(context.Background())

	rawLog := kubermaticlog.New(true, kubermaticlog.FormatJSON)
	kubermaticlog.Logger = rawLog.Sugar()

	// set the logger used by sigs.k8s.io/controller-runtime
	ctrlruntimelog.SetLogger(zapr.NewLogger(rawLog.WithOptions(zap.AddCallerSkip(1))))

	// Bootstrapping test environment.
	testEnv := &envtest.Environment{
		CRDDirectoryPaths:     []string{"../../../crd/k8c.io"},
		ErrorIfCRDPathMissing: true,
	}

	cfg, err := testEnv.Start()
	if err != nil {
		t.Fatalf("failed to start envTest: %s", err)
	}

	if err := kubermaticv1.AddToScheme(scheme.Scheme); err != nil {
		t.Fatalf("failed to add kubermaticv1 scheme: %s", err)
	}

	mgr, err := ctrl.NewManager(cfg, ctrl.Options{
		// controller-runtime remembers names across test managers in the same process
		Controller: ctrlruntimeconfig.Controller{SkipNameValidation: new(true)},
		Metrics:    metricsserver.Options{BindAddress: "0"},
		Scheme:     scheme.Scheme,
	})
	if err != nil {
		t.Fatalf("failed to create manager: %s", err)
	}

	client, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{Scheme: scheme.Scheme})
	if err != nil {
		t.Fatalf("failed to create client: %s", err)
	}

	ns := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name: applicationNamespaceName,
		},
	}
	if err := client.Create(ctx, ns); err != nil {
		t.Fatalf("failed to create namespace")
	}

	cluster := generator.GenCluster("testcluster", "testcluster", "projectName", time.Date(2013, 02, 03, 19, 54, 0, 0, time.UTC))
	if err := client.Create(ctx, cluster); err != nil {
		t.Fatalf("failed to create cluster: %s", err)
	}

	isClusterPausedFunc := func(ctx context.Context) (bool, error) { return false, nil }

	if err := Add(ctx, kubermaticlog.Logger, mgr, mgr, isClusterPausedFunc, ns.Name, cluster.Name, "", applicationInstaller); err != nil {
		t.Fatalf("failed to add controller to manager: %s", err)
	}

	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := mgr.Start(ctx); err != nil {
			t.Errorf("failed to start manager: %s", err)
			return
		}
	}()

	t.Cleanup(func() {
		// Delete ns if it exists.
		err = client.Delete(ctx, ns)
		if err != nil && !apierrors.IsNotFound(err) {
			t.Errorf("failed to delete namespace: %s", err)
		}

		// Clean up and stop controller.
		cancel()
		<-done

		// Tearing down the test environment.
		if err := testEnv.Stop(); err != nil {
			t.Fatalf("failed to stop testEnv: %s", err)
		}
	})

	return ctx, client
}
