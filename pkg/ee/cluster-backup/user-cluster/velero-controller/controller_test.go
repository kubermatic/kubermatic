//go:build ee

/*
                  Kubermatic Enterprise Read-Only License
                         Version 1.0 ("KERO-1.0”)
                     Copyright © 2026 Kubermatic GmbH

   1.	You may only view, read and display for studying purposes the source
      code of the software licensed under this license, and, to the extent
      explicitly provided under this license, the binary code.
   2.	Any use of the software which exceeds the foregoing right, including,
      without limitation, its execution, compilation, copying, modification
      and distribution, is expressly prohibited.
   3.	THE SOFTWARE IS PROVIDED “AS IS”, WITHOUT WARRANTY OF ANY KIND,
      EXPRESS OR IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF
      MERCHANTABILITY, FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT.
      IN NO EVENT SHALL THE AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY
      CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER IN AN ACTION OF CONTRACT,
      TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN CONNECTION WITH THE
      SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

   END OF TERMS AND CONDITIONS
*/

package velerocontroller

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	velerov1 "github.com/vmware-tanzu/velero/pkg/apis/velero/v1"

	appskubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/apps.kubermatic/v1"
	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	userclusterresources "k8c.io/kubermatic/v2/pkg/ee/cluster-backup/user-cluster/velero-controller/resources"
	kubermaticlog "k8c.io/kubermatic/v2/pkg/log"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/test/fake"
	"k8c.io/kubermatic/v2/pkg/version/kubermatic"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/events"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	testClusterName = "test-cluster"
	testProject     = "test-project"
	oldImage        = "velero:old"
	oldCredentials  = "old-credentials"
	oldBucket       = "old-bucket"
	newBucket       = "new-bucket"
	crdName         = "backups.velero.io"
)

func genCluster(location string) *kubermaticv1.Cluster {
	cluster := &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{
			Name:   testClusterName,
			Labels: map[string]string{kubermaticv1.ProjectIDLabelKey: testProject},
		},
	}
	if location != "" {
		cluster.Spec.BackupConfig = &kubermaticv1.BackupConfig{
			BackupStorageLocation: &corev1.LocalObjectReference{Name: location},
		}
	}
	return cluster
}

func genCBSL(name, project string) *kubermaticv1.ClusterBackupStorageLocation {
	return &kubermaticv1.ClusterBackupStorageLocation{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: resources.KubermaticNamespace,
			Labels:    map[string]string{kubermaticv1.ProjectIDLabelKey: project},
		},
		Spec: velerov1.BackupStorageLocationSpec{
			StorageType: velerov1.StorageType{
				ObjectStorage: &velerov1.ObjectStorageLocation{Bucket: newBucket},
			},
			Credential: &corev1.SecretKeySelector{
				LocalObjectReference: corev1.LocalObjectReference{Name: name + "-secret"},
			},
		},
	}
}

func genCredentials(location string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: location + "-secret", Namespace: resources.KubermaticNamespace},
		Data: map[string][]byte{
			"accessKeyId":     []byte("new-id"),
			"secretAccessKey": []byte("new-key"),
		},
	}
}

func genInstalledVelero() []ctrlruntimeclient.Object {
	managed := map[string]string{appskubermaticv1.ApplicationManagedByLabel: ControllerName}
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: resources.ClusterBackupNamespaceName, Labels: managed}
	}
	podTemplate := corev1.PodTemplateSpec{
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "velero", Image: oldImage}}},
	}

	return []ctrlruntimeclient.Object{
		&corev1.Secret{
			ObjectMeta: meta(userclusterresources.CloudCredentialsSecretName),
			Data:       map[string][]byte{"cloud": []byte(oldCredentials)},
		},
		&appsv1.Deployment{
			ObjectMeta: meta(userclusterresources.DeploymentName),
			Spec:       appsv1.DeploymentSpec{Template: podTemplate},
		},
		&appsv1.DaemonSet{
			ObjectMeta: meta(userclusterresources.DaemonSetName),
			Spec:       appsv1.DaemonSetSpec{Template: podTemplate},
		},
		&velerov1.BackupStorageLocation{
			ObjectMeta: meta(userclusterresources.DefaultBSLName),
			Spec: velerov1.BackupStorageLocationSpec{
				StorageType: velerov1.StorageType{
					ObjectStorage: &velerov1.ObjectStorageLocation{Bucket: oldBucket},
				},
			},
		},
		&apiextensionsv1.CustomResourceDefinition{
			ObjectMeta: metav1.ObjectMeta{
				Name: crdName,
				Labels: map[string]string{
					appskubermaticv1.ApplicationManagedByLabel: ControllerName,
					clusterBackupComponentLabelKey:             clusterBackupComponentLabelValue,
				},
			},
		},
	}
}

type veleroState struct {
	// workloads is "none", "old" or "new" and covers the Deployment, the node agent and the CRDs.
	workloads string
	// source is "none", "old" or "new" and covers the credentials and the BackupStorageLocation.
	source string
}

func getVeleroState(t *testing.T, client ctrlruntimeclient.Client) veleroState {
	t.Helper()

	get := func(name string, obj ctrlruntimeclient.Object, isOld func() bool) string {
		key := types.NamespacedName{Name: name, Namespace: resources.ClusterBackupNamespaceName}
		if _, ok := obj.(*apiextensionsv1.CustomResourceDefinition); ok {
			key.Namespace = ""
		}
		if err := client.Get(t.Context(), key, obj); err != nil {
			if apierrors.IsNotFound(err) {
				return "none"
			}
			t.Fatalf("Failed to get %T: %v", obj, err)
		}
		if isOld() {
			return "old"
		}
		return "new"
	}

	deployment := &appsv1.Deployment{}
	deploymentState := get(userclusterresources.DeploymentName, deployment, func() bool {
		return deployment.Spec.Template.Spec.Containers[0].Image == oldImage
	})
	daemonSet := &appsv1.DaemonSet{}
	daemonSetState := get(userclusterresources.DaemonSetName, daemonSet, func() bool {
		return daemonSet.Spec.Template.Spec.Containers[0].Image == oldImage
	})
	crd := &apiextensionsv1.CustomResourceDefinition{}
	crdState := get(crdName, crd, func() bool { return len(crd.Spec.Versions) == 0 })
	if deploymentState != daemonSetState || deploymentState != crdState {
		t.Fatalf("Velero is only partially updated: Deployment is %s, DaemonSet is %s, CRD is %s.", deploymentState, daemonSetState, crdState)
	}

	secret := &corev1.Secret{}
	secretState := get(userclusterresources.CloudCredentialsSecretName, secret, func() bool {
		return string(secret.Data["cloud"]) == oldCredentials
	})
	bsl := &velerov1.BackupStorageLocation{}
	bslState := get(userclusterresources.DefaultBSLName, bsl, func() bool {
		return bsl.Spec.ObjectStorage.Bucket == oldBucket
	})
	if secretState != bslState {
		t.Fatalf("Credentials are %s, but BackupStorageLocation is %s.", secretState, bslState)
	}

	return veleroState{workloads: deploymentState, source: secretState}
}

// newTestReconciler returns a reconciler whose cached seed client fails the test when it is used to read
// a CBSL or Secret, because the real cache can block forever for them.
func newTestReconciler(t *testing.T, seedObjects, userObjects []ctrlruntimeclient.Object, forbidCBSL bool) *reconciler {
	t.Helper()

	scheme := fake.NewScheme()
	for _, add := range []func() error{
		func() error { return velerov1.AddToScheme(scheme) },
		func() error { return apiextensionsv1.AddToScheme(scheme) },
	} {
		if err := add(); err != nil {
			t.Fatalf("Failed to build scheme: %v", err)
		}
	}

	seedClient := fake.NewClientBuilder().WithObjects(seedObjects...).Build()

	cachedClient := interceptor.NewClient(seedClient, interceptor.Funcs{
		Get: func(ctx context.Context, client ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
			switch obj.(type) {
			case *kubermaticv1.ClusterBackupStorageLocation, *corev1.Secret:
				return fmt.Errorf("%T must not be read from the cache", obj)
			}
			return client.Get(ctx, key, obj, opts...)
		},
	})

	apiReader := interceptor.NewClient(seedClient, interceptor.Funcs{
		Get: func(ctx context.Context, client ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
			if _, ok := obj.(*kubermaticv1.ClusterBackupStorageLocation); ok && forbidCBSL {
				return apierrors.NewForbidden(kubermaticv1.Resource("clusterbackupstoragelocations"), key.Name, nil)
			}
			return client.Get(ctx, key, obj, opts...)
		},
	})

	return &reconciler{
		seedClient:    cachedClient,
		seedAPIReader: apiReader,
		userClient:    fake.NewClientBuilder().WithScheme(scheme).WithObjects(userObjects...).Build(),
		recorder:      &events.FakeRecorder{},
		log:           kubermaticlog.Logger,
		versions:      kubermatic.GetFakeVersions(),
	}
}

func reconcileCluster(t *testing.T, r *reconciler) (*kubermaticv1.Cluster, error) {
	t.Helper()

	key := types.NamespacedName{Name: testClusterName}
	_, reconcileErr := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: key})

	cluster := &kubermaticv1.Cluster{}
	if err := r.seedClient.Get(t.Context(), key, cluster); err != nil {
		t.Fatalf("Failed to get Cluster: %v", err)
	}

	return cluster, reconcileErr
}

func checkCondition(t *testing.T, cluster *kubermaticv1.Cluster, reconcileErr error, expectedMessage string) {
	t.Helper()

	condition := cluster.Status.Conditions[kubermaticv1.ClusterConditionClusterBackupControllerReconcilingSuccess]

	if expectedMessage == "" {
		if reconcileErr != nil {
			t.Errorf("Expected no error, got: %v", reconcileErr)
		}
		if condition.Status != corev1.ConditionTrue || condition.Message != "" {
			t.Errorf("Expected condition to be True without a message, got %+v.", condition)
		}
		return
	}

	// the error is what makes the controller try again
	if reconcileErr == nil {
		t.Error("Expected an error, got none.")
	}
	if condition.Status != corev1.ConditionFalse || !strings.Contains(condition.Message, expectedMessage) {
		t.Errorf("Expected condition to be False and to contain %q, got %+v.", expectedMessage, condition)
	}
}

func TestReconcile(t *testing.T) {
	noCredential := genCBSL("loc", testProject)
	noCredential.Spec.Credential = nil

	missingKey := genCredentials("loc")
	delete(missingKey.Data, "secretAccessKey")

	emptyKey := genCredentials("loc")
	emptyKey.Data["accessKeyId"] = []byte{}

	paused := genCluster("loc")
	paused.Spec.Pause = true

	disabled := genCluster("")
	disabled.Labels[componentsInstalledLabel] = "yes"

	// the label alone does not prove that Velero was ever installed
	labelled := genCluster("loc")
	labelled.Labels[componentsInstalledLabel] = "yes"

	foreignSecret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
		Name:      userclusterresources.CloudCredentialsSecretName,
		Namespace: resources.ClusterBackupNamespaceName,
	}}

	untouched := veleroState{workloads: "old", source: "old"}
	onlyUpdated := veleroState{workloads: "new", source: "old"}
	allNew := veleroState{workloads: "new", source: "new"}
	nothing := veleroState{workloads: "none", source: "none"}

	testcases := []struct {
		name            string
		seedObjects     []ctrlruntimeclient.Object
		userObjects     []ctrlruntimeclient.Object
		forbidCBSL      bool
		expected        veleroState
		expectedMessage string
	}{
		{
			name:        "first installation",
			seedObjects: []ctrlruntimeclient.Object{genCluster("loc"), genCBSL("loc", testProject), genCredentials("loc")},
			expected:    allNew,
		},
		{
			name:        "update with a valid location",
			seedObjects: []ctrlruntimeclient.Object{genCluster("loc"), genCBSL("loc", testProject), genCredentials("loc")},
			userObjects: genInstalledVelero(),
			expected:    allNew,
		},
		{
			name:            "update with a missing location",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc")},
			userObjects:     genInstalledVelero(),
			expected:        onlyUpdated,
			expectedMessage: "ClusterBackupStorageLocation kubermatic/loc",
		},
		{
			name:            "update with a missing location and no permission to read it",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc")},
			userObjects:     genInstalledVelero(),
			forbidCBSL:      true,
			expected:        onlyUpdated,
			expectedMessage: "ClusterBackupStorageLocation kubermatic/loc does not exist or access to it is not granted yet",
		},
		{
			name:            "update with a missing credentials Secret",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc"), genCBSL("loc", testProject)},
			userObjects:     genInstalledVelero(),
			expected:        onlyUpdated,
			expectedMessage: "Secret kubermatic/loc-secret",
		},
		{
			name:            "update with a credentials Secret that lacks a key",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc"), genCBSL("loc", testProject), missingKey},
			userObjects:     genInstalledVelero(),
			expected:        onlyUpdated,
			expectedMessage: "Secret kubermatic/loc-secret must contain",
		},
		{
			name:            "update with a credentials Secret that has an empty key",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc"), genCBSL("loc", testProject), emptyKey},
			userObjects:     genInstalledVelero(),
			expected:        onlyUpdated,
			expectedMessage: "Secret kubermatic/loc-secret must contain",
		},
		{
			name:            "update with a location that has no credential",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc"), noCredential},
			userObjects:     genInstalledVelero(),
			expected:        onlyUpdated,
			expectedMessage: `ClusterBackupStorageLocation "loc" has no credential`,
		},
		{
			name:            "update with a location of another project",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc"), genCBSL("loc", "other-project"), genCredentials("loc")},
			userObjects:     genInstalledVelero(),
			expected:        onlyUpdated,
			expectedMessage: "must belong to the same project",
		},
		{
			name:            "first installation with a missing location",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc")},
			expected:        nothing,
			expectedMessage: "ClusterBackupStorageLocation kubermatic/loc",
		},
		{
			name:            "first installation with a missing credentials Secret",
			seedObjects:     []ctrlruntimeclient.Object{labelled, genCBSL("loc", testProject)},
			expected:        nothing,
			expectedMessage: "Secret kubermatic/loc-secret",
		},
		{
			name:            "first installation with a location of another project",
			seedObjects:     []ctrlruntimeclient.Object{genCluster("loc"), genCBSL("loc", "other-project"), genCredentials("loc")},
			expected:        nothing,
			expectedMessage: "must belong to the same project",
		},
		{
			name:        "disabled while the location is missing",
			seedObjects: []ctrlruntimeclient.Object{disabled},
			userObjects: genInstalledVelero(),
			expected:    nothing,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestReconciler(t, tc.seedObjects, tc.userObjects, tc.forbidCBSL)

			cluster, err := reconcileCluster(t, r)
			checkCondition(t, cluster, err, tc.expectedMessage)

			if state := getVeleroState(t, r.userClient); state != tc.expected {
				t.Errorf("Expected Velero to be %+v, got %+v.", tc.expected, state)
			}

			// a second run must not write to the Cluster, as each write triggers the next reconciliation
			again, _ := reconcileCluster(t, r)
			if again.ResourceVersion != cluster.ResourceVersion {
				t.Error("Expected the second reconciliation not to change the Cluster.")
			}
		})
	}

	t.Run("paused cluster is not touched", func(t *testing.T) {
		r := newTestReconciler(t, []ctrlruntimeclient.Object{paused}, genInstalledVelero(), false)

		cluster, err := reconcileCluster(t, r)
		if err != nil {
			t.Fatalf("Expected no error, got: %v", err)
		}
		if len(cluster.Status.Conditions) > 0 {
			t.Errorf("Expected no conditions, got %v.", cluster.Status.Conditions)
		}
		if state := getVeleroState(t, r.userClient); state != untouched {
			t.Errorf("Expected Velero to be %+v, got %+v.", untouched, state)
		}
	})

	t.Run("Velero is not installed next to credentials that KKP does not own", func(t *testing.T) {
		r := newTestReconciler(t, []ctrlruntimeclient.Object{genCluster("loc")}, []ctrlruntimeclient.Object{foreignSecret}, false)

		cluster, err := reconcileCluster(t, r)
		checkCondition(t, cluster, err, "ClusterBackupStorageLocation kubermatic/loc")

		deployments := &appsv1.DeploymentList{}
		if err := r.userClient.List(t.Context(), deployments); err != nil {
			t.Fatalf("Failed to list Deployments: %v", err)
		}
		if len(deployments.Items) > 0 {
			t.Error("Expected no Velero Deployment.")
		}
	})
}

func TestFailedUpdateOfVelero(t *testing.T) {
	r := newTestReconciler(t, []ctrlruntimeclient.Object{
		genCluster("loc"),
		genCBSL("loc", testProject),
		genCredentials("loc"),
	}, nil, false)

	r.userClient = interceptor.NewClient(r.userClient.(ctrlruntimeclient.WithWatch), interceptor.Funcs{
		Create: func(ctx context.Context, client ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.CreateOption) error {
			if _, ok := obj.(*appsv1.Deployment); ok {
				return errors.New("write failed")
			}
			return client.Create(ctx, obj, opts...)
		},
	})

	cluster, err := reconcileCluster(t, r)
	if err == nil || !strings.Contains(err.Error(), "write failed") {
		t.Errorf("Expected the write error, got: %v", err)
	}

	// the text of such errors can change each time, so it must not be in the message
	condition := cluster.Status.Conditions[kubermaticv1.ClusterConditionClusterBackupControllerReconcilingSuccess]
	if condition.Status != corev1.ConditionFalse || condition.Message != "" {
		t.Errorf("Expected condition to be False without a message, got %+v.", condition)
	}
}

func TestRecoverFromMissingLocation(t *testing.T) {
	testcases := []struct {
		name string
		fix  func(ctx context.Context, client ctrlruntimeclient.Client, cluster *kubermaticv1.Cluster) error
	}{
		{
			name: "location comes back",
			fix: func(ctx context.Context, client ctrlruntimeclient.Client, _ *kubermaticv1.Cluster) error {
				return client.Create(ctx, genCBSL("loc", testProject))
			},
		},
		{
			name: "another location is selected",
			fix: func(ctx context.Context, client ctrlruntimeclient.Client, cluster *kubermaticv1.Cluster) error {
				cluster.Spec.BackupConfig.BackupStorageLocation.Name = "other"
				return client.Update(ctx, cluster)
			},
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			r := newTestReconciler(t, []ctrlruntimeclient.Object{
				genCluster("loc"),
				genCredentials("loc"),
				genCBSL("other", testProject),
				genCredentials("other"),
			}, genInstalledVelero(), false)

			cluster, err := reconcileCluster(t, r)
			checkCondition(t, cluster, err, "ClusterBackupStorageLocation kubermatic/loc")

			if err := tc.fix(t.Context(), r.seedClient, cluster); err != nil {
				t.Fatalf("Failed to fix the location: %v", err)
			}

			cluster, err = reconcileCluster(t, r)
			checkCondition(t, cluster, err, "")

			expected := veleroState{workloads: "new", source: "new"}
			if state := getVeleroState(t, r.userClient); state != expected {
				t.Errorf("Expected Velero to be %+v, got %+v.", expected, state)
			}
		})
	}
}
