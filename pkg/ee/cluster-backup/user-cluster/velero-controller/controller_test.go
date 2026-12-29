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
	"strings"
	"testing"

	velerov1 "github.com/vmware-tanzu/velero/pkg/apis/velero/v1"
	"go.uber.org/zap"

	appskubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/apps.kubermatic/v1"
	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	userclusterresources "k8c.io/kubermatic/v2/pkg/ee/cluster-backup/user-cluster/velero-controller/resources"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/tools/events"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	projectID = "test-project"

	missing = "missing"
	old     = "old"
	updated = "updated"

	// The fake client gives this version to all objects that it is created with.
	initialResourceVersion = "999"
)

func genCluster(labels map[string]string, backup *kubermaticv1.BackupConfig) *kubermaticv1.Cluster {
	return &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "test", Labels: labels},
		Spec:       kubermaticv1.ClusterSpec{BackupConfig: backup},
	}
}

func genCBSL(project string, credential *corev1.SecretKeySelector) *kubermaticv1.ClusterBackupStorageLocation {
	return &kubermaticv1.ClusterBackupStorageLocation{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "loc",
			Namespace: resources.KubermaticNamespace,
			Labels:    map[string]string{kubermaticv1.ProjectIDLabelKey: project},
		},
		Spec: velerov1.BackupStorageLocationSpec{
			StorageType: velerov1.StorageType{ObjectStorage: &velerov1.ObjectStorageLocation{Bucket: "new"}},
			Credential:  credential,
		},
	}
}

func genCredentials(secretKey string) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "creds", Namespace: resources.KubermaticNamespace},
		Data:       map[string][]byte{"accessKeyId": []byte("id"), "secretAccessKey": []byte(secretKey)},
	}
}

func genMeta(name, namespace string) metav1.ObjectMeta {
	return metav1.ObjectMeta{Name: name, Namespace: namespace, Labels: map[string]string{
		appskubermaticv1.ApplicationManagedByLabel: ControllerName,
		clusterBackupComponentLabelKey:             clusterBackupComponentLabelValue,
	}}
}

// genVelero returns objects that do not depend on the CBSL.
func genVelero() []ctrlruntimeclient.Object {
	return []ctrlruntimeclient.Object{
		&appsv1.Deployment{ObjectMeta: genMeta(userclusterresources.DeploymentName, resources.ClusterBackupNamespaceName)},
		&appsv1.DaemonSet{ObjectMeta: genMeta(userclusterresources.DaemonSetName, resources.ClusterBackupNamespaceName)},
		&apiextensionsv1.CustomResourceDefinition{ObjectMeta: genMeta("backups.velero.io", "")},
	}
}

// genSource returns the objects that depend on the CBSL.
func genSource() []ctrlruntimeclient.Object {
	return []ctrlruntimeclient.Object{
		&corev1.Secret{ObjectMeta: genMeta(userclusterresources.CloudCredentialsSecretName, resources.ClusterBackupNamespaceName)},
		&velerov1.BackupStorageLocation{ObjectMeta: genMeta(userclusterresources.DefaultBSLName, resources.ClusterBackupNamespaceName)},
	}
}

func checkObjects(t *testing.T, client ctrlruntimeclient.Client, objects []ctrlruntimeclient.Object, expected string) {
	t.Helper()

	for _, obj := range objects {
		state := updated
		err := client.Get(t.Context(), ctrlruntimeclient.ObjectKeyFromObject(obj), obj)
		switch {
		case apierrors.IsNotFound(err):
			state = missing
		case err != nil:
			t.Fatalf("Failed to get %T: %v", obj, err)
		case obj.GetResourceVersion() == initialResourceVersion:
			state = old
		}

		if state != expected {
			t.Errorf("Expected %T to be %s, but it is %s.", obj, expected, state)
		}
	}
}

func TestReconcile(t *testing.T) {
	scheme := fake.NewScheme()
	utilruntime.Must(velerov1.AddToScheme(scheme))
	utilruntime.Must(apiextensionsv1.AddToScheme(scheme))

	credential := &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "creds"}}
	backup := &kubermaticv1.BackupConfig{BackupStorageLocation: &corev1.LocalObjectReference{Name: "loc"}}

	fresh := genCluster(map[string]string{kubermaticv1.ProjectIDLabelKey: projectID}, backup)
	installedLabels := map[string]string{kubermaticv1.ProjectIDLabelKey: projectID, componentsInstalledLabel: "yes"}
	installed := genCluster(installedLabels, backup)
	disabled := genCluster(installedLabels, nil)

	testcases := []struct {
		name           string
		cluster        *kubermaticv1.Cluster
		seedObjects    []ctrlruntimeclient.Object
		expectedVelero string
		expectedSource string
		expectedError  string
	}{
		{
			name:           "first installation",
			cluster:        fresh,
			seedObjects:    []ctrlruntimeclient.Object{genCBSL(projectID, credential), genCredentials("key")},
			expectedVelero: updated,
			expectedSource: updated,
		},
		{
			name:           "first installation with a missing location",
			cluster:        fresh,
			expectedVelero: missing,
			expectedSource: missing,
			expectedError:  "ClusterBackupStorageLocation kubermatic/loc",
		},
		{
			name:           "update",
			cluster:        installed,
			seedObjects:    []ctrlruntimeclient.Object{genCBSL(projectID, credential), genCredentials("key")},
			expectedVelero: updated,
			expectedSource: updated,
		},
		{
			name:           "update with a missing location",
			cluster:        installed,
			expectedVelero: updated,
			expectedSource: old,
			expectedError:  "ClusterBackupStorageLocation kubermatic/loc",
		},
		{
			name:           "update with a missing Secret",
			cluster:        installed,
			seedObjects:    []ctrlruntimeclient.Object{genCBSL(projectID, credential)},
			expectedVelero: updated,
			expectedSource: old,
			expectedError:  "Secret kubermatic/creds",
		},
		{
			name:           "update with an empty key in the Secret",
			cluster:        installed,
			seedObjects:    []ctrlruntimeclient.Object{genCBSL(projectID, credential), genCredentials("")},
			expectedVelero: updated,
			expectedSource: old,
			expectedError:  "Secret kubermatic/creds must contain",
		},
		{
			name:           "update with a location that has no credential",
			cluster:        installed,
			seedObjects:    []ctrlruntimeclient.Object{genCBSL(projectID, nil)},
			expectedVelero: updated,
			expectedSource: old,
			expectedError:  "has no credential Secret",
		},
		{
			name:           "update with a location of another project",
			cluster:        installed,
			seedObjects:    []ctrlruntimeclient.Object{genCBSL("other", credential), genCredentials("key")},
			expectedVelero: updated,
			expectedSource: old,
			expectedError:  "must belong to the same project",
		},
		{
			name:           "disabled while the location is missing",
			cluster:        disabled,
			expectedVelero: missing,
			expectedSource: missing,
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			userClient := fake.NewClientBuilder().WithScheme(scheme)
			if tc.cluster != fresh {
				userClient.WithObjects(genVelero()...).WithObjects(genSource()...)
			}
			r := &reconciler{
				seedClient: fake.NewClientBuilder().WithObjects(tc.cluster).WithObjects(tc.seedObjects...).Build(),
				userClient: userClient.Build(),
				recorder:   &events.FakeRecorder{},
				log:        zap.NewNop().Sugar(),
			}

			_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: types.NamespacedName{Name: "test"}})
			if (err != nil) != (tc.expectedError != "") || (err != nil && !strings.Contains(err.Error(), tc.expectedError)) {
				t.Errorf("Expected error %q, got: %v", tc.expectedError, err)
			}

			checkObjects(t, r.userClient, genVelero(), tc.expectedVelero)
			checkObjects(t, r.userClient, genSource(), tc.expectedSource)
		})
	}
}
