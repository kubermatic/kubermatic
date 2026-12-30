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
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/operator/common"
	"k8c.io/kubermatic/v2/pkg/controller/util"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"
	"k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/provider"

	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	kerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/client-go/discovery"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

// seedCluster is the connection to one Seed cluster.
type seedCluster struct {
	manager   manager.Manager
	client    ctrlruntimeclient.Client
	discovery discovery.DiscoveryInterface
	enqueue   handler.EventHandler
	// watched are the components whose own kinds are already watched. It needs no lock, because a
	// Seed is never reconciled twice at the same time.
	watched map[kubermaticv1.SeedComponentName]struct{}
}

type reconciler struct {
	log             *zap.SugaredLogger
	masterClient    ctrlruntimeclient.Client
	seeds           map[string]*seedCluster
	configGetter    provider.KubermaticConfigurationGetter
	chartsDirectory string
	workerName      string
	components      []Component
	controller      controller.Controller
}

// Reconcile installs, upgrades or removes the components of one Seed.
func (r *reconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	log := r.log.With("seed", request.Name)
	log.Debug("Reconciling")

	seed := &kubermaticv1.Seed{}
	if err := r.masterClient.Get(ctx, request.NamespacedName, seed); err != nil {
		return reconcile.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}

	if !seed.Status.IsInitialized() {
		log.Debug("Seed has not yet been initialized, skipping")
		return reconcile.Result{}, nil
	}

	if seed.Labels[kubermaticv1.WorkerNameLabelKey] != r.workerName {
		return reconcile.Result{}, nil
	}

	if _, ok := seed.Annotations[common.SkipReconcilingAnnotation]; ok {
		log.Debug("Seed is marked as paused, skipping")
		return reconcile.Result{}, nil
	}

	// a new manager starts as soon as the kubeconfig of the Seed is available
	cluster, ok := r.seeds[seed.Name]
	if !ok {
		if seed.DeletionTimestamp != nil && kubernetes.HasFinalizer(seed, CleanupFinalizer) {
			err := errors.New("component cleanup is blocked until KKP can connect to the Seed again. Check the Seed kubeconfig")
			log.Warn(err)
			return reconcile.Result{}, r.reportBlockedCleanup(ctx, seed, err)
		}
		log.Debug("There is no connection to the Seed cluster yet, skipping")
		return reconcile.Result{}, nil
	}

	return reconcile.Result{}, r.reconcile(ctx, log, seed, cluster)
}

func (r *reconciler) reportBlockedCleanup(ctx context.Context, seed *kubermaticv1.Seed, cause error) error {
	return ctrlruntimeclient.IgnoreNotFound(util.UpdateSeedStatus(ctx, r.masterClient, seed.DeepCopy(), func(s *kubermaticv1.Seed) {
		for _, component := range r.components {
			if _, installed := s.Status.Components[component.Name]; installed || component.Enabled(s) {
				setCondition(s, component.ReadyCondition, cause)
			}
		}
	}))
}

// isActive returns true if a component is turned on, or if its removal is not finished.
func (r *reconciler) isActive(seed *kubermaticv1.Seed) bool {
	return kubernetes.HasFinalizer(seed, CleanupFinalizer) || slices.ContainsFunc(r.components, func(c Component) bool {
		return c.Enabled(seed)
	})
}

func (r *reconciler) reconcile(ctx context.Context, log *zap.SugaredLogger, seed *kubermaticv1.Seed, cluster *seedCluster) error {
	// wait for the Seed watch. TryAddFinalizer also succeeds when deletion has already started.
	if seed.DeletionTimestamp == nil && !kubernetes.HasFinalizer(seed, CleanupFinalizer) && r.isActive(seed) {
		return ctrlruntimeclient.IgnoreNotFound(kubernetes.TryAddFinalizer(ctx, r.masterClient, seed, CleanupFinalizer))
	}

	// read all inventories and requests before any component can take ownership
	ownership := manifest.NewOwnership()
	definitions := map[string][]*apiextensionsv1.CustomResourceDefinition{}
	plans := make([]componentPlan, len(r.components))
	var inventoryErr error
	for i, component := range r.components {
		p := &plans[i]
		p.component = component
		enabled := component.Enabled(seed) && seed.DeletionTimestamp == nil
		if !enabled && !kubernetes.HasFinalizer(seed, CleanupFinalizer) {
			continue
		}
		p.saved, p.err = manifest.List(ctx, cluster.client, string(component.Name), seed.Namespace, enabled)
		if p.err != nil {
			if len(p.saved) == 0 {
				if seed.DeletionTimestamp != nil {
					err := errors.New("component cleanup is blocked because KKP cannot list manifest Secrets on the Seed. Check API access")
					return kerrors.NewAggregate([]error{err, r.reportBlockedCleanup(ctx, seed, err)})
				}
				inventoryErr = p.err
			}
		} else if err := r.watchComponent(cluster, component); err != nil && !meta.IsNoMatchError(err) {
			p.err = err
		} else if enabled {
			p.err = r.prepare(ctx, seed, cluster, p)
		}
		ownership.Add(manifest.Owner(component.Name), p.saved, p.objects)
		for _, crd := range p.crds {
			definitions[crd.Name] = append(definitions[crd.Name], crd)
		}
	}

	// decide all claims before cleanup can delete a retained object
	for i := range plans {
		p := &plans[i]
		if p.wanted == nil || p.err != nil {
			continue
		}
		if inventoryErr != nil {
			p.err = inventoryErr
			continue
		}
		if err := p.checkSharedCRDs(definitions); err != nil {
			p.err = err
			continue
		}
		conflict, err := ownership.Conflict(ctx, cluster.client, manifest.Owner(p.component.Name), p.objects)
		if err != nil {
			p.err = err
		} else if conflict != "" {
			p.err = &NotReadyError{Reason: ReasonResourceOwnershipConflict, Message: conflict}
		}
	}

	var errs []error
	inUse := false
	for i := range plans {
		p := &plans[i]
		component := p.component
		componentInUse, err := r.reconcileComponent(ctx, log.With("component", component.Name), seed, cluster, p)
		if err != nil {
			errs = append(errs, fmt.Errorf("failed to reconcile %s: %w", component.Name, err))
		}
		inUse = inUse || componentInUse
	}

	if len(errs) == 0 && !inUse && kubernetes.HasFinalizer(seed, CleanupFinalizer) {
		// with an old cache, a deleted Seed can already be gone
		return ctrlruntimeclient.IgnoreNotFound(kubernetes.TryRemoveFinalizer(ctx, r.masterClient, seed.DeepCopy(), CleanupFinalizer))
	}

	return kerrors.NewAggregate(errs)
}

// componentStatus collects the changes of a status. It does not start with the status from the Seed: a Seed from
// the cache can be old, and the controller would then write old values back.
type componentStatus struct {
	changes []func(*kubermaticv1.SeedComponentStatus)
}

func (s *componentStatus) change(change func(*kubermaticv1.SeedComponentStatus)) {
	s.changes = append(s.changes, change)
}

type componentPlan struct {
	component Component
	saved     []manifest.Saved
	wanted    *wantedManifest
	crds      []*apiextensionsv1.CustomResourceDefinition
	objects   []*unstructured.Unstructured
	err       error
}

func (p *componentPlan) checkSharedCRDs(definitions map[string][]*apiextensionsv1.CustomResourceDefinition) error {
	for _, crd := range p.crds {
		for _, other := range definitions[crd.Name] {
			if crd == other {
				continue
			}
			if !equality.Semantic.DeepEqual(crd.Spec, other.Spec) ||
				labels.Conflicts(crd.Labels, other.Labels) || labels.Conflicts(crd.Annotations, other.Annotations) {
				return &NotReadyError{
					Reason:  ReasonResourceOwnershipConflict,
					Message: fmt.Sprintf("Components request conflicting definitions of CRD %s", crd.Name),
				}
			}
		}
	}
	return nil
}

// reconcileComponent returns true if the component is turned on, or if its removal is not finished.
func (r *reconciler) reconcileComponent(ctx context.Context, log *zap.SugaredLogger, seed *kubermaticv1.Seed, cluster *seedCluster, p *componentPlan) (bool, error) {
	component := p.component
	status := &componentStatus{}
	status.change(func(s *kubermaticv1.SeedComponentStatus) {
		s.ObservedGeneration = seed.Generation
	})

	err := p.err
	if p.wanted != nil {
		status.change(func(s *kubermaticv1.SeedComponentStatus) {
			s.ShippedVersion = p.wanted.shippedVersion
		})
		if err == nil {
			err = r.install(ctx, seed, cluster, p, status)
		}
	} else if err == nil {
		err = p.remove(ctx, cluster.client)
		if err == nil {
			return false, r.clearStatus(ctx, seed, component)
		}
	}

	statusErr := r.updateStatus(ctx, seed, cluster, component, status, err)

	var notReady *NotReadyError
	if errors.As(err, &notReady) {
		log.Infow("Component is not ready", "reason", notReady.Reason, "message", notReady.Message)
		err = nil
	}

	return true, kerrors.NewAggregate([]error{err, statusErr})
}

func (r *reconciler) prepare(ctx context.Context, seed *kubermaticv1.Seed, cluster *seedCluster, p *componentPlan) error {
	component := p.component
	wanted, err := r.buildManifest(ctx, seed, cluster, component)
	if err != nil {
		return err
	}
	p.wanted = wanted
	if err := checkDowngrade(ctx, cluster, seed, component, wanted, p.saved); err != nil {
		return err
	}

	crds, objects, err := manifest.SplitCRDs(wanted.objects)
	if err != nil {
		return wanted.explain(err)
	}
	if err := checkMissingCRDs(ctx, cluster.client, component, wanted, crds); err != nil {
		return err
	}

	if err := manifest.SetNamespace(cluster.client, crds, objects, component.Namespace); err != nil {
		// Kubernetes needs a moment to know the kind of a new CRD, so this error needs a retry
		return wanted.explain(err)
	}

	p.crds, p.objects = crds, objects
	return nil
}

func (r *reconciler) install(ctx context.Context, seed *kubermaticv1.Seed, cluster *seedCluster, p *componentPlan, status *componentStatus) error {
	component, wanted := p.component, p.wanted
	objects := p.objects
	name := string(component.Name)
	crdResult, err := manifest.ApplyCRDs(ctx, cluster.client, name, p.crds)
	if err != nil {
		return wanted.explain(err)
	}
	warnings := slices.Concat(wanted.warnings, crdWarnings(component, wanted, crdResult))
	status.change(func(s *kubermaticv1.SeedComponentStatus) {
		// the installed version still applies while an upgrade waits for CRDs or a busy component
		s.Warnings = warnings
		if s.Version == "" {
			return
		}
		installed := &wantedManifest{shippedVersion: s.ShippedVersion}
		if s.Version != kubermaticv1.SeedComponentUnknownVersion {
			installed.version = s.Version
		}
		s.Warnings = append(s.Warnings, versionWarnings(component, installed)...)
	})

	if len(crdResult.Pending) > 0 {
		return &NotReadyError{
			Reason:  ReasonWaitingForCRDs,
			Message: fmt.Sprintf("Kubernetes cannot use these CRDs yet: %s", strings.Join(crdResult.Pending, ", ")),
		}
	}

	if err := r.watchComponent(cluster, component); err != nil {
		return err
	}

	owner := manifest.Owner(component.Name)
	stopsPods, err := owner.StopsPods(ctx, cluster.client, p.saved, objects)
	if err != nil {
		return wanted.explain(err)
	}
	if stopsPods {
		// The component can still become busy between this check and the changes below. Only an
		// interruption of its work could close this short gap.
		if err := component.Busy(ctx, cluster.client); err != nil {
			return err
		}
	}

	// save the manifest first, so that KKP can always remove what it created
	secret, err := manifest.NewSecret(name, seed.Namespace, wanted.objects)
	if err != nil {
		return err
	}

	// read this Secret directly because the cache can still show it after deletion.
	// If Save skips recreating it, KKP can allow an unintended downgrade or leave resources behind.
	// Use the cached client elsewhere unless a test shows why a direct read is necessary.
	if err := manifest.Save(ctx, cluster.client, cluster.manager.GetAPIReader(), secret); err != nil {
		return err
	}

	// resolve the server before applying, since another workload can use the same container name
	main := component.MainContainer.Workload(objects, component.Namespace)
	applied, err := owner.Apply(ctx, cluster.client, objects)
	if err == nil || slices.Contains(objects[:len(applied)], main) {
		status.change(func(s *kubermaticv1.SeedComponentStatus) {
			s.Warnings = slices.Concat(warnings, versionWarnings(component, wanted))
			s.ManifestSecretName = secret.Name
			s.ManifestSource = wanted.source
			s.Version = cmp.Or(wanted.version, kubermaticv1.SeedComponentUnknownVersion)
		})
	}
	if err != nil {
		return wanted.explain(err)
	}
	if err := owner.Prune(ctx, cluster.client, p.saved, secret, wanted.objects, component.Keep); err != nil {
		return err
	}
	if err := owner.PruneKept(ctx, cluster.client, component.KeepWhenDisabled, component.Namespace, wanted.objects); err != nil {
		return err
	}

	problems, err := manifest.NotRunning(applied, main)
	if err != nil {
		return err
	}
	if len(problems) > 0 {
		return &NotReadyError{Reason: ReasonNotRunning, Message: strings.Join(problems, "; ")}
	}

	return nil
}

// checkDowngrade refuses an older version, unless the customer chose it. Older versions often cannot read
// the data of newer ones.
func checkDowngrade(ctx context.Context, cluster *seedCluster, seed *kubermaticv1.Seed, component Component, wanted *wantedManifest, saved []manifest.Saved) error {
	if wanted.customVersion || seed.Annotations[kubermaticv1.SeedComponentDowngradeAnnotation] == string(component.Name) {
		return nil
	}

	status := seed.Status.Components[component.Name]
	// if the recorded Secret is missing or unreadable, keep the last installed version as a safeguard
	installedVersion := status.Version
	for _, installed := range saved {
		if installed.Err != nil {
			continue
		}
		version := component.MainContainer.Version(installed.Objects, component.Namespace)
		if installed.Secret.Name == status.ManifestSecretName {
			installedVersion = version
			continue
		}
		if !manifest.IsOlder(wanted.version, version) {
			continue
		}

		// an interrupted upgrade can stop before or after applying the workload.
		// the cache can still show the old image, so confirm it before allowing a downgrade.
		reader := cluster.manager.GetAPIReader()
		version, err := manifest.Owner(component.Name).InstalledVersion(ctx, reader, component.MainContainer, installed.Objects, component.Namespace)
		if err != nil {
			return err
		}
		if manifest.IsOlder(wanted.version, version) {
			installedVersion = version
			break
		}
	}

	if manifest.IsOlder(wanted.version, installedVersion) {
		return &NotReadyError{
			Reason: ReasonDowngradeRefused,
			Message: fmt.Sprintf("Version %s of %s is installed, and KKP does not replace it with the older version %s. To allow this, set the annotation %s: %s on the Seed",
				installedVersion, component.Name, wanted.version, kubermaticv1.SeedComponentDowngradeAnnotation, component.Name),
		}
	}

	return nil
}

// checkMissingCRDs returns an error if neither the manifest nor the Seed cluster has a CRD.
func checkMissingCRDs(ctx context.Context, client ctrlruntimeclient.Client, component Component, wanted *wantedManifest, crds []*apiextensionsv1.CustomResourceDefinition) error {
	names := slices.DeleteFunc(slices.Clone(wanted.neededCRDs), func(name string) bool {
		return slices.ContainsFunc(crds, func(crd *apiextensionsv1.CustomResourceDefinition) bool {
			return crd.Name == name
		})
	})

	missing, err := manifest.MissingCRDs(ctx, client, names)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return &NotReadyError{
			Reason:  ReasonCRDMissing,
			Message: fmt.Sprintf("%s needs these CRDs, but they are neither in the manifest nor on the Seed cluster: %s", component.Name, strings.Join(missing, ", ")),
		}
	}

	return nil
}

func (p *componentPlan) remove(ctx context.Context, client ctrlruntimeclient.Client) error {
	component, saved := p.component, p.saved
	// the finalizer of the Seed can belong to another component
	if len(saved) == 0 {
		return nil
	}

	if err := component.Busy(ctx, client); err != nil {
		return err
	}

	for _, s := range saved {
		if err := manifest.Owner(component.Name).Remove(ctx, client, s, component.keptOnDisable()); err != nil {
			return err
		}
	}

	return nil
}

func (r *reconciler) updateStatus(ctx context.Context, seed *kubermaticv1.Seed, cluster *seedCluster, component Component, status *componentStatus, reconcileErr error) error {
	usableErr := component.Usable(ctx, cluster.client)

	err := ctrlruntimeclient.IgnoreNotFound(util.UpdateSeedStatus(ctx, r.masterClient, seed.DeepCopy(), func(s *kubermaticv1.Seed) {
		setCondition(s, component.ReadyCondition, reconcileErr)
		setCondition(s, component.UsableCondition, usableErr)

		if s.Status.Components == nil {
			s.Status.Components = map[kubermaticv1.SeedComponentName]kubermaticv1.SeedComponentStatus{}
		}
		current := s.Status.Components[component.Name]
		for _, change := range status.changes {
			change(&current)
		}
		s.Status.Components[component.Name] = current
	}))

	var notUsable *NotReadyError
	if errors.As(usableErr, &notUsable) {
		usableErr = nil
	}

	return kerrors.NewAggregate([]error{err, usableErr})
}

func setCondition(seed *kubermaticv1.Seed, conditionType kubermaticv1.SeedConditionType, err error) {
	if err == nil {
		util.SetSeedCondition(seed, conditionType, corev1.ConditionTrue, "", "")
		return
	}

	reason := ReasonReconcilingFailed
	var notReady *NotReadyError
	if errors.As(err, &notReady) {
		reason = notReady.Reason
	}
	util.SetSeedCondition(seed, conditionType, corev1.ConditionFalse, reason, err.Error())
}

func (r *reconciler) clearStatus(ctx context.Context, seed *kubermaticv1.Seed, component Component) error {
	return ctrlruntimeclient.IgnoreNotFound(util.UpdateSeedStatus(ctx, r.masterClient, seed.DeepCopy(), func(s *kubermaticv1.Seed) {
		delete(s.Status.Conditions, component.ReadyCondition)
		delete(s.Status.Conditions, component.UsableCondition)
		delete(s.Status.Components, component.Name)
	}))
}
