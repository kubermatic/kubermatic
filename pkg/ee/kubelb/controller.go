//go:build ee

/*
                  Kubermatic Enterprise Read-Only License
                         Version 1.0 ("KERO-1.0”)
                     Copyright © 2021 Kubermatic GmbH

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
	"fmt"
	"slices"
	"strings"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	clusterclient "k8c.io/kubermatic/v2/pkg/cluster/client"
	"k8c.io/kubermatic/v2/pkg/controller/util"
	predicateutil "k8c.io/kubermatic/v2/pkg/controller/util/predicate"
	kubelbresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources"
	kubelbclusterresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources/kubelb-cluster"
	kubelbseedresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources/seed-cluster"
	kubelbuserclusterresources "k8c.io/kubermatic/v2/pkg/ee/kubelb/resources/user-cluster"
	kuberneteshelper "k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/provider"
	kubernetesprovider "k8c.io/kubermatic/v2/pkg/provider/kubernetes"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/apiserver"
	"k8c.io/kubermatic/v2/pkg/resources/certificates/triple"
	kkpreconciling "k8c.io/kubermatic/v2/pkg/resources/reconciling"
	"k8c.io/kubermatic/v2/pkg/resources/reconciling/modifier"
	"k8c.io/kubermatic/v2/pkg/util/workerlabel"
	"k8c.io/kubermatic/v2/pkg/version/kubermatic"
	"k8c.io/reconciler/pkg/reconciling"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	kerrors "k8s.io/apimachinery/pkg/util/errors"
	kubernetesjson "k8s.io/apimachinery/pkg/util/json"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	ControllerName                = "kkp-kubelb-controller"
	dataPlaneFieldManager         = ControllerName + "-data-plane"
	CleanupFinalizer              = "kubermatic.k8c.io/cleanup-kubelb-ccm"
	kubeLBCCMKubeconfigSecretName = "kubelb-ccm-kubeconfig"
	kubeconfigSecretKey           = "kubelb"
	healthCheckPeriod             = 5 * time.Second
)

// UserClusterClientProvider provides functionality to get a user cluster client.
type UserClusterClientProvider interface {
	GetClient(ctx context.Context, c *kubermaticv1.Cluster, options ...clusterclient.ConfigOption) (ctrlruntimeclient.Client, error)
}

type reconciler struct {
	ctrlruntimeclient.Client

	workerName                    string
	recorder                      events.EventRecorder
	seedGetter                    provider.SeedGetter
	projectsGetter                provider.ProjectsGetter
	userClusterConnectionProvider UserClusterClientProvider
	log                           *zap.SugaredLogger
	overwriteRegistry             string
	versions                      kubermatic.Versions
	configGetter                  provider.KubermaticConfigurationGetter
}

func Add(mgr manager.Manager, numWorkers int, workerName string, overwriteRegistry string, seedGetter provider.SeedGetter, projectsGetter provider.ProjectsGetter, userClusterConnectionProvider UserClusterClientProvider, log *zap.SugaredLogger, versions kubermatic.Versions, configGetter provider.KubermaticConfigurationGetter) error {
	reconciler := &reconciler{
		Client:                        mgr.GetClient(),
		workerName:                    workerName,
		recorder:                      mgr.GetEventRecorder(ControllerName),
		seedGetter:                    seedGetter,
		projectsGetter:                projectsGetter,
		userClusterConnectionProvider: userClusterConnectionProvider,
		log:                           log,
		versions:                      versions,
		overwriteRegistry:             overwriteRegistry,
		configGetter:                  configGetter,
	}

	clusterIsAlive := predicateutil.Factory(func(o ctrlruntimeclient.Object) bool {
		cluster := o.(*kubermaticv1.Cluster)
		// Only watch clusters that are in a state where they can be reconciled.
		return !cluster.Spec.Pause && cluster.Status.NamespaceName != ""
	})

	_, err := builder.ControllerManagedBy(mgr).
		Named(ControllerName).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: numWorkers,
		}).
		For(&kubermaticv1.Cluster{}, builder.WithPredicates(workerlabel.Predicate(workerName), clusterIsAlive)).
		Watches(&kubermaticv1.Project{}, reconciler.enqueueClustersForProject(), builder.WithPredicates(projectDefaultsChangedPredicate())).
		Watches(&kubermaticv1.Seed{}, reconciler.enqueueClustersForSeed(), builder.WithPredicates(datacenterSettingsChangedPredicate())).
		// A new cluster CA requires a new serving certificate for the CCM webhook.
		Watches(&corev1.Secret{}, reconciler.enqueueClusterForSecret(), builder.WithPredicates(predicateutil.ByName(resources.CASecretName, kubelbresources.WebhookServingCertSecretName))).
		Build(reconciler)

	return err
}

func (r *reconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	log := r.log.With("cluster", request.Name)
	log.Debug("Reconciling")

	cluster := &kubermaticv1.Cluster{}
	if err := r.Get(ctx, request.NamespacedName, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, err
	}

	// Resource is marked for deletion.
	if cluster.DeletionTimestamp != nil {
		if kuberneteshelper.HasFinalizer(cluster, CleanupFinalizer) {
			log.Debug("Cleaning up kubeLB resources")
			return reconcile.Result{}, r.handleKubeLBCleanup(ctx, cluster)
		}
		// Finalizer doesn't exist so clean up is already done.
		return reconcile.Result{}, nil
	}

	// Kubelb was disabled after it was enabled. Clean up resources.
	if kuberneteshelper.HasFinalizer(cluster, CleanupFinalizer) && !cluster.Spec.IsKubeLBEnabled() {
		log.Debug("Cleaning up kubeLB resources")
		return reconcile.Result{}, r.handleKubeLBCleanup(ctx, cluster)
	}

	// Kubelb is disabled. Nothing to do.
	if !cluster.Spec.IsKubeLBEnabled() {
		return reconcile.Result{}, nil
	}

	if cluster.Status.NamespaceName == "" {
		log.Debug("Skipping cluster reconciling because it has no namespace yet")
		return reconcile.Result{RequeueAfter: healthCheckPeriod}, nil
	}

	if cluster.Status.ExtendedHealth.Apiserver != kubermaticv1.HealthStatusUp {
		log.Debugf("API server is not running, trying again in %v", healthCheckPeriod)
		return reconcile.Result{RequeueAfter: healthCheckPeriod}, nil
	}

	// Add a wrapping here so we can emit an event on error
	result, err := util.ClusterReconcileWrapper(
		ctx,
		r.Client,
		r.workerName,
		cluster,
		r.versions,
		kubermaticv1.ClusterConditionKubeLBControllerReconcilingSuccess,
		func() (*reconcile.Result, error) {
			return r.reconcile(ctx, cluster)
		},
	)

	if result == nil || err != nil {
		result = &reconcile.Result{}
	}

	if err != nil {
		r.recorder.Eventf(cluster, nil, corev1.EventTypeWarning, "ReconcilingError", "Reconciling", err.Error())
	}

	return *result, err
}

func (r *reconciler) reconcile(ctx context.Context, cluster *kubermaticv1.Cluster) (*reconcile.Result, error) {
	// Ensure that kubeLB management cluster kubeconfig exists. If it doesn't, we can't continue.
	seed, err := r.seedGetter()
	if err != nil {
		return nil, err
	}

	// Ensure that cluster related project can be fetched to use default tenant configuration if specified
	projects, err := r.projectsGetter()
	if err != nil {
		return nil, err
	}

	// We need to get the project name from cluster labels
	clusterLabels := cluster.GetLabels()
	if clusterLabels == nil {
		return nil, fmt.Errorf("couldn't find project due to empty labels for cluster %q", cluster.Name)
	}

	projectName := clusterLabels[kubermaticv1.ProjectIDLabelKey]
	project, projectFound := projects[projectName]
	if !projectFound {
		return nil, fmt.Errorf("couldn't find project %q for cluster %q", projectName, cluster.Name)
	}

	datacenter, found := seed.Spec.Datacenters[cluster.Spec.Cloud.DatacenterName]
	if !found {
		return nil, fmt.Errorf("couldn't find datacenter %q for cluster %q", cluster.Spec.Cloud.DatacenterName, cluster.Name)
	}

	// Get kubeLB management cluster client.
	kubeLBManagementClient, kubeLBManagementKubeConfig, err := r.getKubeLBManagementClusterClient(ctx, seed, datacenter)
	if err != nil {
		return nil, err
	}

	// At this point we have a client for the kubelb management cluster. We can now process the cluster.
	// Add finalizer to the cluster. We only add finalizer to the cluster if/when the kubeconfig for the
	// kubelb management cluster is configured.
	if !kuberneteshelper.HasFinalizer(cluster, CleanupFinalizer) {
		if err := kuberneteshelper.TryAddFinalizer(ctx, r, cluster, CleanupFinalizer); err != nil {
			return nil, fmt.Errorf("failed to set %q finalizer: %w", CleanupFinalizer, err)
		}
	}

	// This does not need the management cluster, so the webhook can be turned off while that cluster is down.
	if err := r.reconcileWebhookResources(ctx, cluster, datacenter); err != nil {
		return nil, err
	}

	return r.reconcileKubeLBResources(ctx, kubeLBManagementClient, kubeLBManagementKubeConfig, cluster, datacenter, project.Spec.DefaultTenantSpec)
}

// reconcileWebhookResources manages everything in the cluster namespace that the CCM webhook needs, except for
// the CCM Deployment.
func (r *reconciler) reconcileWebhookResources(ctx context.Context, cluster *kubermaticv1.Cluster, dc kubermaticv1.Datacenter) error {
	namespace := cluster.Status.NamespaceName

	failurePolicy, enabled := kubelbresources.WebhookFailurePolicy(cluster.Spec.KubeLB, dc.Spec.KubeLB)
	if !enabled {
		return r.ensureSeedClusterResourcesAreRemoved(ctx, kubelbseedresources.WebhookResourcesForDeletion(namespace))
	}

	if err := reconciling.ReconcileServices(ctx, []reconciling.NamedServiceReconcilerFactory{
		kubelbseedresources.WebhookServiceReconciler(),
	}, namespace, r.Client); err != nil {
		return fmt.Errorf("failed to reconcile webhook service: %w", err)
	}

	networkPolicyReconcilers := []reconciling.NamedNetworkPolicyReconcilerFactory{
		kubelbseedresources.WebhookNetworkPolicyReconciler(),
	}
	denyAll, err := r.apiserverEgressDenied(ctx, cluster)
	if err != nil {
		return err
	}
	if denyAll {
		networkPolicyReconcilers = append(networkPolicyReconcilers, apiserver.KubeLBWebhookAllowReconciler())
	}
	if err := reconciling.ReconcileNetworkPolicies(ctx, networkPolicyReconcilers, namespace, r.Client); err != nil {
		return fmt.Errorf("failed to reconcile webhook network policies: %w", err)
	}

	// The Secret comes last, because it makes the user-cluster-controller-manager register the webhook.
	caGetter := func() (*triple.KeyPair, error) {
		return resources.GetClusterRootCA(ctx, namespace, r.Client)
	}
	if err := reconciling.ReconcileSecrets(ctx, []reconciling.NamedSecretReconcilerFactory{
		kubelbseedresources.WebhookServingCertSecretReconciler(cluster, caGetter, failurePolicy),
	}, namespace, r.Client); err != nil {
		return fmt.Errorf("failed to reconcile webhook serving certificate: %w", err)
	}

	return nil
}

// apiserverEgressDenied reports whether the apiserver needs an allow policy to reach the CCM webhook. The feature
// alone does not tell, because KKP keeps the deny-all policy when the feature is turned off. Without the deny-all
// policy, an allow policy must not be created, as it would block all other egress of the apiserver.
func (r *reconciler) apiserverEgressDenied(ctx context.Context, cluster *kubermaticv1.Cluster) (bool, error) {
	if cluster.Spec.Features[kubermaticv1.ApiserverNetworkPolicy] {
		return true, nil
	}

	key := types.NamespacedName{Namespace: cluster.Status.NamespaceName, Name: resources.NetworkPolicyDefaultDenyAllEgress}
	if err := r.Get(ctx, key, &networkingv1.NetworkPolicy{}); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("failed to get network policy %q: %w", key.Name, err)
	}
	return true, nil
}

func (r *reconciler) reconcileKubeLBResources(ctx context.Context, kubeLBManagementClient ctrlruntimeclient.Client, kubeLBManagementKubeConfig []byte, cluster *kubermaticv1.Cluster, datacenter kubermaticv1.Datacenter, defaultTenantSpec *runtime.RawExtension) (*reconcile.Result, error) {
	// Register new Tenants before waiting for their credentials. For an existing
	// live Tenant, a defaults error must not block CCM maintenance.
	existingUsable, tenantErr := r.createOrUpdateKubeLBManagementClusterResources(ctx, kubeLBManagementClient, cluster, defaultTenantSpec)
	if tenantErr != nil && !existingUsable {
		return nil, tenantErr
	}

	// Create/update required resources in user cluster.
	if err := r.createOrUpdateKubeLBUserClusterResources(ctx, cluster, datacenter); err != nil {
		return nil, kerrors.NewAggregate([]error{tenantErr, err})
	}

	// Create/update required resources in user cluster namespace in seed.
	result, err := r.createOrUpdateKubeLBSeedClusterResources(ctx, cluster, kubeLBManagementClient, kubeLBManagementKubeConfig, datacenter)
	return result, kerrors.NewAggregate([]error{tenantErr, err})
}

// createOrUpdateKubeLBManagementClusterResources reports whether an existing,
// nonterminating Tenant permits CCM maintenance when updating its defaults fails.
func (r *reconciler) createOrUpdateKubeLBManagementClusterResources(ctx context.Context, client ctrlruntimeclient.Client, cluster *kubermaticv1.Cluster, defaultTenantSpec *runtime.RawExtension) (bool, error) {
	existing := &unstructured.Unstructured{}
	existing.SetGroupVersionKind(kubelbclusterresources.KubelbTenantGVK)
	existing.SetName(cluster.Name)
	existingUsable := false
	if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(existing), existing); err != nil {
		if !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("failed to get tenant %q: %w", cluster.Name, err)
		}
	} else {
		if !existing.GetDeletionTimestamp().IsZero() {
			return false, fmt.Errorf("tenant %q is still terminating", cluster.Name)
		}
		existingUsable = true
	}

	tenant, err := kubelbclusterresources.Tenant(cluster, defaultTenantSpec)
	if err != nil {
		return existingUsable, err
	}
	if existingUsable {
		// Adopt legacy ownership only for fields explicitly desired now.
		// Omitted legacy fields may be API defaults and must be preserved.
		patch, err := kubelbclusterresources.TenantManagedFieldsMigrationPatch(existing, tenant, ControllerName)
		if err != nil {
			return true, fmt.Errorf("failed to migrate tenant %q field ownership: %w", tenant.GetName(), err)
		}
		if patch != nil {
			if err := client.Patch(ctx, existing, ctrlruntimeclient.RawPatch(types.JSONPatchType, patch)); err != nil {
				return true, fmt.Errorf("failed to migrate tenant %q field ownership: %w", tenant.GetName(), err)
			}
		}
	}

	if existingUsable {
		if err := enforceManagedDataPlane(ctx, client, existing); err != nil {
			return true, err
		}
	}

	// Standard Create/Update reconcilers do not detect field ownership conflicts.
	// Apply only project defaults and KKP labels. Omitted fields owned only
	// by this apply manager are removed; other managers' fields remain. A
	// conflicting administrator edit is reported through the reconciliation
	// condition instead of being overwritten with ForceOwnership.
	err = client.Apply(ctx, ctrlruntimeclient.ApplyConfigurationFromUnstructured(tenant), ctrlruntimeclient.FieldOwner(ControllerName))
	if isTenantDataPlaneUnsupported(err) {
		r.log.Infow("KubeLB Tenant CRD has no spec.dataPlane; upgrade the KubeLB CRDs", "tenant", tenant.GetName())
		removeTenantDataPlane(tenant)
		err = client.Apply(ctx, ctrlruntimeclient.ApplyConfigurationFromUnstructured(tenant), ctrlruntimeclient.FieldOwner(ControllerName))
	}
	if err != nil {
		return existingUsable, fmt.Errorf("failed to apply project defaults to tenant %q: %w", tenant.GetName(), err)
	}
	return existingUsable, nil
}

// isTenantDataPlaneUnsupported reports whether an apply failed because the
// management cluster has a Tenant CRD from before KubeLB v1.6. Server-side
// apply rejects unknown fields instead of pruning them. The error has no typed
// reason and KKP cannot read CRDs in the management cluster, so only the
// message identifies this case.
func isTenantDataPlaneUnsupported(err error) bool {
	return err != nil && strings.Contains(err.Error(), ".spec.dataPlane: field not declared in schema")
}

// removeTenantDataPlane turns the desired Tenant back into the request that
// KKP sent before spec.dataPlane existed.
func removeTenantDataPlane(tenant *unstructured.Unstructured) {
	unstructured.RemoveNestedField(tenant.Object, "spec", "dataPlane")
	if spec, ok := tenant.Object["spec"].(map[string]any); ok && len(spec) == 0 {
		delete(tenant.Object, "spec")
	}
}

// enforceManagedDataPlane takes spec.dataPlane over from any other field
// manager when an existing Tenant has a value other than Managed. Unlike the
// other Tenant fields, KKP always decides the data plane class. The forced
// apply carries only this field, so administrator settings elsewhere in the
// Tenant keep the no-force conflict behaviour of the main apply.
func enforceManagedDataPlane(ctx context.Context, client ctrlruntimeclient.Client, existing *unstructured.Unstructured) error {
	current, found, err := unstructured.NestedString(existing.Object, "spec", "dataPlane")
	if err != nil {
		return fmt.Errorf("failed to read data plane of tenant %q: %w", existing.GetName(), err)
	}
	// an unset field never conflicts, and the main apply sets it.
	if !found || current == kubelbclusterresources.TenantDataPlaneManaged {
		return nil
	}

	dataPlane := &unstructured.Unstructured{}
	dataPlane.SetGroupVersionKind(kubelbclusterresources.KubelbTenantGVK)
	dataPlane.SetName(existing.GetName())
	if err := unstructured.SetNestedField(dataPlane.Object, kubelbclusterresources.TenantDataPlaneManaged, "spec", "dataPlane"); err != nil {
		return err
	}
	if err := client.Apply(ctx, ctrlruntimeclient.ApplyConfigurationFromUnstructured(dataPlane), ctrlruntimeclient.FieldOwner(dataPlaneFieldManager), ctrlruntimeclient.ForceOwnership); err != nil {
		return fmt.Errorf("failed to set data plane of tenant %q to %s: %w", existing.GetName(), kubelbclusterresources.TenantDataPlaneManaged, err)
	}
	return nil
}

func (r *reconciler) createOrUpdateKubeLBUserClusterResources(ctx context.Context, cluster *kubermaticv1.Cluster, dc kubermaticv1.Datacenter) error {
	userClusterClient, err := r.userClusterConnectionProvider.GetClient(ctx, cluster)
	if err != nil {
		return fmt.Errorf("failed to get user cluster client: %w", err)
	}

	// Create RBAC for the user cluster.
	roleReconciler := []reconciling.NamedRoleReconcilerFactory{
		kubelbuserclusterresources.KubeSystemRoleReconciler(),
	}

	if err := reconciling.ReconcileRoles(ctx, roleReconciler, metav1.NamespaceSystem, userClusterClient); err != nil {
		return fmt.Errorf("failed to reconcile role: %w", err)
	}

	clusterRoleReconciler := []reconciling.NamedClusterRoleReconcilerFactory{
		kubelbuserclusterresources.ClusterRoleReconciler(dc, cluster),
	}

	if err := reconciling.ReconcileClusterRoles(ctx, clusterRoleReconciler, "", userClusterClient); err != nil {
		return fmt.Errorf("failed to reconcile cluster role: %w", err)
	}

	roleBindingReconciler := []reconciling.NamedRoleBindingReconcilerFactory{
		kubelbuserclusterresources.KubeSystemRoleBindingReconciler(),
	}

	if err := reconciling.ReconcileRoleBindings(ctx, roleBindingReconciler, metav1.NamespaceSystem, userClusterClient); err != nil {
		return fmt.Errorf("failed to reconcile role binding: %w", err)
	}

	clusterRoleBindingReconciler := []reconciling.NamedClusterRoleBindingReconcilerFactory{
		kubelbuserclusterresources.ClusterRoleBindingReconciler(),
	}

	if err := reconciling.ReconcileClusterRoleBindings(ctx, clusterRoleBindingReconciler, "", userClusterClient); err != nil {
		return fmt.Errorf("failed to reconcile cluster role binding: %w", err)
	}

	crdReconciler := []kkpreconciling.NamedCustomResourceDefinitionReconcilerFactory{
		kubelbuserclusterresources.SyncSecretCRDReconciler(),
		kubelbuserclusterresources.TenantWAFPolicyCRDReconciler(),
	}

	if err := kkpreconciling.ReconcileCustomResourceDefinitions(ctx, crdReconciler, "", userClusterClient); err != nil {
		return fmt.Errorf("failed to reconcile CustomResourceDefinitions: %w", err)
	}

	return nil
}

func (r *reconciler) createOrUpdateKubeLBSeedClusterResources(ctx context.Context, cluster *kubermaticv1.Cluster, kubeLBManagementClient ctrlruntimeclient.Client, kubeLBManagementKubeConfig []byte, dc kubermaticv1.Datacenter) (*reconcile.Result, error) {
	seedNamespace := cluster.Status.NamespaceName
	tenantNamespace := fmt.Sprintf(kubelbresources.TenantNamespacePattern, cluster.Name)

	// Generate kubeconfig secret.
	kubelbKubeconfigSecret := &corev1.Secret{}
	err := kubeLBManagementClient.Get(ctx, types.NamespacedName{Name: kubeLBCCMKubeconfigSecretName, Namespace: tenantNamespace}, kubelbKubeconfigSecret)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get kubeLB kubeconfig secret: %w", err)
		}
		// KubeLB manager will create the secret eventually, so we requeue after 15 seconds.
		return &reconcile.Result{RequeueAfter: 15 * time.Second}, nil
	}

	tenantKubeconfig, err := normalizeTenantKubeconfig(kubelbKubeconfigSecret.Data[kubeconfigSecretKey], kubeLBManagementKubeConfig)
	if err != nil {
		return nil, fmt.Errorf("failed to normalize tenant kubeconfig: %w", err)
	}

	secretReconcilers := []reconciling.NamedSecretReconcilerFactory{
		kubelbseedresources.TenantKubeconfigSecretReconciler(string(tenantKubeconfig)),
	}

	// Create kubeconfig secret in the user cluster namespace.
	if err := reconciling.ReconcileSecrets(ctx, secretReconcilers, seedNamespace, r.Client); err != nil {
		return nil, fmt.Errorf("failed to reconcile kubeLB tenant kubeconfig secret: %w", err)
	}

	// Create RBAC for the user cluster.
	saReconcilers := []reconciling.NamedServiceAccountReconcilerFactory{
		kubelbseedresources.ServiceAccountReconciler(),
	}

	if err := reconciling.ReconcileServiceAccounts(ctx, saReconcilers, seedNamespace, r.Client); err != nil {
		return nil, fmt.Errorf("failed to reconcile service account: %w", err)
	}

	cfg, err := r.configGetter(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get KubermaticConfiguration: %w", err)
	}

	supportsFailureDomainZoneAntiAffinity, err := resources.SupportsFailureDomainZoneAntiAffinity(ctx, r)
	if err != nil {
		return nil, fmt.Errorf("failed to determine if failure domain zone anti-affinity is supported: %w", err)
	}

	// Create/update kubeLB deployment.
	modifiers := []reconciling.ObjectModifier{
		modifier.RelatedRevisionsLabels(ctx, r),
		modifier.ControlplaneComponent(cluster),
	}
	deploymentReconcilers := []reconciling.NamedDeploymentReconcilerFactory{
		kubelbseedresources.DeploymentReconciler(kubelbseedresources.NewKubeLBData(ctx, cluster, r, r.overwriteRegistry, dc, cfg.Spec.UserCluster.KubeLB, supportsFailureDomainZoneAntiAffinity)),
	}
	if err := reconciling.ReconcileDeployments(ctx, deploymentReconcilers, seedNamespace, r.Client, modifiers...); err != nil {
		return nil, fmt.Errorf("failed to reconcile the Deployments: %w", err)
	}

	return nil, nil
}

func (r *reconciler) getKubeLBManagementClusterClient(ctx context.Context, seed *kubermaticv1.Seed, dc kubermaticv1.Datacenter) (ctrlruntimeclient.Client, []byte, error) {
	kubeLBManagerKubeconfig, err := getKubeLBKubeconfigSecret(ctx, r.Client, seed, dc)
	if err != nil {
		return nil, nil, err
	}

	kubeconfigValue := kubeLBManagerKubeconfig.Data[resources.KubeconfigSecretKey]
	if len(kubeconfigValue) == 0 {
		return nil, nil, fmt.Errorf("no kubeconfig found")
	}

	kubeconfig, err := clientcmd.Load(kubeconfigValue)
	if err != nil {
		return nil, nil, fmt.Errorf("failed to parse kubeconfig: %w", err)
	}
	cfg, err := clientcmd.NewInteractiveClientConfig(*kubeconfig, "", nil, nil, nil).ClientConfig()
	if err != nil {
		return nil, nil, fmt.Errorf("failed to load kubeconfig: %w", err)
	}
	client, err := ctrlruntimeclient.New(cfg, ctrlruntimeclient.Options{})
	return client, kubeconfigValue, err
}

func getKubeLBKubeconfigSecret(ctx context.Context, client ctrlruntimeclient.Client, seed *kubermaticv1.Seed, dc kubermaticv1.Datacenter) (*corev1.Secret, error) {
	var name, namespace string

	switch {
	case dc.Spec.KubeLB != nil && dc.Spec.KubeLB.Kubeconfig.Name != "":
		name = dc.Spec.KubeLB.Kubeconfig.Name
		namespace = dc.Spec.KubeLB.Kubeconfig.Namespace
	case seed.Spec.KubeLB != nil && seed.Spec.KubeLB.Kubeconfig.Name != "":
		name = seed.Spec.KubeLB.Kubeconfig.Name
		namespace = seed.Spec.KubeLB.Kubeconfig.Namespace
	default:
		return nil, fmt.Errorf("kubeLB management kubeconfig not found")
	}

	secret := &corev1.Secret{}
	resourceName := types.NamespacedName{
		Namespace: namespace,
		Name:      name,
	}
	if resourceName.Namespace == "" {
		resourceName.Namespace = seed.Namespace
	}
	if err := client.Get(ctx, resourceName, secret); err != nil {
		return nil, fmt.Errorf("failed to get kubeconfig secret %q: %w", resourceName.String(), err)
	}

	return secret, nil
}

// normalizeTenantKubeconfig is responsible for updating the API server and CA certificate in tenant kubeconfig.
// The tenant kubeconfig is generated by the KubeLB manager running inside the management cluster(using in-cluster kubeconfig). It's quite common that outside of that cluster,
// either DNS or IP forwarding is being used to access the API server of the management cluster. In that case, we need to replace the server URL
// and CA data in the tenant kubeconfig with the one from the management kubeconfig that has been provided to KKP in the seed resource.
func normalizeTenantKubeconfig(tenantKubeconfig, managementKubeconfig []byte) ([]byte, error) {
	managementCfg, err := clientcmd.Load(managementKubeconfig)
	if err != nil {
		return nil, fmt.Errorf("failed to load management cluster kubeconfig: %w", err)
	}

	tenantCfg, err := clientcmd.Load(tenantKubeconfig)
	if err != nil {
		return nil, fmt.Errorf("failed to load tenant cluster kubeconfig: %w", err)
	}

	// Get the first cluster from the kubeconfig.
	serverURL := ""
	var caCertificate []byte
	for _, cluster := range managementCfg.Clusters {
		serverURL = cluster.Server
		caCertificate = cluster.CertificateAuthorityData
		break
	}

	// Update the clusters in the tenant kubeconfig with the server URL and CA data from the management kubeconfig.
	// NOTE: Tenant kubeconfig is generated by KubeLB manager and we will never have multiple clusters here. But just for brevity sake, we are updating all clusters.
	for i := range tenantCfg.Clusters {
		tenantCfg.Clusters[i].Server = serverURL
		tenantCfg.Clusters[i].CertificateAuthorityData = caCertificate
	}

	return clientcmd.Write(*tenantCfg)
}

func (r *reconciler) enqueueClustersForProject() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj ctrlruntimeclient.Object) []reconcile.Request {
		project, ok := obj.(*kubermaticv1.Project)
		if !ok || project == nil || !project.DeletionTimestamp.IsZero() {
			return nil
		}

		clusters := &kubermaticv1.ClusterList{}
		if err := r.List(ctx, clusters, ctrlruntimeclient.MatchingLabels{kubermaticv1.ProjectIDLabelKey: project.Name}); err != nil {
			// Mapping handlers cannot retry failed reads. A later Project or Cluster
			// event must enqueue the affected clusters again.
			utilruntime.HandleError(fmt.Errorf("failed to list clusters for KubeLB project %q: %w", project.Name, err))
			return nil
		}

		return r.requestsForClusters(clusters.Items)
	})
}

// requestsForClusters drops all clusters that must not be reconciled. Mapped requests bypass the predicates
// on the Cluster watch.
func (r *reconciler) requestsForClusters(clusters []kubermaticv1.Cluster) []reconcile.Request {
	var requests []reconcile.Request
	for _, cluster := range clusters {
		if cluster.Labels[kubermaticv1.WorkerNameLabelKey] != r.workerName ||
			cluster.Spec.Pause || cluster.Status.NamespaceName == "" ||
			!cluster.DeletionTimestamp.IsZero() || !cluster.Spec.IsKubeLBEnabled() {
			continue
		}
		requests = append(requests, reconcile.Request{NamespacedName: ctrlruntimeclient.ObjectKeyFromObject(&cluster)})
	}
	return requests
}

func (r *reconciler) enqueueClustersForSeed() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj ctrlruntimeclient.Object) []reconcile.Request {
		clusters := &kubermaticv1.ClusterList{}
		if err := r.List(ctx, clusters); err != nil {
			utilruntime.HandleError(fmt.Errorf("failed to list clusters for KubeLB seed %q: %w", obj.GetName(), err))
			return nil
		}

		datacenters := obj.(*kubermaticv1.Seed).Spec.Datacenters
		return r.requestsForClusters(slices.DeleteFunc(clusters.Items, func(cluster kubermaticv1.Cluster) bool {
			_, found := datacenters[cluster.Spec.Cloud.DatacenterName]
			return !found
		}))
	})
}

func (r *reconciler) enqueueClusterForSecret() handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, obj ctrlruntimeclient.Object) []reconcile.Request {
		cluster, err := kubernetesprovider.ClusterFromNamespace(ctx, r, obj.GetNamespace())
		if err != nil {
			utilruntime.HandleError(fmt.Errorf("failed to find cluster for KubeLB secret in namespace %q: %w", obj.GetNamespace(), err))
			return nil
		}
		if cluster == nil {
			return nil
		}
		return r.requestsForClusters([]kubermaticv1.Cluster{*cluster})
	})
}

// datacenterSettingsChangedPredicate only lets Seed updates pass that change the KubeLB settings of a datacenter.
func datacenterSettingsChangedPredicate() predicate.Predicate {
	return predicate.Funcs{
		// All clusters are reconciled on startup anyway.
		CreateFunc: func(event.CreateEvent) bool { return false },
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldDatacenters := e.ObjectOld.(*kubermaticv1.Seed).Spec.Datacenters
			for name, dc := range e.ObjectNew.(*kubermaticv1.Seed).Spec.Datacenters {
				if !apiequality.Semantic.DeepEqual(oldDatacenters[name].Spec.KubeLB, dc.Spec.KubeLB) {
					return true
				}
			}
			return false
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

func projectDefaultsChangedPredicate() predicate.Predicate {
	return predicate.Funcs{
		// Include initial informer events even when defaults are empty: defaults
		// may have been removed while this controller was stopped.
		CreateFunc: func(e event.CreateEvent) bool {
			project, ok := e.Object.(*kubermaticv1.Project)
			return ok && project != nil && project.DeletionTimestamp.IsZero()
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			oldProject, oldOK := e.ObjectOld.(*kubermaticv1.Project)
			newProject, newOK := e.ObjectNew.(*kubermaticv1.Project)
			return oldOK && newOK && oldProject != nil && newProject != nil && newProject.DeletionTimestamp.IsZero() &&
				!projectDefaultTenantSpecsEqual(oldProject.Spec.DefaultTenantSpec, newProject.Spec.DefaultTenantSpec)
		},
		DeleteFunc:  func(event.DeleteEvent) bool { return false },
		GenericFunc: func(event.GenericEvent) bool { return false },
	}
}

func projectDefaultTenantSpecsEqual(oldSpec, newSpec *runtime.RawExtension) bool {
	if apiequality.Semantic.DeepEqual(oldSpec, newSpec) {
		return true
	}
	if oldSpec == nil || newSpec == nil {
		return false
	}

	// Formatting and object-key order do not change the desired Tenant spec.
	// Preserve integer values when decoding so large numbers compare correctly.
	var oldValue, newValue any
	if err := kubernetesjson.Unmarshal(oldSpec.Raw, &oldValue); err != nil {
		return false
	}
	if err := kubernetesjson.Unmarshal(newSpec.Raw, &newValue); err != nil {
		return false
	}
	return apiequality.Semantic.DeepEqual(oldValue, newValue)
}
