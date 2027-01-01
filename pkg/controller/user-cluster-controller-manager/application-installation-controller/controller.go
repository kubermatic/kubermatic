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
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"dario.cat/mergo"
	"go.uber.org/zap"
	"gopkg.in/yaml.v2"

	appskubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/apps.kubermatic/v1"
	"k8c.io/kubermatic/sdk/v2/apis/equality"
	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/applications"
	applicationtemplates "k8c.io/kubermatic/v2/pkg/applications/providers/template"
	userclustercontrollermanager "k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager"
	"k8c.io/kubermatic/v2/pkg/controller/util"
	predicateutil "k8c.io/kubermatic/v2/pkg/controller/util/predicate"
	kuberneteshelper "k8c.io/kubermatic/v2/pkg/kubernetes"
	"k8c.io/kubermatic/v2/pkg/resources"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/client-go/tools/events"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	"sigs.k8s.io/controller-runtime/pkg/source"
)

const (
	controllerName           = "kkp-app-installation-controller"
	workloadTolerationsIndex = "usesWorkloadTolerations"

	// Event raised when an applicationInstallation that has been installed references an applicationDefinition that does not exist anymore.
	applicationDefinitionRemovedEvent = "ApplicationDefinitionRemoved"

	// Event raised when an applicationInstallation that has been installed references an applicationVersion that does not exist anymore.
	applicationVersionRemovedEvent = "ApplicationVersionRemoved"

	// Event raised when applicationInstallation reference an applicalicationDefinition  that is being deleted.
	applicationDefinitionDeletingEvent = "ApplicationDefinitionDeleting"

	// Event raised when the reconciliation of an applicationInstallation failed.
	applicationInstallationReconcileFailedEvent = "ApplicationInstallationReconcileFailed"

	// maxRetries is the maximum number of retries on installation or upgrade failure.
	maxRetries = 5

	// initialRequeueDuration is the time interval which is used until a node object to schedule workloads is registered in the cluster.
	initialRequeueDuration = 10 * time.Second

	installationFailedRetriesExceededReason        = "InstallationFailedRetriesExceeded"
	installationFailedRetriesExceededMessagePrefix = "Max number of retries was exceeded. Last error: "
)

type reconciler struct {
	log                  *zap.SugaredLogger
	seedClient           ctrlruntimeclient.Client
	userClient           ctrlruntimeclient.Client
	userRecorder         events.EventRecorder
	clusterIsPaused      userclustercontrollermanager.IsPausedChecker
	appInstaller         applications.ApplicationInstaller
	seedClusterNamespace string
	clusterName          string
	overwriteRegistry    string
}

func Add(ctx context.Context, log *zap.SugaredLogger, seedMgr, userMgr manager.Manager, clusterIsPaused userclustercontrollermanager.IsPausedChecker, seedClusterNamespace, clusterName, overwriteRegistry string, appInstaller applications.ApplicationInstaller) error {
	log = log.Named(controllerName)

	r := &reconciler{
		log:                  log,
		seedClient:           seedMgr.GetClient(),
		userClient:           userMgr.GetClient(),
		userRecorder:         userMgr.GetEventRecorder(controllerName),
		clusterIsPaused:      clusterIsPaused,
		appInstaller:         appInstaller,
		seedClusterNamespace: seedClusterNamespace,
		clusterName:          clusterName,
		overwriteRegistry:    overwriteRegistry,
	}

	if err := userMgr.GetFieldIndexer().IndexField(ctx, &appskubermaticv1.ApplicationInstallation{}, workloadTolerationsIndex, func(obj ctrlruntimeclient.Object) []string {
		if applicationtemplates.UsesWorkloadTolerations(obj.(*appskubermaticv1.ApplicationInstallation)) {
			return []string{"true"}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("failed to index applications using workload tolerations: %w", err)
	}

	_, err := builder.ControllerManagedBy(userMgr).
		Named(controllerName).
		// update of the status with conditions or HelmInfo triggers an update event. To avoid reconciling in loop, we filter
		// update event on generation. We also allow update events if annotations have changed so that the user can force a
		// reconciliation without changing the spec.
		For(&appskubermaticv1.ApplicationInstallation{}, builder.WithPredicates(predicate.Or(predicate.GenerationChangedPredicate{}, predicate.AnnotationChangedPredicate{}))).
		// We also watch ApplicationDefinition because it contains information about how to install the application. Moreover
		// if KKP admin deletes ApplicationDefinition, the related application must also be deleted.
		WatchesRawSource(source.Kind(
			seedMgr.GetCache(),
			&appskubermaticv1.ApplicationDefinition{},
			handler.TypedEnqueueRequestsFromMapFunc(enqueueAppInstallationForAppDef(r.userClient)),
		)).
		WatchesRawSource(source.Kind(
			seedMgr.GetCache(),
			&kubermaticv1.Cluster{},
			handler.TypedEnqueueRequestsFromMapFunc(enqueueWorkloadApps(r.userClient)),
			predicateutil.TypedByName[*kubermaticv1.Cluster](clusterName),
			workloadTolerationsChangedPredicate(),
		)).
		Build(r)

	return err
}

// Reconcile ApplicationInstallation (i.e. install / update or uninstall application into the user-cluster).
func (r *reconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	log := r.log.With("applicationinstallation", request)
	log.Debug("Processing")

	paused, err := r.clusterIsPaused(ctx)
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("failed to check cluster pause status: %w", err)
	}
	if paused {
		return reconcile.Result{}, nil
	}

	nodesAvailable, err := util.NodesAvailable(ctx, r.userClient)
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("failed to check if nodes are available: %w", err)
	}
	if !nodesAvailable {
		r.log.Debug("waiting for nodes to join the cluster to be able to install applications")
		return reconcile.Result{RequeueAfter: initialRequeueDuration}, nil
	}

	appInstallation := &appskubermaticv1.ApplicationInstallation{}

	if err := r.userClient.Get(ctx, request.NamespacedName, appInstallation); err != nil {
		if apierrors.IsNotFound(err) {
			log.Debug("applicationInstallation not found, returning")
			return reconcile.Result{}, nil
		}
		return reconcile.Result{}, fmt.Errorf("failed to get applicationInstallation: %w", err)
	}

	err = r.reconcile(ctx, log, appInstallation)
	if err != nil {
		r.userRecorder.Eventf(appInstallation, nil, corev1.EventTypeWarning, applicationInstallationReconcileFailedEvent, "Reconciling", err.Error())
		return reconcile.Result{}, err
	}

	log.Debug("Processed")
	return reconcile.Result{RequeueAfter: appInstallation.Spec.ReconciliationInterval.Duration}, nil
}

func (r *reconciler) reconcile(ctx context.Context, log *zap.SugaredLogger, appInstallation *appskubermaticv1.ApplicationInstallation) error {
	// handling deletion
	if !appInstallation.DeletionTimestamp.IsZero() {
		if err := r.handleDeletion(ctx, log, appInstallation); err != nil {
			return fmt.Errorf("handling deletion of application installation: %w", err)
		}
		return nil
	}

	if err := kuberneteshelper.TryAddFinalizer(ctx, r.userClient, appInstallation, appskubermaticv1.ApplicationInstallationCleanupFinalizer); err != nil {
		return fmt.Errorf("failed to add finalizer: %w", err)
	}

	appHasBeenInstalled := appInstallation.Status.ApplicationVersion != nil

	// get applicationDefinition. If it can not be found, there are 2 cases:
	//   1) KKP admin has removed the applicationDefinition, and we have to remove the corresponding ApplicationInstallation(s)
	//   2) User made a mistake, or applicationDefinition has not been synced yet on this seed. So we just notify the user.
	applicationDef := &appskubermaticv1.ApplicationDefinition{}
	if err := r.seedClient.Get(ctx, types.NamespacedName{Name: appInstallation.Spec.ApplicationRef.Name}, applicationDef); err != nil {
		if apierrors.IsNotFound(err) {
			if appHasBeenInstalled {
				r.traceWarning(appInstallation, log, applicationDefinitionRemovedEvent, fmt.Sprintf("ApplicationDefinition '%s' has been deleted, removing applicationInstallation", applicationDef.Name))
				return r.userClient.Delete(ctx, appInstallation)
			} else {
				return fmt.Errorf("ApplicationDefinition '%s' does not exist. can not install application", applicationDef.Name)
			}
		}
		return err
	}

	if !applicationDef.DeletionTimestamp.IsZero() {
		r.traceWarning(appInstallation, log, applicationDefinitionDeletingEvent, fmt.Sprintf("ApplicationDefinition '%s' is being deleted,  removing applicationInstallation", applicationDef.Name))
		return r.userClient.Delete(ctx, appInstallation)
	}

	// Sync ReconciliationInterval from ApplicationDefinition annotation to ApplicationInstallation spec
	if err := r.syncReconciliationInterval(ctx, log, applicationDef, appInstallation); err != nil {
		return fmt.Errorf("failed to sync reconciliation interval: %w", err)
	}

	// get applicationVersion. If it can not be found, there are 2 cases:
	//   1) KKP admin has removed the applicationVersion, and we have to remove the corresponding ApplicationInstallation(s)
	//   2) User made a mistake, or applicationDefinition has not been synced yet on this seed. So we just notify the user.
	appVersion := &appskubermaticv1.ApplicationVersion{}
	if err := r.getApplicationVersion(appInstallation, applicationDef, appVersion); err != nil {
		if appHasBeenInstalled {
			r.traceWarning(appInstallation, log, applicationVersionRemovedEvent, fmt.Sprintf("applicationVersion: '%s' has been deleted. removing Application", appInstallation.Spec.ApplicationRef.Version))
			return r.userClient.Delete(ctx, appInstallation)
		} else {
			return fmt.Errorf("applicationVersion: '%s' does not exist. can not install application", appInstallation.Spec.ApplicationRef.Version)
		}
	}

	if !equality.Semantic.DeepEqual(appVersion, appInstallation.Status.ApplicationVersion) || appInstallation.Status.Method != applicationDef.Spec.Method {
		oldAppInstallation := appInstallation.DeepCopy()
		appInstallation.Status.ApplicationVersion = appVersion
		appInstallation.Status.Method = applicationDef.Spec.Method

		if err := r.userClient.Status().Patch(ctx, appInstallation, ctrlruntimeclient.MergeFrom(oldAppInstallation)); err != nil {
			return fmt.Errorf("failed to update status with applicationVersion: %w", err)
		}
	}

	// for addons migrated to ee default-application-catalog we need to purge resources before re-installing them via helm
	if err := handleAddonCleanup(ctx, appInstallation.Name, r.seedClusterNamespace, r.seedClient, r.log); err != nil {
		return err
	}

	if r.overwriteRegistry != "" && applicationtemplates.IsSystemApplication(applicationDef) {
		if err := r.updateValuesBlock(ctx, applicationDef, appInstallation); err != nil {
			return fmt.Errorf("failed to override registry: %w", err)
		}
	}

	// install application into the user-cluster
	if err := r.handleInstallation(ctx, log, applicationDef, appInstallation); err != nil {
		return fmt.Errorf("handling installation of application installation: %w", err)
	}

	return nil
}

// Cluster changes do not bump the installation generation. Reset failures
// before recording the new hash so an interrupted update can retry.
func (r *reconciler) syncTolerationRetries(ctx context.Context, app *appskubermaticv1.ApplicationInstallation) error {
	cluster := &kubermaticv1.Cluster{}
	if err := r.seedClient.Get(ctx, types.NamespacedName{Name: r.clusterName}, cluster); err != nil {
		return fmt.Errorf("failed to get cluster %q: %w", r.clusterName, err)
	}
	var hash string
	if extra := resources.GetUserClusterWorkloadTolerations(cluster.Spec.ComponentsOverride); len(extra) > 0 {
		data, err := json.Marshal(extra)
		if err != nil {
			return err
		}
		hash = fmt.Sprintf("%x", sha256.Sum256(data))
	}
	const key = appskubermaticv1.ApplicationTolerationsHashAnnotation
	if app.Annotations[key] == hash {
		return nil
	}
	if err := r.resetFailures(ctx, app); err != nil {
		return err
	}
	old := app.DeepCopy()
	if hash == "" {
		delete(app.Annotations, key)
	} else {
		kuberneteshelper.EnsureAnnotations(app, map[string]string{key: hash})
	}
	return r.userClient.Patch(ctx, app, ctrlruntimeclient.MergeFrom(old))
}

// getApplicationVersion finds the applicationVersion defined by appInstallation into the applicationDef and updates the struct appVersion with it.
// An error is returned if the applicationVersion is not found.
func (r *reconciler) getApplicationVersion(appInstallation *appskubermaticv1.ApplicationInstallation, applicationDef *appskubermaticv1.ApplicationDefinition, appVersion *appskubermaticv1.ApplicationVersion) error {
	desiredVersion := appInstallation.Spec.ApplicationRef.Version
	for _, version := range applicationDef.Spec.Versions {
		if version.Version == desiredVersion {
			version.DeepCopyInto(appVersion)
			return nil
		}
	}
	return fmt.Errorf("application version '%s' does not exist in applicationDefinition %s", desiredVersion, applicationDef.Name)
}

// handleInstallation installs or updates the application in the user cluster.
func (r *reconciler) handleInstallation(ctx context.Context, log *zap.SugaredLogger, appDefinition *appskubermaticv1.ApplicationDefinition, appInstallation *appskubermaticv1.ApplicationInstallation) error {
	if hasLimitedRetries(appDefinition, appInstallation) && applicationtemplates.ManagesWorkloadTolerations(appInstallation, appDefinition) {
		if err := r.syncTolerationRetries(ctx, appInstallation); err != nil {
			return fmt.Errorf("failed to sync toleration retries: %w", err)
		}
	}
	if err := r.resetFailuresIfSpecHasChanged(ctx, appInstallation); err != nil {
		return err
	}

	// Because some upstream tools are not completely idempotent, we need a check to make sure a release is not stuck.
	// This must run before the retry limit is enforced so pending Helm releases can still be recovered.
	stuck, err := r.appInstaller.IsStuck(ctx, log, r.seedClient, r.userClient, appInstallation)
	if err != nil {
		return fmt.Errorf("failed to check if the previous release is stuck: %w", err)
	}
	if stuck {
		log.Infof("Release for ApplicationInstallation seems to be stuck, attempting recovery now")
		previousFailures := appInstallation.Status.Failures
		// Persist the retry reset before changing Helm state so a crash after recovery cannot
		// leave the release repaired while the ApplicationInstallation remains retry-blocked.
		if err := r.resetFailures(ctx, appInstallation); err != nil {
			return err
		}
		if err := r.appInstaller.Rollback(ctx, log, r.seedClient, r.userClient, appInstallation); err != nil {
			if restoreErr := r.setFailures(ctx, appInstallation, previousFailures); restoreErr != nil {
				return fmt.Errorf("failed to recover release: %w; additionally failed to restore failure count: %w", err, restoreErr)
			}
			return fmt.Errorf("failed to recover release: %w", err)
		}
		log.Infof("Release for ApplicationInstallation has been recovered successfully")
	}

	if appInstallation.Status.Failures > maxRetries && hasLimitedRetries(appDefinition, appInstallation) && readyConditionMatchesCurrentSpec(appInstallation) {
		deployed, err := r.appInstaller.IsDeployed(ctx, log, r.seedClient, r.userClient, appInstallation)
		if err != nil {
			return fmt.Errorf("failed to check if the previous release is deployed: %w", err)
		}
		if deployed {
			log.Infow("ApplicationInstallation exceeded max retries but Helm release is deployed; resetting failures and reconciling", "failures", appInstallation.Status.Failures, "maxRetries", maxRetries)
			if err := r.resetFailures(ctx, appInstallation); err != nil {
				return err
			}
		}
	}

	// Install or upgrade application only if max number of retries is not exceeded.
	if appInstallation.Status.Failures > maxRetries && hasLimitedRetries(appDefinition, appInstallation) {
		r.updateApplicationMetrics(appInstallation, appDefinition)

		return r.stopAfterMaxRetries(ctx, log, appInstallation)
	}

	downloadDest, err := os.MkdirTemp(r.appInstaller.GetAppCache(), appInstallation.Namespace+"-"+appInstallation.Name)
	if err != nil {
		return fmt.Errorf("failed to create temporary directory where application source will be downloaded: %w", err)
	}
	defer func() {
		if err := os.RemoveAll(downloadDest); err != nil {
			log.Error("failed to remove temporary directory where application source has been downloaded: %s", err)
		}
	}()

	// Download application sources.
	oldAppInstallation := appInstallation.DeepCopy()
	appSourcePath, downloadErr := r.appInstaller.DownloadSource(ctx, log, r.seedClient, appInstallation, downloadDest)
	if downloadErr != nil {
		appInstallation.SetCondition(appskubermaticv1.ManifestsRetrieved, corev1.ConditionFalse, "DownloadSourceFailed", downloadErr.Error())
		if err := r.userClient.Status().Patch(ctx, appInstallation, ctrlruntimeclient.MergeFrom(oldAppInstallation)); err != nil {
			return fmt.Errorf("failed to update status: %w", err)
		}
		return downloadErr
	}
	appInstallation.SetCondition(appskubermaticv1.ManifestsRetrieved, corev1.ConditionTrue, "DownloadSourceSuccessful", "application's source successfully downloaded")
	appInstallation.SetCondition(appskubermaticv1.Ready, corev1.ConditionUnknown, "InstallationInProgress", "application is installing or upgrading")
	if err := r.userClient.Status().Patch(ctx, appInstallation, ctrlruntimeclient.MergeFrom(oldAppInstallation)); err != nil {
		return fmt.Errorf("failed to update status: %w", err)
	}

	// Install or upgrade application.
	oldAppInstallation = appInstallation.DeepCopy()
	statusUpdater, installErr := r.appInstaller.Apply(ctx, log, r.seedClient, r.userClient, appDefinition, appInstallation, appSourcePath)

	statusUpdater(&appInstallation.Status)
	appInstallation.SetReadyCondition(installErr, hasLimitedRetries(appDefinition, appInstallation))

	// we set condition in every case and condition update the LastHeartbeatTime. So patch will not be empty.
	if err := r.userClient.Status().Patch(ctx, appInstallation, ctrlruntimeclient.MergeFrom(oldAppInstallation)); err != nil {
		return fmt.Errorf("failed to update status: %w", err)
	}

	r.updateApplicationMetrics(appInstallation, appDefinition)

	return installErr
}

// updateApplicationMetrics updates the Prometheus metrics for an ApplicationInstallation.
func (r *reconciler) updateApplicationMetrics(appInstallation *appskubermaticv1.ApplicationInstallation, appDefinition *appskubermaticv1.ApplicationDefinition) {
	readyCondition, exists := appInstallation.Status.Conditions[appskubermaticv1.Ready]

	// Determine ready status: 1=ready, 0=not ready, -1=unknown
	readyStatus := -1
	if exists {
		switch readyCondition.Status {
		case corev1.ConditionTrue:
			readyStatus = 1
		case corev1.ConditionFalse:
			readyStatus = 0
		}
	}

	// Determine if the application is stuck (failures > maxRetries and has limited retries)
	isStuck := appInstallation.Status.Failures > maxRetries && hasLimitedRetries(appDefinition, appInstallation)

	updateApplicationMetrics(
		appInstallation.Namespace,
		appInstallation.Name,
		appInstallation.Spec.ApplicationRef.Name,
		appInstallation.Status.Failures,
		isStuck,
		readyStatus,
	)
}

func hasLimitedRetries(appDefinition *appskubermaticv1.ApplicationDefinition, appInstallation *appskubermaticv1.ApplicationInstallation) bool {
	// todo VGR factorize code with pkg/applications/providers/template/helm.go::getDeployOpts
	// Read atomic from applicationInstallation.
	if appInstallation.Spec.DeployOptions != nil && appInstallation.Spec.DeployOptions.Helm != nil {
		return appInstallation.Spec.DeployOptions.Helm.Atomic
	}
	// Fallback to atomic defined in ApplicationDefinition.
	if appDefinition.Spec.DefaultDeployOptions != nil && appDefinition.Spec.DefaultDeployOptions.Helm != nil {
		return appDefinition.Spec.DefaultDeployOptions.Helm.Atomic
	}
	//  Fallback to default
	return false
}

func (r *reconciler) stopAfterMaxRetries(ctx context.Context, log *zap.SugaredLogger, appInstallation *appskubermaticv1.ApplicationInstallation) error {
	oldAppInstallation := appInstallation.DeepCopy()
	message := maxRetriesExceededMessage(oldAppInstallation.Status.Conditions[appskubermaticv1.Ready].Message)
	// Always refresh the condition to keep LastHeartbeatTime useful while the retry gate blocks reconciliation.
	appInstallation.SetCondition(appskubermaticv1.Ready, corev1.ConditionFalse, installationFailedRetriesExceededReason, message)

	if err := r.userClient.Status().Patch(ctx, appInstallation, ctrlruntimeclient.MergeFrom(oldAppInstallation)); err != nil {
		return fmt.Errorf("failed to update status: %w", err)
	}

	log.Infow("Max number of retries was exceeded. Do not reconcile application", "failures", appInstallation.Status.Failures, "maxRetries", maxRetries)
	return nil
}

func readyConditionMatchesCurrentSpec(appInstallation *appskubermaticv1.ApplicationInstallation) bool {
	readyCondition, exists := appInstallation.Status.Conditions[appskubermaticv1.Ready]
	// Failures is intentionally ignored: this gates recovery for stale counters that already exceed maxRetries.
	return exists &&
		readyCondition.Status == corev1.ConditionTrue &&
		readyCondition.ObservedGeneration == appInstallation.Generation
}

func maxRetriesExceededMessage(previousMessage string) string {
	return installationFailedRetriesExceededMessagePrefix + unwrapMaxRetriesExceededMessage(previousMessage)
}

func unwrapMaxRetriesExceededMessage(message string) string {
	for strings.HasPrefix(message, installationFailedRetriesExceededMessagePrefix) {
		message = strings.TrimPrefix(message, installationFailedRetriesExceededMessagePrefix)
	}
	return message
}

// resetFailuresIfSpecHasChanged set Status.Failures to 0 if the spec has changed. Returns an error if status can not be updated.
func (r *reconciler) resetFailuresIfSpecHasChanged(ctx context.Context, appInstallation *appskubermaticv1.ApplicationInstallation) error {
	if appInstallation.Status.Conditions[appskubermaticv1.Ready].ObservedGeneration != appInstallation.Generation {
		return r.resetFailures(ctx, appInstallation)
	}
	return nil
}

func (r *reconciler) resetFailures(ctx context.Context, appInstallation *appskubermaticv1.ApplicationInstallation) error {
	return r.setFailures(ctx, appInstallation, 0)
}

func (r *reconciler) setFailures(ctx context.Context, appInstallation *appskubermaticv1.ApplicationInstallation, failures int) error {
	if appInstallation.Status.Failures == failures {
		return nil
	}

	oldAppInstallation := appInstallation.DeepCopy()
	appInstallation.Status.Failures = failures
	if err := r.userClient.Status().Patch(ctx, appInstallation, ctrlruntimeclient.MergeFrom(oldAppInstallation)); err != nil {
		appInstallation.Status.Failures = oldAppInstallation.Status.Failures
		return fmt.Errorf("failed to update status: %w", err)
	}
	return nil
}

// handleDeletion uninstalls the application in the user cluster.
func (r *reconciler) handleDeletion(ctx context.Context, log *zap.SugaredLogger, appInstallation *appskubermaticv1.ApplicationInstallation) error {
	if kuberneteshelper.HasFinalizer(appInstallation, appskubermaticv1.ApplicationInstallationCleanupFinalizer) {
		statusUpdater, uninstallErr := r.appInstaller.Delete(ctx, log, r.seedClient, r.userClient, appInstallation)
		oldAppInstallation := appInstallation.DeepCopy()
		if uninstallErr != nil {
			appInstallation.SetCondition(appskubermaticv1.Ready, corev1.ConditionFalse, "UninstallFailed", uninstallErr.Error())
		}
		statusUpdater(&appInstallation.Status)

		if !equality.Semantic.DeepEqual(oldAppInstallation.Status, appInstallation.Status) { // avoid to send empty patch
			if err := r.userClient.Status().Patch(ctx, appInstallation, ctrlruntimeclient.MergeFrom(oldAppInstallation)); err != nil {
				return fmt.Errorf("failed to update status: %w", err)
			}
		}

		if err := kuberneteshelper.TryRemoveFinalizer(ctx, r.userClient, appInstallation, appskubermaticv1.ApplicationInstallationCleanupFinalizer); err != nil {
			return fmt.Errorf("failed to remove application installation finalizer %s: %w", appInstallation.Name, err)
		}
	}

	// Clean up Prometheus metrics when the application is uninstalled
	deleteApplicationMetrics(appInstallation.Namespace, appInstallation.Name, appInstallation.Spec.ApplicationRef.Name)

	return nil
}

// traceWarning logs the message in warning mode and raise a k8s event on appInstallation with the eventReason and the message.
func (r *reconciler) traceWarning(appInstallation *appskubermaticv1.ApplicationInstallation, log *zap.SugaredLogger, eventReason, message string) {
	log.Warn(message)
	r.userRecorder.Eventf(appInstallation, nil, corev1.EventTypeWarning, eventReason, "Reconciling", message)
}

// syncReconciliationInterval syncs the ReconciliationInterval from the ApplicationDefinition annotation
// to the ApplicationInstallation spec. If the annotation is present and the value is different,
// the ApplicationInstallation is updated.
func (r *reconciler) syncReconciliationInterval(ctx context.Context, log *zap.SugaredLogger, applicationDef *appskubermaticv1.ApplicationDefinition, appInstallation *appskubermaticv1.ApplicationInstallation) error {
	intervalStr, ok := applicationDef.Annotations[appskubermaticv1.ApplicationReconciliationIntervalAnnotation]
	if !ok {
		// No annotation set, nothing to sync
		return nil
	}

	interval, err := time.ParseDuration(intervalStr)
	if err != nil {
		log.Warnf("Invalid reconciliation interval annotation %q on ApplicationDefinition %s: %v", intervalStr, applicationDef.Name, err)
		return nil
	}

	// Check if the interval is different from the current value
	if appInstallation.Spec.ReconciliationInterval.Duration == interval {
		return nil
	}

	log.Infof("Syncing reconciliation interval from ApplicationDefinition annotation: %v", interval)
	oldAppInstallation := appInstallation.DeepCopy()
	appInstallation.Spec.ReconciliationInterval.Duration = interval

	if err := r.userClient.Patch(ctx, appInstallation, ctrlruntimeclient.MergeFrom(oldAppInstallation)); err != nil {
		return fmt.Errorf("failed to update ApplicationInstallation with reconciliation interval: %w", err)
	}

	return nil
}

// enqueueAppInstallationForAppDef fan-out updates from applicationDefinition to the ApplicationInstallation that reference
// this applicationDefinition.
func enqueueAppInstallationForAppDef(userClient ctrlruntimeclient.Client) func(context.Context, *appskubermaticv1.ApplicationDefinition) []reconcile.Request {
	return func(ctx context.Context, applicationDefinition *appskubermaticv1.ApplicationDefinition) []reconcile.Request {
		appList := &appskubermaticv1.ApplicationInstallationList{}
		if err := userClient.List(ctx, appList); err != nil {
			utilruntime.HandleError(fmt.Errorf("failed to list applicationInstallation: %w", err))
			return []reconcile.Request{}
		}

		var res []reconcile.Request
		for _, appInstallation := range appList.Items {
			if appInstallation.Spec.ApplicationRef.Name == applicationDefinition.GetName() {
				res = append(res, reconcile.Request{NamespacedName: types.NamespacedName{Name: appInstallation.Name, Namespace: appInstallation.Namespace}})
			}
		}
		return res
	}
}

// workloadTolerationsChangedPredicate also catches edits made while the cluster was paused.
func workloadTolerationsChangedPredicate() predicate.TypedFuncs[*kubermaticv1.Cluster] {
	return predicate.TypedFuncs[*kubermaticv1.Cluster]{
		CreateFunc: func(event.TypedCreateEvent[*kubermaticv1.Cluster]) bool { return false },
		DeleteFunc: func(event.TypedDeleteEvent[*kubermaticv1.Cluster]) bool { return false },
		UpdateFunc: func(e event.TypedUpdateEvent[*kubermaticv1.Cluster]) bool {
			old, current := &e.ObjectOld.Spec, &e.ObjectNew.Spec
			return !current.Pause && (old.Pause || !equality.Semantic.DeepEqual(old.ComponentsOverride.UserClusterWorkloads, current.ComponentsOverride.UserClusterWorkloads))
		},
	}
}

// enqueueWorkloadApps queues applications affected by Cluster tolerations.
func enqueueWorkloadApps(userClient ctrlruntimeclient.Client) func(context.Context, *kubermaticv1.Cluster) []reconcile.Request {
	return func(ctx context.Context, _ *kubermaticv1.Cluster) []reconcile.Request {
		appList := &appskubermaticv1.ApplicationInstallationList{}
		if err := userClient.List(ctx, appList, ctrlruntimeclient.MatchingFields{workloadTolerationsIndex: "true"}); err != nil {
			utilruntime.HandleError(fmt.Errorf("failed to list applications using workload tolerations: %w", err))
			return nil
		}

		res := make([]reconcile.Request, 0, len(appList.Items))
		for i := range appList.Items {
			res = append(res, reconcile.Request{NamespacedName: ctrlruntimeclient.ObjectKeyFromObject(&appList.Items[i])})
		}
		return res
	}
}

func handleAddonCleanup(ctx context.Context, applicationName string, seedClusterNamespace string, seedClient ctrlruntimeclient.Client, log *zap.SugaredLogger) error {
	return applicationtemplates.HandleAddonCleanup(ctx, applicationName, seedClusterNamespace, seedClient, log)
}

// updateValuesBlock updates the valuesBlock of an ApplicationInstallation in-place.
func (r *reconciler) updateValuesBlock(ctx context.Context, appDefinition *appskubermaticv1.ApplicationDefinition, appInstallation *appskubermaticv1.ApplicationInstallation) error {
	appName := appDefinition.Name
	getOverrideValues, exists := SystemAppsValuesGenerators[appName]
	if !exists {
		return nil
	}

	values, err := appInstallation.Spec.GetParsedValues()
	if err != nil {
		return fmt.Errorf("failed to unmarshal CNI values: %w", err)
	}

	// If (and only if) existing values is empty, use the initial values
	if len(values) == 0 {
		initialValues, err := appDefinition.Spec.GetParsedDefaultValues()
		if err != nil {
			return fmt.Errorf("failed to unmarshal ApplicationDefinition default values: %w", err)
		}
		values = initialValues
	}

	if values == nil {
		values = map[string]any{}
	}

	overrideValues := getOverrideValues(appInstallation, r.overwriteRegistry)

	if err := mergo.Merge(&values, overrideValues, mergo.WithOverride); err != nil {
		return fmt.Errorf("failed to merge application values: %w", err)
	}

	rawValues, err := yaml.Marshal(values)
	if err != nil {
		return fmt.Errorf("failed to marshal Helm values for %s: %w", appName, err)
	}

	// This runs on every reconcile, so an unchanged values block must not cause a write.
	valuesCleared := len(appInstallation.Spec.Values.Raw) == 0 || string(appInstallation.Spec.Values.Raw) == "{}"
	if appInstallation.Spec.ValuesBlock == string(rawValues) && valuesCleared {
		return nil
	}

	// Update the valuesBlock field in-place
	appInstallation.Spec.ValuesBlock = string(rawValues)
	// Clear the deprecated .spec.values field to avoid conflicts
	appInstallation.Spec.Values = runtime.RawExtension{
		Raw: []byte("{}"),
	}

	return r.userClient.Update(ctx, appInstallation)
}
