/*
Copyright 2020 The Kubermatic Kubernetes Platform contributors.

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

package flatcar

import (
	"context"
	"fmt"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	userclustercontrollermanager "k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager"
	"k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager/flatcar/resources"
	nodelabelerapi "k8c.io/kubermatic/v2/pkg/controller/user-cluster-controller-manager/node-labeler/api"
	controllerutil "k8c.io/kubermatic/v2/pkg/controller/util"
	predicateutil "k8c.io/kubermatic/v2/pkg/controller/util/predicate"
	"k8c.io/kubermatic/v2/pkg/resources/reconciling/modifier"
	"k8c.io/kubermatic/v2/pkg/resources/registry"
	"k8c.io/reconciler/pkg/reconciling"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/manager"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	// This controller is responsible for ensuring that the flatcar-linux-update-operator
	// is installed when we have a healthy (running) flatcar node in our cluster.
	ControllerName = "kkp-flatcar-controller"

	operatorNamespace = metav1.NamespaceSystem
)

type Reconciler struct {
	ctrlruntimeclient.Client

	seedClient        ctrlruntimeclient.Client
	clusterName       string
	overwriteRegistry string
	updateWindow      kubermaticv1.UpdateWindow
	operatorDisabled  bool
	clusterIsPaused   userclustercontrollermanager.IsPausedChecker
}

func Add(mgr, seedMgr manager.Manager, clusterName string, overwriteRegistry string, updateWindow kubermaticv1.UpdateWindow, operatorDisabled bool, clusterIsPaused userclustercontrollermanager.IsPausedChecker) error {
	reconciler := &Reconciler{
		Client:            mgr.GetClient(),
		seedClient:        seedMgr.GetClient(),
		clusterName:       clusterName,
		overwriteRegistry: overwriteRegistry,
		updateWindow:      updateWindow,
		operatorDisabled:  operatorDisabled,
		clusterIsPaused:   clusterIsPaused,
	}

	_, err := builder.ControllerManagedBy(mgr).
		Named(ControllerName).
		Watches(&corev1.Node{}, controllerutil.EnqueueConst(""), builder.WithPredicates(predicateutil.ByLabel(nodelabelerapi.DistributionLabelKey, nodelabelerapi.FlatcarLabelValue))).
		Build(reconciler)

	return err
}

func (r *Reconciler) Reconcile(ctx context.Context, _ reconcile.Request) (reconcile.Result, error) {
	paused, err := r.clusterIsPaused(ctx)
	if err != nil {
		return reconcile.Result{}, fmt.Errorf("failed to check cluster pause status: %w", err)
	}
	if paused {
		return reconcile.Result{}, nil
	}

	if r.operatorDisabled {
		if err := r.cleanupUpdateOperatorResources(ctx); err != nil {
			return reconcile.Result{}, fmt.Errorf("failed to clean up UpdateOperator resources: %w", err)
		}

		return reconcile.Result{}, nil
	}

	var nodeList corev1.NodeList
	if err := r.List(ctx, &nodeList,
		ctrlruntimeclient.MatchingLabels{nodelabelerapi.DistributionLabelKey: nodelabelerapi.FlatcarLabelValue},
	); err != nil {
		return reconcile.Result{}, fmt.Errorf("failed to list nodes: %w", err)
	}

	// filter out any Flatcar nodes that are already being deleted
	var nodes []corev1.Node
	for _, node := range nodeList.Items {
		if node.DeletionTimestamp == nil {
			nodes = append(nodes, node)
		}
	}

	if len(nodes) == 0 {
		if err := r.cleanupUpdateOperatorResources(ctx); err != nil {
			return reconcile.Result{}, fmt.Errorf("failed to clean up UpdateOperator resources: %w", err)
		}
	} else {
		if err := r.reconcileUpdateOperatorResources(ctx); err != nil {
			return reconcile.Result{}, fmt.Errorf("failed to reconcile the UpdateOperator resources: %w", err)
		}
	}

	return reconcile.Result{}, nil
}

func (r *Reconciler) cleanupUpdateOperatorResources(ctx context.Context) error {
	return resources.EnsureAllDeleted(ctx, r, operatorNamespace)
}

// reconcileUpdateOperatorResources deploys the FlatcarUpdateOperator
// https://github.com/flatcar/flatcar-linux-update-operator
func (r *Reconciler) reconcileUpdateOperatorResources(ctx context.Context) error {
	cluster := &kubermaticv1.Cluster{}
	if err := r.seedClient.Get(ctx, types.NamespacedName{Name: r.clusterName}, cluster); err != nil {
		return fmt.Errorf("failed to get cluster %q: %w", r.clusterName, err)
	}

	var workloadTolerations []corev1.Toleration
	if workloads := cluster.Spec.ComponentsOverride.UserClusterWorkloads; workloads != nil {
		workloadTolerations = workloads.Tolerations
	}

	saReconcilers := []reconciling.NamedServiceAccountReconcilerFactory{
		resources.OperatorServiceAccountReconciler(),
		resources.AgentServiceAccountReconciler(),
	}
	if err := reconciling.ReconcileServiceAccounts(ctx, saReconcilers, operatorNamespace, r); err != nil {
		return fmt.Errorf("failed to reconcile the ServiceAccounts: %w", err)
	}

	roleReconcilers := []reconciling.NamedRoleReconcilerFactory{
		resources.OperatorRoleReconciler(),
	}
	if err := reconciling.ReconcileRoles(ctx, roleReconcilers, operatorNamespace, r); err != nil {
		return fmt.Errorf("failed to reconcile the Roles: %w", err)
	}

	rbReconcilers := []reconciling.NamedRoleBindingReconcilerFactory{
		resources.OperatorRoleBindingReconciler(operatorNamespace),
		resources.AgentRoleBindingReconciler(operatorNamespace),
	}
	if err := reconciling.ReconcileRoleBindings(ctx, rbReconcilers, operatorNamespace, r); err != nil {
		return fmt.Errorf("failed to reconcile the RoleBindings: %w", err)
	}

	crReconcilers := []reconciling.NamedClusterRoleReconcilerFactory{
		resources.OperatorClusterRoleReconciler(),
		resources.AgentClusterRoleReconciler(),
	}
	if err := reconciling.ReconcileClusterRoles(ctx, crReconcilers, metav1.NamespaceNone, r); err != nil {
		return fmt.Errorf("failed to reconcile the ClusterRoles: %w", err)
	}

	crbReconcilers := []reconciling.NamedClusterRoleBindingReconcilerFactory{
		resources.OperatorClusterRoleBindingReconciler(operatorNamespace),
		resources.AgentClusterRoleBindingReconciler(operatorNamespace),
	}
	if err := reconciling.ReconcileClusterRoleBindings(ctx, crbReconcilers, metav1.NamespaceNone, r); err != nil {
		return fmt.Errorf("failed to reconcile the ClusterRoleBindings: %w", err)
	}

	depReconcilers := []reconciling.NamedDeploymentReconcilerFactory{
		resources.OperatorDeploymentReconciler(registry.GetImageRewriterFunc(r.overwriteRegistry), r.updateWindow),
	}
	revisionHistoryLimit := modifier.RevisionHistoryLimit(2)
	tolerations := modifier.Tolerations(workloadTolerations)
	err := reconciling.ReconcileDeployments(ctx, depReconcilers, operatorNamespace, r, revisionHistoryLimit, tolerations)
	if err != nil {
		return fmt.Errorf("failed to reconcile the Deployments: %w", err)
	}

	dsReconcilers := []reconciling.NamedDaemonSetReconcilerFactory{
		resources.AgentDaemonSetReconciler(registry.GetImageRewriterFunc(r.overwriteRegistry)),
	}
	if err := reconciling.ReconcileDaemonSets(ctx, dsReconcilers, operatorNamespace, r, revisionHistoryLimit, tolerations); err != nil {
		return fmt.Errorf("failed to reconcile the DaemonSets: %w", err)
	}

	return nil
}
