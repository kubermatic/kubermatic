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

package kubelbcontroller

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	clusterclient "k8c.io/kubermatic/v2/pkg/cluster/client"
	"k8c.io/kubermatic/v2/pkg/controller/util"
	kubelbresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources"
	kubelbclusterresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources/kubelb-cluster"
	kubelbseedresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources/seed-cluster"
	kubelbuserclusterresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources/user-cluster"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	"k8c.io/kubermatic/v2/pkg/test/fake"
	"k8c.io/kubermatic/v2/pkg/version/kubermatic"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
	"k8s.io/client-go/util/keyutil"
	"k8s.io/client-go/util/workqueue"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

func TestEnqueueClustersForProjectFiltersClusters(t *testing.T) {
	project := &kubermaticv1.Project{ObjectMeta: metav1.ObjectMeta{Name: "project"}}
	objects := []ctrlruntimeclient.Object{project, projectWatchCluster("active")}
	for _, fixture := range []struct {
		name   string
		modify func(*kubermaticv1.Cluster)
	}{
		{name: "other-project", modify: func(c *kubermaticv1.Cluster) { c.Labels[kubermaticv1.ProjectIDLabelKey] = "other" }},
		{name: "no-project", modify: func(c *kubermaticv1.Cluster) { delete(c.Labels, kubermaticv1.ProjectIDLabelKey) }},
		{name: "paused", modify: func(c *kubermaticv1.Cluster) { c.Spec.Pause = true }},
		{name: "disabled", modify: func(c *kubermaticv1.Cluster) { c.Spec.KubeLB.Enabled = false }},
		{name: "unconfigured", modify: func(c *kubermaticv1.Cluster) { c.Spec.KubeLB = nil }},
		{name: "unprovisioned", modify: func(c *kubermaticv1.Cluster) { c.Status.NamespaceName = "" }},
		{name: "deleting", modify: func(c *kubermaticv1.Cluster) {
			now := metav1.Now()
			c.DeletionTimestamp = &now
			c.Finalizers = []string{CleanupFinalizer}
		}},
		{name: "canary-worker", modify: func(c *kubermaticv1.Cluster) { c.Labels[kubermaticv1.WorkerNameLabelKey] = "canary" }},
		{name: "other-worker", modify: func(c *kubermaticv1.Cluster) { c.Labels[kubermaticv1.WorkerNameLabelKey] = "other" }},
		{name: "empty-worker", modify: func(c *kubermaticv1.Cluster) { c.Labels[kubermaticv1.WorkerNameLabelKey] = "" }},
	} {
		cluster := projectWatchCluster(fixture.name)
		fixture.modify(cluster)
		objects = append(objects, cluster)
	}

	for _, test := range []struct {
		name       string
		workerName string
		want       []string
	}{
		{name: "default worker", want: []string{"active", "empty-worker"}},
		{name: "named worker", workerName: "canary", want: []string{"canary-worker"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
			t.Cleanup(queue.ShutDown)
			r := &reconciler{
				Client:     fake.NewClientBuilder().WithObjects(objects...).Build(),
				workerName: test.workerName,
			}
			handler := r.enqueueClustersForProject()
			handler.Create(context.Background(), event.CreateEvent{Object: project}, queue)
			handler.Update(context.Background(), event.UpdateEvent{ObjectOld: project, ObjectNew: project.DeepCopy()}, queue)

			var got []string
			for queue.Len() > 0 {
				request, _ := queue.Get()
				got = append(got, request.Name)
				queue.Done(request)
			}
			slices.Sort(got)
			if !reflect.DeepEqual(got, test.want) {
				t.Errorf("enqueued clusters = %v, want %v", got, test.want)
			}
		})
	}
}

func TestEnqueueClustersForProjectListFailure(t *testing.T) {
	listCalled := false
	client := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(_ context.Context, _ ctrlruntimeclient.WithWatch, list ctrlruntimeclient.ObjectList, _ ...ctrlruntimeclient.ListOption) error {
			listCalled = true
			list.(*kubermaticv1.ClusterList).Items = []kubermaticv1.Cluster{*projectWatchCluster("partial-result")}
			return errors.New("temporary list failure")
		},
	}).Build()
	queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
	t.Cleanup(queue.ShutDown)
	r := &reconciler{Client: client}
	r.enqueueClustersForProject().Create(context.Background(), event.CreateEvent{
		Object: &kubermaticv1.Project{ObjectMeta: metav1.ObjectMeta{Name: "project"}},
	}, queue)
	if !listCalled {
		t.Fatal("Project event did not list clusters")
	}
	if queue.Len() != 0 {
		t.Fatal("failed list must not enqueue partial results")
	}
}

func TestEnqueueClustersForProjectSkipsInvalidProject(t *testing.T) {
	now := metav1.Now()
	for _, test := range []struct {
		name   string
		object ctrlruntimeclient.Object
	}{
		{name: "nil"},
		{name: "wrong resource", object: projectWatchCluster("active")},
		{name: "terminating", object: &kubermaticv1.Project{ObjectMeta: metav1.ObjectMeta{Name: "project", DeletionTimestamp: &now}}},
	} {
		t.Run(test.name, func(t *testing.T) {
			queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
			t.Cleanup(queue.ShutDown)
			r := &reconciler{}
			r.enqueueClustersForProject().Create(context.Background(), event.CreateEvent{Object: test.object}, queue)
			if queue.Len() != 0 {
				t.Fatal("invalid or terminating project must not enqueue clusters")
			}
		})
	}
}

func TestProjectDefaultsChangedPredicate(t *testing.T) {
	base := &kubermaticv1.Project{ObjectMeta: metav1.ObjectMeta{Name: "project"}}
	configured := base.DeepCopy()
	configured.Spec.DefaultTenantSpec = &runtime.RawExtension{Raw: []byte(`{"gatewayAPI":{"class":"eg"}}`)}
	changed := configured.DeepCopy()
	changed.Spec.DefaultTenantSpec = &runtime.RawExtension{Raw: []byte(`{"gatewayAPI":{"class":"internal"}}`)}
	metadataOnly := configured.DeepCopy()
	metadataOnly.Labels = map[string]string{"label": "changed"}
	metadataOnly.ResourceVersion = "2"
	statusOnly := configured.DeepCopy()
	statusOnly.Status.Phase = kubermaticv1.ProjectActive
	otherSpec := configured.DeepCopy()
	otherSpec.Spec.Name = "renamed"
	formatted := configured.DeepCopy()
	formatted.Spec.DefaultTenantSpec = &runtime.RawExtension{Raw: []byte("{\n  \"gatewayAPI\": { \"class\": \"eg\" }\n}")}
	terminating := configured.DeepCopy()
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	p := projectDefaultsChangedPredicate()

	for _, test := range []struct {
		name     string
		old, new *kubermaticv1.Project
		want     bool
	}{
		{name: "defaults added", old: base, new: configured, want: true},
		{name: "defaults changed", old: configured, new: changed, want: true},
		{name: "defaults removed", old: configured, new: base, want: true},
		{name: "unchanged", old: configured, new: configured.DeepCopy()},
		{name: "metadata only", old: configured, new: metadataOnly},
		{name: "status only", old: configured, new: statusOnly},
		{name: "other spec field", old: configured, new: otherSpec},
		{name: "formatting only", old: configured, new: formatted},
		{name: "project terminating", old: base, new: terminating},
		{name: "nil old", new: configured},
		{name: "nil new", old: configured},
	} {
		t.Run(test.name, func(t *testing.T) {
			if got := p.Update(event.UpdateEvent{ObjectOld: test.old, ObjectNew: test.new}); got != test.want {
				t.Errorf("predicate = %v, want %v", got, test.want)
			}
		})
	}

	if !p.Create(event.CreateEvent{Object: base}) {
		t.Error("initial event with empty defaults must reconcile changes made while the controller was stopped")
	}
	if !p.Create(event.CreateEvent{Object: configured}) {
		t.Error("initial event with defaults must reconcile existing tenants")
	}
	if p.Create(event.CreateEvent{Object: terminating}) || p.Create(event.CreateEvent{}) {
		t.Error("nil or terminating projects must not enqueue clusters")
	}
	if p.Delete(event.DeleteEvent{Object: configured}) || p.Generic(event.GenericEvent{Object: configured}) {
		t.Error("delete and generic events must not enqueue clusters")
	}
}

func TestProjectDefaultTenantSpecsEqual(t *testing.T) {
	for _, test := range []struct {
		name     string
		old, new string
		want     bool
	}{
		{
			name: "object key order",
			old:  `{"gatewayAPI":{"class":"eg"},"loadBalancer":{"limit":15}}`,
			new:  `{"loadBalancer":{"limit":15}, "gatewayAPI": {"class":"eg"}}`,
			want: true,
		},
		{
			name: "distinct large integers",
			old:  `{"limit":9007199254740992}`,
			new:  `{"limit":9007199254740993}`,
		},
		{name: "invalid old value", old: `{`, new: `{}`},
		{name: "invalid new value", old: `{}`, new: `{`},
	} {
		t.Run(test.name, func(t *testing.T) {
			oldSpec := &runtime.RawExtension{Raw: []byte(test.old)}
			newSpec := &runtime.RawExtension{Raw: []byte(test.new)}
			if got := projectDefaultTenantSpecsEqual(oldSpec, newSpec); got != test.want {
				t.Errorf("equal = %v, want %v", got, test.want)
			}
		})
	}
}

func projectWatchCluster(name string) *kubermaticv1.Cluster {
	return &kubermaticv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: map[string]string{kubermaticv1.ProjectIDLabelKey: "project"}},
		Spec:       kubermaticv1.ClusterSpec{KubeLB: &kubermaticv1.KubeLB{Enabled: true}},
		Status:     kubermaticv1.ClusterStatus{NamespaceName: "cluster-" + name},
	}
}

func TestReconcileKubeLBResourcesMaintainsCCMOnTenantError(t *testing.T) {
	conflict := apierrors.NewConflict(schema.GroupResource{Group: "kubelb.k8c.io", Resource: "tenants"}, "active", errors.New("administrator owns requested field"))
	invalid := apierrors.NewBadRequest("strict decoding error: unknown field spec.unknownSetting")
	for _, test := range []struct {
		name       string
		defaults   string
		applyErr   error
		migrateErr error
		wantError  string
	}{
		{name: "apply ownership conflict", defaults: `{}`, applyErr: conflict, wantError: conflict.Error()},
		{name: "unknown Tenant field", defaults: `{"unknownSetting":true}`, applyErr: invalid, wantError: invalid.Error()},
		{name: "invalid defaults object", defaults: `[]`, wantError: "failed to decode project default tenant spec"},
		{name: "migration resource version conflict", defaults: `{}`, migrateErr: conflict, wantError: conflict.Error()},
	} {
		t.Run(test.name, func(t *testing.T) {
			tenant := resourceTestTenant()
			if test.migrateErr != nil {
				tenant.SetLabels(map[string]string{kubelbclusterresources.TenantClusterNameLabelKey: tenant.GetName()})
				tenant.SetManagedFields([]metav1.ManagedFieldsEntry{{
					Manager: "seed-controller-manager", Operation: metav1.ManagedFieldsOperationUpdate,
					APIVersion: kubelbclusterresources.KubelbTenantGVK.GroupVersion().String(), FieldsType: "FieldsV1",
					FieldsV1: metav1.NewFieldsV1(`{"f:metadata":{"f:labels":{"f:kubermatic.k8c.io/cluster-name":{}}}}`),
				}})
			}
			f := newKubeLBResourceFixture(t, tenant, true, interceptor.Funcs{
				Apply: func(context.Context, ctrlruntimeclient.WithWatch, runtime.ApplyConfiguration, ...ctrlruntimeclient.ApplyOption) error {
					if test.applyErr == nil {
						return fmt.Errorf("unexpected Tenant apply")
					}
					return test.applyErr
				},
				Patch: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ctrlruntimeclient.Patch, ...ctrlruntimeclient.PatchOption) error {
					if test.migrateErr == nil {
						return fmt.Errorf("unexpected Tenant migration")
					}
					return test.migrateErr
				},
			})
			_, err := f.reconcile(t, test.defaults)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("reconciliation error = %v, want %q", err, test.wantError)
			}
			if test.applyErr != nil && !errors.Is(err, test.applyErr) {
				t.Error("Tenant apply error was not retained")
			}
			f.assertCCMImage(t, "quay.io/kubermatic/kubelb-ccm-ee:v1.5.0")
			f.assertUserResources(t)
			f.assertFailedCondition(t)
			unchanged := resourceTestTenant()
			if err := f.management.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(unchanged), unchanged); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(unchanged.Object["spec"], tenant.Object["spec"]) {
				t.Fatal("Tenant spec changed despite the failed defaults update")
			}
		})
	}
}

func TestTenantApplyWithoutDataPlaneSchema(t *testing.T) {
	// the API server returns this as an internal error without a reason.
	unsupported := apierrors.FromObject(&metav1.Status{
		Status: metav1.StatusFailure, Code: 500,
		Message: "failed to create typed patch object (/active; kubelb.k8c.io/v1alpha1, Kind=Tenant): .spec.dataPlane: field not declared in schema",
	})
	unknownSetting := apierrors.FromObject(&metav1.Status{
		Status: metav1.StatusFailure, Code: 500,
		Message: "failed to create typed patch object (/active; kubelb.k8c.io/v1alpha1, Kind=Tenant): .spec.unknownSetting: field not declared in schema",
	})
	for _, test := range []struct {
		name      string
		defaults  string
		errs      []error
		wantSpecs []any
		wantError error
	}{
		{
			name:      "retry keeps other defaults",
			defaults:  `{"gatewayAPI":{"class":"eg"}}`,
			errs:      []error{unsupported},
			wantSpecs: []any{map[string]any{"dataPlane": "Managed", "gatewayAPI": map[string]any{"class": "eg"}}, map[string]any{"gatewayAPI": map[string]any{"class": "eg"}}},
		},
		{
			name:      "retry drops empty spec",
			defaults:  `{}`,
			errs:      []error{unsupported},
			wantSpecs: []any{map[string]any{"dataPlane": "Managed"}, nil},
		},
		{
			name:      "failed retry is returned",
			defaults:  `{"unknownSetting":true}`,
			errs:      []error{unsupported, unknownSetting},
			wantSpecs: []any{map[string]any{"dataPlane": "Managed", "unknownSetting": true}, map[string]any{"unknownSetting": true}},
			wantError: unknownSetting,
		},
		{
			name:      "other errors are not retried",
			defaults:  `{"unknownSetting":true}`,
			errs:      []error{unknownSetting},
			wantSpecs: []any{map[string]any{"dataPlane": "Managed", "unknownSetting": true}},
			wantError: unknownSetting,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			var specs []any
			f := newKubeLBResourceFixture(t, resourceTestTenant(), true, interceptor.Funcs{
				Apply: func(ctx context.Context, c ctrlruntimeclient.WithWatch, obj runtime.ApplyConfiguration, opts ...ctrlruntimeclient.ApplyOption) error {
					raw, err := json.Marshal(obj)
					if err != nil {
						return err
					}
					applied := map[string]any{}
					if err := json.Unmarshal(raw, &applied); err != nil {
						return err
					}
					specs = append(specs, applied["spec"])
					if len(specs) <= len(test.errs) {
						return test.errs[len(specs)-1]
					}
					return c.Apply(ctx, obj, opts...)
				},
			})
			_, err := f.r.createOrUpdateKubeLBManagementClusterResources(context.Background(), f.management, f.cluster, &runtime.RawExtension{Raw: []byte(test.defaults)})
			if test.wantError == nil && err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if test.wantError != nil && !errors.Is(err, test.wantError) {
				t.Fatalf("error = %v, want %v", err, test.wantError)
			}
			if !reflect.DeepEqual(specs, test.wantSpecs) {
				t.Errorf("applied specs = %#v, want %#v", specs, test.wantSpecs)
			}
		})
	}
}

func TestReconcileKubeLBResourcesBlocksUnusableTenant(t *testing.T) {
	readErr := errors.New("management API unavailable")
	createErr := errors.New("Tenant creation rejected")
	for _, test := range []struct {
		name       string
		absent     bool
		terminates bool
		getErr     error
		wantError  string
	}{
		{name: "failed creation", absent: true, wantError: createErr.Error()},
		{name: "failed existence read", getErr: readErr, wantError: readErr.Error()},
		{name: "terminating Tenant", terminates: true, wantError: "still terminating"},
	} {
		t.Run(test.name, func(t *testing.T) {
			tenant := resourceTestTenant()
			if test.absent {
				tenant = nil
			}
			if test.terminates {
				now := metav1.Now()
				tenant.SetDeletionTimestamp(&now)
				tenant.SetFinalizers([]string{"kubelb.k8c.io/cleanup"})
			}
			f := newKubeLBResourceFixture(t, tenant, true, interceptor.Funcs{
				Get: func(ctx context.Context, c ctrlruntimeclient.WithWatch, key ctrlruntimeclient.ObjectKey, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.GetOption) error {
					if test.getErr != nil {
						return test.getErr
					}
					return c.Get(ctx, key, obj, opts...)
				},
				Apply: func(context.Context, ctrlruntimeclient.WithWatch, runtime.ApplyConfiguration, ...ctrlruntimeclient.ApplyOption) error {
					return createErr
				},
			})
			_, err := f.reconcile(t, `{}`)
			if err == nil || !strings.Contains(err.Error(), test.wantError) {
				t.Fatalf("reconciliation error = %v, want %q", err, test.wantError)
			}
			f.assertCCMImage(t, "quay.io/kubermatic/kubelb-ccm-ee:v1.4.3")
			roles := &rbacv1.RoleList{}
			if err := f.user.List(context.Background(), roles); err != nil {
				t.Fatal(err)
			}
			if len(roles.Items) != 0 {
				t.Fatal("user resources were reconciled for an unusable Tenant")
			}
			f.assertFailedCondition(t)
		})
	}
}

func TestReconcileKubeLBResourcesWaitsForNewTenantCredentials(t *testing.T) {
	f := newKubeLBResourceFixture(t, nil, false, interceptor.Funcs{
		Apply: func(ctx context.Context, c ctrlruntimeclient.WithWatch, _ runtime.ApplyConfiguration, _ ...ctrlruntimeclient.ApplyOption) error {
			return c.Create(ctx, resourceTestTenant())
		},
	})
	result, err := f.reconcile(t, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if result == nil || result.RequeueAfter != 15*time.Second {
		t.Fatalf("result = %v, want a retry while manager creates credentials", result)
	}
	if err := f.management.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: f.cluster.Name}, resourceTestTenant()); err != nil {
		t.Fatalf("Tenant must be created before waiting for credentials: %v", err)
	}
	f.assertUserResources(t)
	f.assertCCMImage(t, "quay.io/kubermatic/kubelb-ccm-ee:v1.4.3")
}

func TestReconcileKubeLBResourcesPreservesDownstreamErrors(t *testing.T) {
	tenantErr := errors.New("Tenant defaults rejected")
	downstreamErr := errors.New("resource write failed")
	for _, stage := range []string{"user", "seed"} {
		t.Run(stage, func(t *testing.T) {
			f := newKubeLBResourceFixture(t, resourceTestTenant(), true, interceptor.Funcs{
				Apply: func(context.Context, ctrlruntimeclient.WithWatch, runtime.ApplyConfiguration, ...ctrlruntimeclient.ApplyOption) error {
					return tenantErr
				},
			})
			if stage == "user" {
				f.r.userClusterConnectionProvider = resourceTestUserClients{interceptor.NewClient(f.user, interceptor.Funcs{
					Create: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ...ctrlruntimeclient.CreateOption) error {
						return downstreamErr
					},
				})}
			} else {
				f.r.Client = interceptor.NewClient(f.seed, interceptor.Funcs{
					Update: func(ctx context.Context, c ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, opts ...ctrlruntimeclient.UpdateOption) error {
						if _, ok := obj.(*appsv1.Deployment); ok {
							return downstreamErr
						}
						return c.Update(ctx, obj, opts...)
					},
				})
			}
			_, err := f.reconcile(t, `{}`)
			if !errors.Is(err, tenantErr) || !errors.Is(err, downstreamErr) {
				t.Fatalf("reconciliation error = %v, want both Tenant and %s errors", err, stage)
			}
			f.assertCCMImage(t, "quay.io/kubermatic/kubelb-ccm-ee:v1.4.3")
			f.assertFailedCondition(t)
		})
	}
}

func TestReconcileKubeLBResourcesZoneAntiAffinity(t *testing.T) {
	for _, test := range []struct {
		name         string
		zoneLabel    bool
		wantZoneTerm bool
	}{
		{name: "seed nodes with a zone label", zoneLabel: true, wantZoneTerm: true},
		{name: "seed nodes without a zone label"},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newKubeLBResourceFixture(t, resourceTestTenant(), true, interceptor.Funcs{
				Apply: func(context.Context, ctrlruntimeclient.WithWatch, runtime.ApplyConfiguration, ...ctrlruntimeclient.ApplyOption) error {
					return nil
				},
				Patch: func(context.Context, ctrlruntimeclient.WithWatch, ctrlruntimeclient.Object, ctrlruntimeclient.Patch, ...ctrlruntimeclient.PatchOption) error {
					return nil
				},
			})
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "seed-node"}}
			if test.zoneLabel {
				node.Labels = map[string]string{resources.TopologyKeyZone: "zone-a"}
			}
			if err := f.seed.Create(context.Background(), node); err != nil {
				t.Fatal(err)
			}
			f.cluster.Spec.ComponentsOverride.KubeLB = &kubermaticv1.DeploymentSettings{
				Replicas:         resources.Int32(2),
				ZoneAntiAffinity: kubermaticv1.AntiAffinityTypeRequired,
			}

			if _, err := f.reconcile(t, `{}`); err != nil {
				t.Fatalf("reconciliation failed: %v", err)
			}

			deployment := &appsv1.Deployment{}
			if err := f.seed.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: resources.KubeLBDeploymentName, Namespace: f.cluster.Status.NamespaceName}, deployment); err != nil {
				t.Fatal(err)
			}
			affinity := deployment.Spec.Template.Spec.Affinity
			if affinity == nil || affinity.PodAntiAffinity == nil {
				t.Fatalf("CCM Deployment has no pod anti-affinity: %v", affinity)
			}
			topologyKeys := sets.New[string]()
			for _, term := range affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution {
				topologyKeys.Insert(term.TopologyKey)
			}
			for _, term := range affinity.PodAntiAffinity.PreferredDuringSchedulingIgnoredDuringExecution {
				topologyKeys.Insert(term.PodAffinityTerm.TopologyKey)
			}
			if !topologyKeys.Has(resources.TopologyKeyHostname) {
				t.Errorf("anti-affinity topology keys = %v, want the hostname term", sets.List(topologyKeys))
			}
			if got := topologyKeys.Has(resources.TopologyKeyZone); got != test.wantZoneTerm {
				t.Errorf("zone anti-affinity term present = %v, want %v (topology keys %v)", got, test.wantZoneTerm, sets.List(topologyKeys))
			}
		})
	}
}

type kubeLBResourceFixture struct {
	r          *reconciler
	cluster    *kubermaticv1.Cluster
	seed       ctrlruntimeclient.WithWatch
	user       ctrlruntimeclient.WithWatch
	management ctrlruntimeclient.WithWatch
	kubeconfig []byte
}

func newKubeLBResourceFixture(t *testing.T, tenant *unstructured.Unstructured, credentialsReady bool, managementInterceptors interceptor.Funcs) *kubeLBResourceFixture {
	t.Helper()
	cluster := projectWatchCluster("active")
	cluster.UID = "cluster-uid"
	cluster.Status.Address.InternalName = "apiserver.example.test"
	ca, err := triple.NewCA("root-ca")
	if err != nil {
		t.Fatal(err)
	}
	caKey, err := keyutil.MarshalPrivateKeyToPEM(ca.Key)
	if err != nil {
		t.Fatal(err)
	}
	seed := fake.NewClientBuilder().WithObjects(cluster,
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: resources.KubeLBDeploymentName, Namespace: cluster.Status.NamespaceName},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{
				Containers: []corev1.Container{{Name: resources.KubeLBDeploymentName, Image: "quay.io/kubermatic/kubelb-ccm-ee:v1.4.3"}},
			}}},
		},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: resources.KubeLBCCMKubeconfigSecretName, Namespace: cluster.Status.NamespaceName}},
		&corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: resources.CASecretName, Namespace: cluster.Status.NamespaceName},
			Data:       map[string][]byte{resources.CACertSecretKey: triple.EncodeCertPEM(ca.Cert), resources.CAKeySecretKey: caKey},
		},
	).Build()
	scheme := fake.NewScheme()
	if err := apiextensionsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	user := fake.NewClientBuilder().WithScheme(scheme).Build()
	kubeconfig, err := clientcmd.Write(clientcmdapi.Config{Clusters: map[string]*clientcmdapi.Cluster{
		"management": {Server: "https://kubelb.example.test"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	var managementObjects []ctrlruntimeclient.Object
	if tenant != nil {
		managementObjects = append(managementObjects, tenant)
	}
	if credentialsReady {
		managementObjects = append(managementObjects, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: kubeLBCCMKubeconfigSecretName, Namespace: "tenant-" + cluster.Name},
			Data:       map[string][]byte{kubeconfigSecretKey: kubeconfig},
		})
	}
	management := fake.NewClientBuilder().WithObjects(managementObjects...).WithReturnManagedFields().WithInterceptorFuncs(managementInterceptors).Build()
	r := &reconciler{
		Client: seed, log: zap.NewNop().Sugar(),
		userClusterConnectionProvider: resourceTestUserClients{user},
		configGetter: func(context.Context) (*kubermaticv1.KubermaticConfiguration, error) {
			return &kubermaticv1.KubermaticConfiguration{Spec: kubermaticv1.KubermaticConfigurationSpec{
				UserCluster: kubermaticv1.KubermaticUserClusterConfiguration{KubeLB: kubermaticv1.KubeLBConfiguration{ImageTag: "v1.5.0"}},
			}}, nil
		},
	}
	return &kubeLBResourceFixture{r: r, cluster: cluster, seed: seed, user: user, management: management, kubeconfig: kubeconfig}
}

func (f *kubeLBResourceFixture) reconcile(t *testing.T, defaults string) (*reconcile.Result, error) {
	t.Helper()
	if err := f.r.reconcileWebhookResources(context.Background(), f.cluster, kubermaticv1.Datacenter{}); err != nil {
		t.Fatal(err)
	}
	return util.ClusterReconcileWrapper(context.Background(), f.r.Client, "", f.cluster, kubermatic.Versions{GitVersion: "test"},
		kubermaticv1.ClusterConditionKubeLBControllerReconcilingSuccess, func() (*reconcile.Result, error) {
			return f.r.reconcileKubeLBResources(context.Background(), f.management, f.kubeconfig, f.cluster, kubermaticv1.Datacenter{}, &runtime.RawExtension{Raw: []byte(defaults)})
		})
}

func (f *kubeLBResourceFixture) assertCCMImage(t *testing.T, image string) {
	t.Helper()
	deployment := &appsv1.Deployment{}
	if err := f.seed.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: resources.KubeLBDeploymentName, Namespace: f.cluster.Status.NamespaceName}, deployment); err != nil {
		t.Fatal(err)
	}
	if len(deployment.Spec.Template.Spec.Containers) != 1 || deployment.Spec.Template.Spec.Containers[0].Image != image {
		t.Errorf("CCM containers = %v, want image %s", deployment.Spec.Template.Spec.Containers, image)
	}
}

func (f *kubeLBResourceFixture) assertUserResources(t *testing.T) {
	t.Helper()
	role := &rbacv1.ClusterRole{}
	if err := f.user.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: "system:kubermatic-kubelb-ccm"}, role); err != nil {
		t.Fatal(err)
	}
	foundWAF := false
	for _, rule := range role.Rules {
		if slices.Contains(rule.Resources, "tenantwafpolicies") && slices.Contains(rule.Verbs, "watch") {
			foundWAF = true
		}
	}
	if !foundWAF {
		t.Error("user RBAC lacks current CCM TenantWAFPolicy permissions")
	}
	for _, name := range []string{kubelbuserclusterresources.SyncSecretCRDName, kubelbuserclusterresources.TenantWAFPolicyCRDName} {
		crd := &apiextensionsv1.CustomResourceDefinition{}
		if err := f.user.Get(context.Background(), ctrlruntimeclient.ObjectKey{Name: name}, crd); err != nil {
			t.Fatal(err)
		}
		if crd.Spec.Group != "kubelb.k8c.io" || len(crd.Spec.Versions) == 0 {
			t.Errorf("CRD %s has no KubeLB schema", name)
		}
	}
}

func (f *kubeLBResourceFixture) assertFailedCondition(t *testing.T) {
	t.Helper()
	cluster := &kubermaticv1.Cluster{}
	if err := f.seed.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(f.cluster), cluster); err != nil {
		t.Fatal(err)
	}
	if !cluster.Status.HasConditionValue(kubermaticv1.ClusterConditionKubeLBControllerReconcilingSuccess, corev1.ConditionFalse) {
		t.Error("failed Tenant reconciliation must retain a failed controller condition")
	}
}

func resourceTestTenant() *unstructured.Unstructured {
	tenant := &unstructured.Unstructured{Object: map[string]any{"spec": map[string]any{"allowedDomains": []any{"example.test"}}}}
	tenant.SetGroupVersionKind(kubelbclusterresources.KubelbTenantGVK)
	tenant.SetName("active")
	return tenant
}

type resourceTestUserClients struct{ client ctrlruntimeclient.Client }

func (p resourceTestUserClients) GetClient(context.Context, *kubermaticv1.Cluster, ...clusterclient.ConfigOption) (ctrlruntimeclient.Client, error) {
	return p.client, nil
}

func TestReconcileWebhookResources(t *testing.T) {
	ctx := context.Background()
	f := newKubeLBResourceFixture(t, resourceTestTenant(), true, interceptor.Funcs{})
	reconcile := func(dc *kubermaticv1.KubeLBDatacenterSettings) {
		t.Helper()
		if err := f.r.reconcileWebhookResources(ctx, f.cluster, kubermaticv1.Datacenter{Spec: kubermaticv1.DatacenterSpec{KubeLB: dc}}); err != nil {
			t.Fatal(err)
		}
	}

	// an allow policy without the deny-all policy would block all other egress of the apiserver.
	reconcile(nil)
	f.assertWebhookResources(t, kubelbresources.WebhookServiceName, kubelbresources.WebhookServingCertSecretName, "kubelb-ccm-ingress")

	f.cluster.Spec.Features = map[string]bool{kubermaticv1.ApiserverNetworkPolicy: true}
	reconcile(nil)
	all := []string{kubelbresources.WebhookServiceName, kubelbresources.WebhookServingCertSecretName, "kubelb-ccm-ingress", resources.NetworkPolicyKubeLBWebhookAllow}
	f.assertWebhookResources(t, all...)

	// the deny-all policy stays when the feature is turned off, so the allow policy must stay too.
	f.cluster.Spec.Features = nil
	reconcile(nil)
	f.assertWebhookResources(t, all...)

	reconcile(&kubermaticv1.KubeLBDatacenterSettings{DisableWebhook: true})
	f.assertWebhookResources(t)
}

func TestWebhookEgressPolicy(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name    string
		feature bool
		denyAll bool
		want    bool
	}{
		// alone, an allow policy would block all other egress of the apiserver.
		{name: "no feature, no deny-all policy"},
		{name: "feature, deny-all policy not created yet", feature: true, want: true},
		{name: "feature turned off, deny-all policy left behind", denyAll: true, want: true},
		{name: "feature and deny-all policy", feature: true, denyAll: true, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newKubeLBResourceFixture(t, resourceTestTenant(), true, interceptor.Funcs{})
			f.cluster.Spec.Features = map[string]bool{kubermaticv1.ApiserverNetworkPolicy: test.feature}
			if test.denyAll {
				if err := f.seed.Create(ctx, &networkingv1.NetworkPolicy{ObjectMeta: metav1.ObjectMeta{
					Name: resources.NetworkPolicyDefaultDenyAllEgress, Namespace: f.cluster.Status.NamespaceName,
				}}); err != nil {
					t.Fatal(err)
				}
			}
			if err := f.r.reconcileWebhookResources(ctx, f.cluster, kubermaticv1.Datacenter{}); err != nil {
				t.Fatal(err)
			}

			want := []string{kubelbresources.WebhookServiceName, kubelbresources.WebhookServingCertSecretName, "kubelb-ccm-ingress"}
			if test.want {
				want = append(want, resources.NetworkPolicyKubeLBWebhookAllow)
			}
			f.assertWebhookResources(t, want...)
		})
	}
}

func TestWebhookIsRemovedWhileManagementClusterIsDown(t *testing.T) {
	ctx := context.Background()
	for _, test := range []struct {
		name string
		run  func(*kubeLBResourceFixture) error
	}{
		{name: "webhook disabled", run: func(f *kubeLBResourceFixture) error {
			f.cluster.Spec.KubeLB.DisableWebhook = true
			if err := f.seed.Update(ctx, f.cluster); err != nil {
				return err
			}
			_, err := f.r.reconcile(ctx, f.cluster)
			return err
		}},
		{name: "KubeLB disabled or cluster deleted", run: func(f *kubeLBResourceFixture) error {
			if err := f.r.handleKubeLBCleanup(ctx, f.cluster); err != nil {
				return err
			}
			return errors.New("cleanup must fail")
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			f := newKubeLBResourceFixture(t, resourceTestTenant(), true, interceptor.Funcs{})
			if err := f.r.reconcileWebhookResources(ctx, f.cluster, kubermaticv1.Datacenter{}); err != nil {
				t.Fatal(err)
			}
			hook := &admissionregistrationv1.ValidatingWebhookConfiguration{ObjectMeta: metav1.ObjectMeta{Name: kubelbuserclusterresources.WebhookConfigurationName}}
			if err := f.user.Create(ctx, hook); err != nil {
				t.Fatal(err)
			}

			kubeconfig, err := clientcmd.Write(clientcmdapi.Config{
				Clusters:       map[string]*clientcmdapi.Cluster{"down": {Server: "https://127.0.0.1:1"}},
				Contexts:       map[string]*clientcmdapi.Context{"down": {Cluster: "down"}},
				CurrentContext: "down",
			})
			if err != nil {
				t.Fatal(err)
			}
			if err := f.seed.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: "management", Namespace: "kubermatic"},
				Data:       map[string][]byte{resources.KubeconfigSecretKey: kubeconfig},
			}); err != nil {
				t.Fatal(err)
			}
			f.cluster.Spec.Cloud.DatacenterName = "dc"
			f.r.seedGetter = func() (*kubermaticv1.Seed, error) {
				return &kubermaticv1.Seed{Spec: kubermaticv1.SeedSpec{
					Datacenters: map[string]kubermaticv1.Datacenter{"dc": {}},
					KubeLB: &kubermaticv1.KubeLBSeedSettings{KubeLBSettings: kubermaticv1.KubeLBSettings{
						Kubeconfig: corev1.ObjectReference{Name: "management", Namespace: "kubermatic"},
					}},
				}}, nil
			}
			f.r.projectsGetter = func() (map[string]*kubermaticv1.Project, error) {
				return map[string]*kubermaticv1.Project{"project": {}}, nil
			}

			if err := test.run(f); err == nil || !strings.Contains(err.Error(), "127.0.0.1:1") {
				t.Fatalf("expected a connection error, got %v", err)
			}
			f.assertWebhookResources(t)

			// without KubeLB, the registration is removed here as well and not only by the user-cluster-controller-manager.
			err = f.user.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(hook), hook)
			if removed := apierrors.IsNotFound(err); removed == f.cluster.Spec.KubeLB.DisableWebhook {
				t.Errorf("registration removed = %v, error %v", removed, err)
			}
		})
	}
}

// assertWebhookResources checks which Seed objects of the webhook exist.
func (f *kubeLBResourceFixture) assertWebhookResources(t *testing.T, want ...string) {
	t.Helper()
	var got []string
	for _, obj := range kubelbseedresources.WebhookResourcesForDeletion(f.cluster.Status.NamespaceName) {
		err := f.seed.Get(context.Background(), ctrlruntimeclient.ObjectKeyFromObject(obj), obj)
		if err == nil {
			got = append(got, obj.GetName())
		} else if !apierrors.IsNotFound(err) {
			t.Fatal(err)
		}
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("webhook resources = %v, want %v", got, want)
	}
}

func TestEnqueueClustersForSeedAndSecret(t *testing.T) {
	inDatacenter := func(cluster *kubermaticv1.Cluster, dc string) *kubermaticv1.Cluster {
		cluster.Spec.Cloud.DatacenterName = dc
		return cluster
	}
	paused := inDatacenter(projectWatchCluster("paused"), "dc")
	paused.Spec.Pause = true
	otherWorker := inDatacenter(projectWatchCluster("other-worker"), "dc")
	otherWorker.Labels[kubermaticv1.WorkerNameLabelKey] = "other"

	r := &reconciler{Client: fake.NewClientBuilder().WithObjects(
		inDatacenter(projectWatchCluster("active"), "dc"),
		inDatacenter(projectWatchCluster("other-datacenter"), "other"),
		paused, otherWorker,
	).Build()}
	caSecret := func(cluster string) ctrlruntimeclient.Object {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: resources.CASecretName, Namespace: "cluster-" + cluster}}
	}

	for _, test := range []struct {
		name    string
		handler handler.EventHandler
		object  ctrlruntimeclient.Object
		want    int
	}{
		{name: "seed", handler: r.enqueueClustersForSeed(), object: &kubermaticv1.Seed{Spec: kubermaticv1.SeedSpec{Datacenters: map[string]kubermaticv1.Datacenter{"dc": {}}}}, want: 1},
		{name: "secret", handler: r.enqueueClusterForSecret(), object: caSecret("active"), want: 1},
		{name: "secret of paused cluster", handler: r.enqueueClusterForSecret(), object: caSecret("paused")},
		{name: "secret of other worker", handler: r.enqueueClusterForSecret(), object: caSecret("other-worker")},
		{name: "secret outside of cluster namespaces", handler: r.enqueueClusterForSecret(), object: caSecret("unknown")},
	} {
		t.Run(test.name, func(t *testing.T) {
			queue := workqueue.NewTypedRateLimitingQueue(workqueue.DefaultTypedControllerRateLimiter[reconcile.Request]())
			t.Cleanup(queue.ShutDown)
			test.handler.Create(context.Background(), event.CreateEvent{Object: test.object}, queue)
			if queue.Len() != test.want {
				t.Fatalf("enqueued %d clusters, want %d", queue.Len(), test.want)
			}
			if test.want > 0 {
				if request, _ := queue.Get(); request.Name != "active" {
					t.Errorf("enqueued cluster %q", request.Name)
				}
			}
		})
	}
}

func TestDatacenterSettingsChangedPredicate(t *testing.T) {
	seedWith := func(dc kubermaticv1.DatacenterSpec) *kubermaticv1.Seed {
		return &kubermaticv1.Seed{Spec: kubermaticv1.SeedSpec{Datacenters: map[string]kubermaticv1.Datacenter{"dc": {Spec: dc}}}}
	}
	for _, test := range []struct {
		name   string
		change kubermaticv1.DatacenterSpec
		want   bool
	}{
		{name: "unchanged"},
		{name: "unrelated setting", change: kubermaticv1.DatacenterSpec{EnforceAuditLogging: true}},
		{name: "webhook disabled", change: kubermaticv1.DatacenterSpec{KubeLB: &kubermaticv1.KubeLBDatacenterSettings{DisableWebhook: true}}, want: true},
		{name: "extra args", change: kubermaticv1.DatacenterSpec{KubeLB: &kubermaticv1.KubeLBDatacenterSettings{ExtraArgs: map[string]string{"a": "b"}}}, want: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			got := datacenterSettingsChangedPredicate().Update(event.UpdateEvent{ObjectOld: seedWith(kubermaticv1.DatacenterSpec{}), ObjectNew: seedWith(test.change)})
			if got != test.want {
				t.Errorf("got %v, want %v", got, test.want)
			}
		})
	}
}
