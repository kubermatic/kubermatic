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

// Package kubevirtsecureboot reports Secure Boot compliance of KubeVirt MachineDeployments on the
// Cluster and switches MachineDeployments to Secure Boot when the Cluster setting asks for it.
package kubevirtsecureboot

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"go.uber.org/zap"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	userclustercontrollermanager "k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager"
	controllerutil "k8c.io/kubermatic/v2/pkg/controller/util"
	"k8c.io/kubermatic/v2/pkg/machine/secureboot"
	"k8c.io/kubermatic/v2/pkg/version/kubermatic"
	clusterv1alpha1 "k8c.io/machine-controller/sdk/apis/cluster/v1alpha1"
	kubevirttypes "k8c.io/machine-controller/sdk/cloudprovider/kubevirt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	kerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/client-go/tools/events"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

const (
	controllerName = "kkp-kubevirt-secure-boot-controller"

	// rolloutNamespace is the only namespace the Cluster setting rolls. The compliance condition
	// still covers MachineDeployments in all namespaces.
	rolloutNamespace = metav1.NamespaceSystem

	// stallTimeout is how long a MachineDeployment rollout may go without progress before the
	// condition reports it as stalled. machine-controller has no progress deadline, so a rollout to
	// an image that does not boot with Secure Boot would otherwise wait silently forever.
	stallTimeout = 30 * time.Minute

	// eventRefreshInterval re-sends warning events before they expire (about one hour), so the
	// Dashboard keeps showing them on the MachineDeployment page.
	eventRefreshInterval = 45 * time.Minute

	// maxNamesInMessage caps the MachineDeployment names in a condition message.
	maxNamesInMessage = 10

	eventReasonSecureBootEnabled = "SecureBootEnabled"
	eventReasonSecureBootSkipped = "SecureBootSkipped"
	eventReasonNonCompliant      = "SecureBootNonCompliant"
)

type reconciler struct {
	log             *zap.SugaredLogger
	seedClient      ctrlruntimeclient.Client
	userClient      ctrlruntimeclient.Client
	userRecorder    events.EventRecorder
	versions        kubermatic.Versions
	clusterName     string
	enforcement     kubermaticv1.KubeVirtSecureBootEnforcement
	clusterIsPaused userclustercontrollermanager.IsPausedChecker
	now             func() time.Time

	// sentEvents deduplicates warning events. It only limits event volume; no decision depends on it.
	sentEventsLock sync.Mutex
	sentEvents     map[sentEventKey]sentEvent
}

type sentEventKey struct {
	uid    types.UID
	reason string
}

type sentEvent struct {
	generation int64
	at         time.Time
}

// Add registers the controller. It must only be added for KubeVirt clusters.
func Add(log *zap.SugaredLogger, seedMgr, userMgr manager.Manager, versions kubermatic.Versions, clusterName string,
	enforcement kubermaticv1.KubeVirtSecureBootEnforcement, clusterIsPaused userclustercontrollermanager.IsPausedChecker) error {
	r := &reconciler{
		log:             log.Named(controllerName),
		seedClient:      seedMgr.GetClient(),
		userClient:      userMgr.GetClient(),
		userRecorder:    userMgr.GetEventRecorder(controllerName),
		versions:        versions,
		clusterName:     clusterName,
		enforcement:     enforcement,
		clusterIsPaused: clusterIsPaused,
		now:             time.Now,
		sentEvents:      map[sentEventKey]sentEvent{},
	}

	clusterPredicate := predicate.NewTypedPredicateFuncs(func(o *kubermaticv1.Cluster) bool {
		return o.Name == clusterName
	})

	_, err := builder.ControllerManagedBy(userMgr).
		Named(controllerName).
		Watches(&clusterv1alpha1.MachineDeployment{}, controllerutil.EnqueueConst("")).
		// the Cluster status matters too (health, conditions), so no generation filter here
		WatchesRawSource(source.Kind(
			seedMgr.GetCache(),
			&kubermaticv1.Cluster{},
			handler.TypedEnqueueRequestsFromMapFunc(func(context.Context, *kubermaticv1.Cluster) []reconcile.Request {
				return []reconcile.Request{{}}
			}),
			clusterPredicate,
		)).
		Build(r)

	return err
}

func (r *reconciler) Reconcile(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
	paused, err := r.clusterIsPaused(ctx)
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("failed to check cluster pause status: %w", err)
	}
	if paused {
		return reconcile.Result{}, nil
	}

	cluster := &kubermaticv1.Cluster{}
	if err := r.seedClient.Get(ctx, types.NamespacedName{Name: r.clusterName}, cluster); err != nil {
		return reconcile.Result{}, ctrlruntimeclient.IgnoreNotFound(err)
	}

	return r.reconcile(ctx, cluster)
}

// machineDeployment is one KubeVirt MachineDeployment with its decoded Secure Boot fields.
type machineDeployment struct {
	md      *clusterv1alpha1.MachineDeployment
	spec    secureboot.Spec
	readErr error
}

func (m machineDeployment) key() string {
	return m.md.Namespace + "/" + m.md.Name
}

func (r *reconciler) reconcile(ctx context.Context, cluster *kubermaticv1.Cluster) (reconcile.Result, error) {
	policy := secureboot.PolicyFor(cluster, r.enforcement)

	var all []machineDeployment
	if policy.Audited() || policy.RolloutEnabled() {
		var err error
		if all, err = r.listKubeVirtMachineDeployments(ctx); err != nil {
			return reconcile.Result{}, err
		}
	}

	var (
		compliance *condition
		warnings   []warningEvent
		result     reconcile.Result
		rollout    *condition
	)

	if policy.Audited() {
		compliance, warnings = complianceCondition(all)
	}

	if policy.RolloutEnabled() {
		var err error
		var rolloutWarnings []warningEvent
		rollout, rolloutWarnings, result, err = r.rollout(ctx, cluster, all)
		if err != nil {
			return reconcile.Result{}, err
		}
		warnings = append(warnings, rolloutWarnings...)
	}

	if err := controllerutil.UpdateClusterStatus(ctx, r.seedClient, cluster, func(c *kubermaticv1.Cluster) {
		r.applyCondition(c, kubermaticv1.ClusterConditionSecureBootCompliant, compliance)
		r.applyCondition(c, kubermaticv1.ClusterConditionSecureBootRolloutCompleted, rollout)
	}); err != nil {
		return reconcile.Result{}, fmt.Errorf("failed to update cluster conditions: %w", err)
	}

	if r.sendWarnings(warnings) && (result.RequeueAfter == 0 || result.RequeueAfter > eventRefreshInterval) {
		result.RequeueAfter = eventRefreshInterval
	}

	return result, nil
}

func (r *reconciler) listKubeVirtMachineDeployments(ctx context.Context) ([]machineDeployment, error) {
	list := &clusterv1alpha1.MachineDeploymentList{}
	if err := r.userClient.List(ctx, list); err != nil {
		return nil, fmt.Errorf("failed to list MachineDeployments: %w", err)
	}

	var result []machineDeployment
	for i := range list.Items {
		md := &list.Items[i]
		if md.DeletionTimestamp != nil {
			continue
		}

		spec, err := secureboot.ReadSpec(md.Spec.Template.Spec.ProviderSpec)
		if err == nil && !spec.KubeVirt {
			continue
		}
		result = append(result, machineDeployment{md: md, spec: spec, readErr: err})
	}

	slices.SortFunc(result, func(a, b machineDeployment) int {
		return strings.Compare(a.key(), b.key())
	})

	return result, nil
}

// condition is a desired Cluster condition; nil means the condition must not exist.
type condition struct {
	status  corev1.ConditionStatus
	reason  string
	message string
}

func (r *reconciler) applyCondition(c *kubermaticv1.Cluster, conditionType kubermaticv1.ClusterConditionType, desired *condition) {
	if desired == nil {
		delete(c.Status.Conditions, conditionType)
		return
	}
	controllerutil.SetClusterCondition(c, r.versions, conditionType, desired.status, desired.reason, desired.message)
}

type warningEvent struct {
	md      *clusterv1alpha1.MachineDeployment
	reason  string
	message string
}

func complianceCondition(all []machineDeployment) (*condition, []warningEvent) {
	var (
		names    []string
		warnings []warningEvent
	)

	for _, m := range all {
		if m.readErr == nil && m.spec.SecureBoot() && !m.spec.Flatcar() {
			continue
		}

		name := m.key()
		message := "the MachineDeployment does not set bootMode UEFISecureBoot"
		switch {
		case m.readErr != nil:
			name += " (provider spec cannot be read)"
			message = fmt.Sprintf("the provider spec cannot be read: %v", m.readErr)
		case m.spec.Flatcar() && m.spec.SecureBoot():
			// the spec asks for Secure Boot, but the nodes never boot
			name += " (" + secureboot.FlatcarUnsupportedMessage + ")"
			message = secureboot.FlatcarUnsupportedMessage + ": new machines will not join the cluster"
		case m.spec.Flatcar():
			name += " (" + secureboot.FlatcarUnsupportedMessage + ")"
			message += "; " + secureboot.FlatcarUnsupportedMessage
		}
		names = append(names, name)
		warnings = append(warnings, warningEvent{md: m.md, reason: eventReasonNonCompliant, message: message})
	}

	if len(names) == 0 {
		return &condition{
			status:  corev1.ConditionTrue,
			reason:  kubermaticv1.ReasonAllMachineDeploymentsSecureBoot,
			message: fmt.Sprintf("all %d KubeVirt MachineDeployments use Secure Boot", len(all)),
		}, nil
	}

	return &condition{
		status:  corev1.ConditionFalse,
		reason:  kubermaticv1.ReasonMachineDeploymentsWithoutSecureBoot,
		message: fmt.Sprintf("%d of %d KubeVirt MachineDeployments do not run with Secure Boot: %s", len(names), len(all), joinNames(names)),
	}, warnings
}

// rollout switches every MachineDeployment in kube-system to Secure Boot at once, like the KKP
// auto-update does for kubelet versions. machine-controller paces the node replacement within each
// MachineDeployment through its rolling update strategy. Progress is derived from the
// MachineDeployments and MachineSets on every call, never remembered.
func (r *reconciler) rollout(ctx context.Context, cluster *kubermaticv1.Cluster, all []machineDeployment) (*condition, []warningEvent, reconcile.Result, error) {
	var (
		updated, skipped []string
		pending          []machineDeployment
		switched         []machineDeployment
		warnings         []warningEvent
	)

	for _, m := range all {
		if m.md.Namespace != rolloutNamespace {
			continue
		}

		switch {
		case m.readErr != nil:
			skipped = append(skipped, m.key()+" (provider spec cannot be read)")
			warnings = append(warnings, warningEvent{md: m.md, reason: eventReasonSecureBootSkipped, message: fmt.Sprintf("Secure Boot was not enabled: the provider spec cannot be read: %v", m.readErr)})
		case m.spec.SecureBoot():
			if _, ok := m.md.Annotations[secureboot.RolloutAnnotationKey]; ok {
				updated = append(updated, m.key())
				switched = append(switched, m)
			}
		case m.spec.Flatcar():
			skipped = append(skipped, m.key()+" (Flatcar)")
			warnings = append(warnings, warningEvent{md: m.md, reason: eventReasonSecureBootSkipped, message: "Secure Boot was not enabled: " + secureboot.FlatcarUnsupportedMessage})
		default:
			pending = append(pending, m)
		}
	}

	if len(pending) > 0 {
		if cluster.DeletionTimestamp != nil || !clusterReady(cluster) {
			return &condition{
				status:  corev1.ConditionFalse,
				reason:  kubermaticv1.ReasonSecureBootRolloutWaitingForHealthyCluster,
				message: fmt.Sprintf("waiting for a healthy and up-to-date cluster; %d pending; updated: %s; skipped: %s", len(pending), joinNames(updated), joinNames(skipped)),
			}, warnings, reconcile.Result{}, nil
		}

		var (
			names []string
			errs  []error
		)
		for _, m := range pending {
			if err := r.enableSecureBoot(ctx, m.md); err != nil {
				errs = append(errs, err)
				continue
			}
			names = append(names, m.key())
			r.userRecorder.Eventf(m.md, nil, corev1.EventTypeNormal, eventReasonSecureBootEnabled, "Reconciling",
				"KKP set bootMode %s because the Cluster enables Secure Boot for all MachineDeployments; the nodes are replaced by a rollout", kubevirttypes.BootModeUEFISecureBoot)
		}
		if len(errs) > 0 {
			return nil, nil, reconcile.Result{}, kerrors.NewAggregate(errs)
		}

		// the patch events requeue this controller, which then tracks the rollouts
		return &condition{
			status:  corev1.ConditionFalse,
			reason:  kubermaticv1.ReasonSecureBootRolloutInProgress,
			message: fmt.Sprintf("enabling Secure Boot on %s; skipped: %s", joinNames(names), joinNames(skipped)),
		}, warnings, reconcile.Result{}, nil
	}

	summary := fmt.Sprintf("updated: %s; skipped: %s", joinNames(updated), joinNames(skipped))

	machineSets := &clusterv1alpha1.MachineSetList{}
	if err := r.userClient.List(ctx, machineSets, ctrlruntimeclient.InNamespace(rolloutNamespace)); err != nil {
		return nil, nil, reconcile.Result{}, fmt.Errorf("failed to list MachineSets: %w", err)
	}
	machines := &clusterv1alpha1.MachineList{}
	if err := r.userClient.List(ctx, machines, ctrlruntimeclient.InNamespace(rolloutNamespace)); err != nil {
		return nil, nil, reconcile.Result{}, fmt.Errorf("failed to list Machines: %w", err)
	}

	var (
		rolling, stalled []string
		result           reconcile.Result
	)
	now := r.now()
	for _, m := range switched {
		state := stateOf(m, machineSets.Items, machines.Items)
		if !state.rollingOut {
			// with maxUnavailable above 0 the old machines can be gone before the new ones work
			if state.unavailable {
				rolling = append(rolling, m.key()+" (not all machines are available)")
			}
			continue
		}
		if !state.replacing {
			rolling = append(rolling, m.key())
			continue
		}

		// requeue at the stall deadline, because no watch event fires when time passes
		remaining := stallTimeout - now.Sub(state.lastProgress)
		if remaining <= 0 {
			stalled = append(stalled, m.key())
			continue
		}
		rolling = append(rolling, m.key())
		if result.RequeueAfter == 0 || remaining < result.RequeueAfter {
			result.RequeueAfter = remaining
		}
	}

	switch {
	case len(stalled) > 0:
		return &condition{
			status:  corev1.ConditionFalse,
			reason:  kubermaticv1.ReasonSecureBootRolloutStalled,
			message: fmt.Sprintf("no rollout progress for %s on: %s; waiting for the rollout of: %s; %s", stallTimeout, joinNames(stalled), joinNames(rolling), summary),
		}, warnings, result, nil
	case len(rolling) > 0:
		return &condition{
			status:  corev1.ConditionFalse,
			reason:  kubermaticv1.ReasonSecureBootRolloutInProgress,
			message: fmt.Sprintf("waiting for the rollout of: %s; %s", joinNames(rolling), summary),
		}, warnings, result, nil
	default:
		return &condition{
			status:  corev1.ConditionTrue,
			reason:  kubermaticv1.ReasonSecureBootRolloutCompleted,
			message: summary,
		}, warnings, reconcile.Result{}, nil
	}
}

// machineDeploymentState says whether a MachineDeployment is still rolling out.
type machineDeploymentState struct {
	machineDeployment

	// rollingOut means machine-controller has not observed the latest spec or older MachineSets
	// still own machines: a template change is being rolled out.
	rollingOut bool
	// replacing means old machines still wait to be replaced. Only then can the rollout be stalled.
	replacing bool
	// lastProgress is when the rollout last made progress: the creation of the newest MachineSet
	// or of the newest Machine in it. machine-controller creates the next new Machine only after
	// the previous step finished, so a slow rollout that keeps replacing nodes is not stalled.
	lastProgress time.Time
	// unavailable means fewer machines are available than requested. This is never reported as
	// stalled, because it also happens long after the rollout, for example when a node fails.
	unavailable bool
}

func stateOf(m machineDeployment, machineSets []clusterv1alpha1.MachineSet, machines []clusterv1alpha1.Machine) machineDeploymentState {
	newestCreated := m.md.CreationTimestamp.Time
	var (
		owned  []clusterv1alpha1.MachineSet
		newest *clusterv1alpha1.MachineSet
	)
	for i := range machineSets {
		ms := &machineSets[i]
		if metav1.IsControlledBy(ms, m.md) {
			owned = append(owned, *ms)
			if ms.CreationTimestamp.After(newestCreated) {
				newestCreated = ms.CreationTimestamp.Time
				newest = ms
			}
		}
	}

	state := machineDeploymentState{machineDeployment: m, lastProgress: newestCreated}
	if newest != nil {
		for i := range machines {
			if metav1.IsControlledBy(&machines[i], newest) && machines[i].CreationTimestamp.After(state.lastProgress) {
				state.lastProgress = machines[i].CreationTimestamp.Time
			}
		}
	}
	// machines outside the newest MachineSet are old machines waiting to be replaced; the
	// MachineSets are checked too, because the MachineDeployment status can lag behind them
	state.replacing = m.md.Status.Replicas > m.md.Status.UpdatedReplicas
	for _, ms := range owned {
		if ms.CreationTimestamp.Time.Before(newestCreated) && (ms.Status.Replicas > 0 || ptr.Deref(ms.Spec.Replicas, 0) > 0) {
			state.replacing = true
		}
	}
	state.rollingOut = state.replacing || m.md.Status.ObservedGeneration < m.md.Generation
	state.unavailable = m.md.Status.AvailableReplicas < ptr.Deref(m.md.Spec.Replicas, 1)

	return state
}

// clusterReady reports whether KKP may start a node rollout. SeedResourcesUpToDate makes sure the
// machine-controller and webhook pods of this KKP version, which know bootMode, are running.
func clusterReady(cluster *kubermaticv1.Cluster) bool {
	return cluster.Status.ExtendedHealth.AllHealthy() &&
		cluster.Status.HasConditionValue(kubermaticv1.ClusterConditionSeedResourcesUpToDate, corev1.ConditionTrue)
}

// enableSecureBoot sets bootMode and the rollout annotation with one merge patch. It touches only
// these two keys, so no other provider spec field is re-encoded. The resourceVersion precondition
// makes a stale cache fail with a conflict instead of acting on old data.
func (r *reconciler) enableSecureBoot(ctx context.Context, md *clusterv1alpha1.MachineDeployment) error {
	patch := map[string]any{
		"metadata": map[string]any{
			"resourceVersion": md.ResourceVersion,
			"annotations": map[string]any{
				secureboot.RolloutAnnotationKey: "true",
			},
		},
		"spec": map[string]any{
			"template": map[string]any{
				"spec": map[string]any{
					"providerSpec": map[string]any{
						"value": map[string]any{
							"cloudProviderSpec": map[string]any{
								"virtualMachine": map[string]any{
									"bootMode": kubevirttypes.BootModeUEFISecureBoot,
								},
							},
						},
					},
				},
			},
		},
	}

	data, err := json.Marshal(patch)
	if err != nil {
		return fmt.Errorf("failed to encode patch: %w", err)
	}

	if err := r.userClient.Patch(ctx, md, ctrlruntimeclient.RawPatch(types.MergePatchType, data)); err != nil {
		if apierrors.IsConflict(err) {
			r.log.Debugw("MachineDeployment changed, retrying", "machinedeployment", md.Name)
		}
		return fmt.Errorf("failed to enable Secure Boot on MachineDeployment %s/%s: %w", md.Namespace, md.Name, err)
	}

	return nil
}

// sendWarnings records warning events on MachineDeployments, at most once per generation and
// reason within eventRefreshInterval. It reports whether any warning is active.
func (r *reconciler) sendWarnings(warnings []warningEvent) bool {
	r.sentEventsLock.Lock()
	defer r.sentEventsLock.Unlock()

	now := r.now()
	active := map[sentEventKey]struct{}{}

	for _, w := range warnings {
		key := sentEventKey{uid: w.md.UID, reason: w.reason}
		active[key] = struct{}{}

		last, ok := r.sentEvents[key]
		if ok && last.generation == w.md.Generation && now.Sub(last.at) < eventRefreshInterval {
			continue
		}

		r.userRecorder.Eventf(w.md, nil, corev1.EventTypeWarning, w.reason, "Reconciling", "%s", w.message)
		r.sentEvents[key] = sentEvent{generation: w.md.Generation, at: now}
	}

	for key := range r.sentEvents {
		if _, ok := active[key]; !ok {
			delete(r.sentEvents, key)
		}
	}

	return len(warnings) > 0
}

// joinNames lists at most maxNamesInMessage names, so the Cluster object stays small.
func joinNames(names []string) string {
	if len(names) == 0 {
		return "none"
	}
	if len(names) <= maxNamesInMessage {
		return strings.Join(names, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(names[:maxNamesInMessage], ", "), len(names)-maxNamesInMessage)
}
