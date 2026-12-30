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

package seedcomponents

import (
	"context"
	"fmt"
	"slices"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	predicateutil "k8c.io/kubermatic/v2/pkg/controller/util/predicate"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"
	"k8c.io/kubermatic/v2/pkg/provider"
	"k8c.io/kubermatic/v2/pkg/util/workerlabel"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apiextensions-apiserver/pkg/apihelpers"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

const (
	ControllerName = "kkp-seed-component-controller"

	// CleanupFinalizer is set on the Seed on the master cluster as long as a component is installed.
	CleanupFinalizer = "kubermatic.k8c.io/cleanup-seed-components"
)

// Add creates the controller in masterManager. The operatorManager must be the manager that configGetter
// reads from: the masterManager from the seed lifecycle controller uses different caches for events and for
// reads, so a reconciliation could miss the change that caused it.
func Add(
	masterManager manager.Manager,
	operatorManager manager.Manager,
	seedManagers map[string]manager.Manager,
	log *zap.SugaredLogger,
	namespace string,
	chartsDirectory string,
	configGetter provider.KubermaticConfigurationGetter,
	numWorkers int,
	workerName string,
	components ...Component,
) error {
	r := &reconciler{
		log:             log.Named(ControllerName),
		masterClient:    operatorManager.GetClient(),
		seeds:           map[string]*seedCluster{},
		configGetter:    configGetter,
		chartsDirectory: chartsDirectory,
		workerName:      workerName,
		components:      components,
	}

	masterCache := operatorManager.GetCache()
	inNamespace := predicateutil.ByNamespace(namespace)
	hasWorkerName := workerlabel.Predicate(workerName)

	bldr := builder.ControllerManagedBy(masterManager).
		Named(ControllerName).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: numWorkers,
		}).
		WatchesRawSource(source.Kind[ctrlruntimeclient.Object](masterCache, &kubermaticv1.Seed{}, &handler.EnqueueRequestForObject{}, inNamespace, hasWorkerName)).
		WatchesRawSource(source.Kind[ctrlruntimeclient.Object](masterCache, &kubermaticv1.KubermaticConfiguration{}, r.enqueueSeeds(func(context.Context, ctrlruntimeclient.Object, *kubermaticv1.Seed) bool {
			return true
		}), inNamespace, hasWorkerName)).
		WatchesRawSource(source.Kind[ctrlruntimeclient.Object](masterCache, &corev1.Secret{}, r.enqueueSeeds(r.usesSecret), inNamespace)).
		WatchesRawSource(source.Kind[ctrlruntimeclient.Object](masterCache, &corev1.ConfigMap{}, r.enqueueSeeds(r.usesConfigMap), inNamespace))

	for seedName, seedManager := range seedManagers {
		discoveryClient, err := discovery.NewDiscoveryClientForConfigAndClient(seedManager.GetConfig(), seedManager.GetHTTPClient())
		if err != nil {
			return fmt.Errorf("failed to create discovery client for Seed %s: %w", seedName, err)
		}

		r.seeds[seedName] = &seedCluster{
			manager:   seedManager,
			client:    seedManager.GetClient(),
			discovery: discoveryClient,
			enqueue: handler.EnqueueRequestsFromMapFunc(func(context.Context, ctrlruntimeclient.Object) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: types.NamespacedName{Namespace: namespace, Name: seedName}}}
			}),
			watched: map[kubermaticv1.SeedComponentName]struct{}{},
		}

		r.watchSeedCluster(bldr, r.seeds[seedName], namespace)
	}

	ctrl, err := bldr.Build(r)
	if err != nil {
		return err
	}
	r.controller = ctrl

	return nil
}

func (r *reconciler) watchSeedCluster(bldr *builder.Builder, cluster *seedCluster, namespace string) {
	seedCache := cluster.manager.GetCache()
	watch := func(object ctrlruntimeclient.Object, predicates ...predicate.Predicate) {
		bldr.WatchesRawSource(source.Kind(seedCache, object, cluster.enqueue, predicates...))
	}

	watch(&corev1.Secret{}, predicateutil.ByNamespace(namespace), predicateutil.Factory(manifest.IsManifest))

	inComponentNamespace := predicateutil.Factory(func(o ctrlruntimeclient.Object) bool {
		return slices.ContainsFunc(r.components, func(c Component) bool {
			return c.Namespace == o.GetNamespace()
		})
	})
	watch(&appsv1.Deployment{}, inComponentNamespace)
	watch(&appsv1.DaemonSet{}, inComponentNamespace)

	// a manifest of the customer can contain objects of any kind, and has to wait for their CRDs
	watch(&apiextensionsv1.CustomResourceDefinition{}, predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			return e.ObjectOld.GetGeneration() != e.ObjectNew.GetGeneration() || isEstablished(e.ObjectOld) != isEstablished(e.ObjectNew)
		},
	})
}

func isEstablished(crd ctrlruntimeclient.Object) bool {
	return apihelpers.IsCRDConditionTrue(crd.(*apiextensionsv1.CustomResourceDefinition), apiextensionsv1.Established)
}

// watchComponent starts the watches for the kinds from the CRDs of a component. These watches cannot be part
// of Add: a watch for a kind that does not exist never syncs, and this would stop the manager for all Seeds.
func (r *reconciler) watchComponent(cluster *seedCluster, component Component) error {
	if _, ok := cluster.watched[component.Name]; ok {
		return nil
	}

	for _, object := range component.WatchedKinds {
		gvk, err := cluster.client.GroupVersionKindFor(object)
		if err != nil {
			return fmt.Errorf("failed to determine kind of %T: %w", object, err)
		}
		if _, err := cluster.client.RESTMapper().RESTMapping(gvk.GroupKind(), gvk.Version); err != nil {
			return fmt.Errorf("failed to find %s on the Seed cluster: %w", gvk.Kind, err)
		}
	}

	relevant := predicate.Funcs{
		UpdateFunc: func(e event.UpdateEvent) bool {
			return component.Changed(e.ObjectOld, e.ObjectNew)
		},
	}

	for _, object := range component.WatchedKinds {
		if err := r.controller.Watch(source.Kind(cluster.manager.GetCache(), object, cluster.enqueue, relevant)); err != nil {
			return fmt.Errorf("failed to watch %T: %w", object, err)
		}
	}
	cluster.watched[component.Name] = struct{}{}

	return nil
}

// enqueueSeeds enqueues the Seeds that use the changed object.
func (r *reconciler) enqueueSeeds(uses func(context.Context, ctrlruntimeclient.Object, *kubermaticv1.Seed) bool) handler.EventHandler {
	return handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object ctrlruntimeclient.Object) []reconcile.Request {
		seeds := &kubermaticv1.SeedList{}
		if err := r.masterClient.List(ctx, seeds, ctrlruntimeclient.InNamespace(object.GetNamespace())); err != nil {
			utilruntime.HandleError(fmt.Errorf("failed to list Seeds: %w", err))
			return nil
		}

		var requests []reconcile.Request
		for _, seed := range seeds.Items {
			if r.isActive(&seed) && uses(ctx, object, &seed) {
				requests = append(requests, reconcile.Request{NamespacedName: ctrlruntimeclient.ObjectKeyFromObject(&seed)})
			}
		}

		return requests
	})
}

func (r *reconciler) usesSecret(_ context.Context, secret ctrlruntimeclient.Object, seed *kubermaticv1.Seed) bool {
	return slices.ContainsFunc(r.components, func(c Component) bool {
		return slices.Contains(allSecretNames(c, seed), secret.GetName())
	})
}

func (r *reconciler) usesConfigMap(ctx context.Context, configMap ctrlruntimeclient.Object, _ *kubermaticv1.Seed) bool {
	config, err := r.configGetter(ctx)
	if err != nil {
		utilruntime.HandleError(fmt.Errorf("failed to get KubermaticConfiguration: %w", err))
		return false
	}

	return config.Spec.CABundle.Name == configMap.GetName()
}
