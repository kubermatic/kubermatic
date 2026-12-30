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

package manifest

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"k8c.io/kubermatic/v2/pkg/kubernetes"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apiextensions-apiserver/pkg/apihelpers"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Owner is the name of the component that applies a manifest.
type Owner string

// the manager name also identifies the component during cleanup.
func (owner Owner) fieldManager() ctrlruntimeclient.FieldOwner {
	return ctrlruntimeclient.FieldOwner("kkp-seed-component-controller-" + owner)
}

var (
	crdKind        = apiextensionsv1.Kind("CustomResourceDefinition")
	namespaceKind  = corev1.SchemeGroupVersion.WithKind("Namespace").GroupKind()
	deploymentKind = appsv1.SchemeGroupVersion.WithKind("Deployment").GroupKind()
	daemonSetKind  = appsv1.SchemeGroupVersion.WithKind("DaemonSet").GroupKind()
)

// Apply returns the objects that the server accepted, including those before the first error.
func (owner Owner) Apply(ctx context.Context, client ctrlruntimeclient.Client, objects []*unstructured.Unstructured) ([]*unstructured.Unstructured, error) {
	applied := make([]*unstructured.Unstructured, 0, len(objects))
	for _, object := range objects {
		current, err := owner.apply(ctx, client, object)
		if err != nil {
			return applied, err
		}
		applied = append(applied, current)
	}

	return applied, nil
}

func (owner Owner) apply(ctx context.Context, client ctrlruntimeclient.Client, object *unstructured.Unstructured, opts ...ctrlruntimeclient.ApplyOption) (*unstructured.Unstructured, error) {
	// the client writes the answer of the server into the object
	object = object.DeepCopy()
	// an empty object gives the field manager nothing to own. Keep one field
	// for cleanup without changing customer labels or marking a shared namespace.
	if object.GroupVersionKind().GroupKind() != namespaceKind {
		if labels, _, err := unstructured.NestedMap(object.Object, "metadata", "labels"); err == nil && len(labels) == 0 {
			object.SetLabels(map[string]string{"kubermatic.k8c.io/managed-seed-component": "true"})
		}
	}
	opts = append(opts, owner.fieldManager(), ctrlruntimeclient.ForceOwnership)

	if err := client.Apply(ctx, ctrlruntimeclient.ApplyConfigurationFromUnstructured(object), opts...); err != nil {
		return nil, fmt.Errorf("failed to apply %s: %s", describe(object), safeReason(err))
	}

	return object, nil
}

// SetNamespace defaults missing namespaces and clears them for cluster-scoped objects. It returns an error
// if a kind exists neither in the cluster nor in the CRDs that will be applied with the objects.
func SetNamespace(client ctrlruntimeclient.Client, crds []*apiextensionsv1.CustomResourceDefinition, objects []*unstructured.Unstructured, namespace string) error {
	var unknown []string
	for _, object := range objects {
		namespaced, err := isNamespaced(client, crds, object)
		if meta.IsNoMatchError(err) {
			unknown = append(unknown, describe(object))
			continue
		}
		if err != nil {
			return fmt.Errorf("failed to determine scope of %s: %w", describe(object), err)
		}
		if !namespaced {
			object.SetNamespace("")
		} else if object.GetNamespace() == "" {
			object.SetNamespace(namespace)
		}
	}

	if len(unknown) > 0 {
		return fmt.Errorf("the Seed cluster does not know the kind of these objects: %s", strings.Join(unknown, ", "))
	}

	return nil
}

func isNamespaced(client ctrlruntimeclient.Client, crds []*apiextensionsv1.CustomResourceDefinition, object *unstructured.Unstructured) (bool, error) {
	gvk := object.GroupVersionKind()
	for _, crd := range crds {
		if crd.Spec.Group == gvk.Group && crd.Spec.Names.Kind == gvk.Kind && apihelpers.HasServedCRDVersion(crd, gvk.Version) {
			return crd.Spec.Scope == apiextensionsv1.NamespaceScoped, nil
		}
	}

	return client.IsObjectNamespaced(object)
}

// StopsPods returns true if replacing the older manifests with the objects would stop or replace running Pods.
// It compares the result of a dry run, so it does not depend on the defaults of Kubernetes, and also sees
// changes that others made. An invalid workload is an error, even if another one changes.
func (owner Owner) StopsPods(ctx context.Context, client ctrlruntimeclient.Client, saved []Saved, objects []*unstructured.Unstructured) (bool, error) {
	stops := false

	needed := idsOf(objects)
	for _, old := range saved {
		for _, object := range old.Objects {
			workload := newWorkload(object)
			if _, ok := needed[idOf(object)]; ok || workload == nil {
				continue
			}
			if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(object), workload); err == nil {
				stops = stops || owner.applied(workload)
			} else if !apierrors.IsNotFound(err) {
				return false, fmt.Errorf("failed to get %s: %w", describe(object), err)
			}
		}
	}

	for _, object := range objects {
		current := newWorkload(object)
		if current == nil {
			continue
		}

		if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(object), current); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return false, fmt.Errorf("failed to get %s: %w", describe(object), err)
		}

		planned, err := owner.apply(ctx, client, object, ctrlruntimeclient.DryRunAll)
		if err != nil {
			return false, err
		}

		wanted := newWorkload(object)
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(planned.Object, wanted); err != nil {
			return false, fmt.Errorf("failed to convert %s: %w", describe(object), err)
		}

		if !equality.Semantic.DeepEqual(podTemplate(current), podTemplate(wanted)) || replicas(wanted) < replicas(current) {
			stops = true
		}
	}

	return stops, nil
}

// NotRunning returns a text for each Deployment and DaemonSet that does not run completely yet.
// The objects must be the ones that Apply returned.
func NotRunning(applied []*unstructured.Unstructured, main *unstructured.Unstructured) ([]string, error) {
	var problems []string
	for _, object := range applied {
		workload := newWorkload(object)
		if workload == nil {
			continue
		}
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(object.Object, workload); err != nil {
			return nil, fmt.Errorf("failed to convert %s: %w", describe(object), err)
		}

		switch w := workload.(type) {
		case *appsv1.Deployment:
			// a rollout can be complete after another controller scaled the server to zero
			if main != nil && idOf(object) == idOf(main) && replicas(w) == 0 {
				problems = append(problems, fmt.Sprintf("%s has 0 replicas", describe(object)))
				continue
			}
			complete, err := kubernetes.IsDeploymentRolloutComplete(w, 0)
			if err != nil {
				problems = append(problems, err.Error())
			} else if !complete {
				problems = append(problems, fmt.Sprintf("%s has %d available Pods", describe(object), w.Status.AvailableReplicas))
			}
		case *appsv1.DaemonSet:
			status := w.Status
			if status.ObservedGeneration < w.Generation ||
				status.UpdatedNumberScheduled < status.DesiredNumberScheduled ||
				status.NumberAvailable < status.DesiredNumberScheduled {
				problems = append(problems, fmt.Sprintf("%s has %d of %d available Pods", describe(object), status.NumberAvailable, status.DesiredNumberScheduled))
			}
		}
	}

	return problems, nil
}

func newWorkload(object *unstructured.Unstructured) ctrlruntimeclient.Object {
	switch object.GroupVersionKind().GroupKind() {
	case deploymentKind:
		return &appsv1.Deployment{}
	case daemonSetKind:
		return &appsv1.DaemonSet{}
	default:
		return nil
	}
}

func podTemplate(workload ctrlruntimeclient.Object) corev1.PodTemplateSpec {
	if deployment, ok := workload.(*appsv1.Deployment); ok {
		return deployment.Spec.Template
	}

	return workload.(*appsv1.DaemonSet).Spec.Template
}

// replicas returns the wanted number of Pods. A DaemonSet has no such number.
func replicas(workload ctrlruntimeclient.Object) int32 {
	if deployment, ok := workload.(*appsv1.Deployment); ok {
		return ptr.Deref(deployment.Spec.Replicas, 1)
	}

	return 0
}

// Prune deletes the objects of older manifests that the new manifest does not have, and then the Secrets
// of the older manifests.
func (owner Owner) Prune(ctx context.Context, client ctrlruntimeclient.Client, saved []Saved, current *corev1.Secret, objects []*unstructured.Unstructured, keep []schema.GroupKind) error {
	needed := idsOf(objects)
	for _, old := range saved {
		if old.Secret.Name == current.Name {
			continue
		}

		old.Objects = slices.DeleteFunc(old.Objects, func(object *unstructured.Unstructured) bool {
			_, ok := needed[idOf(object)]
			return ok
		})
		if err := owner.Remove(ctx, client, old, keep); err != nil {
			return err
		}
	}

	return nil
}

// Remove deletes the objects of a manifest, and then its Secret. It never deletes CRDs, namespaces and the
// kinds in keep.
func (owner Owner) Remove(ctx context.Context, client ctrlruntimeclient.Client, saved Saved, keep []schema.GroupKind) error {
	if saved.Err != nil {
		return saved.Err
	}

	// start with the objects that were created last, so the Pods stop before they lose their permissions
	for _, object := range slices.Backward(saved.Objects) {
		kind := object.GroupVersionKind().GroupKind()
		if kind == crdKind || kind == namespaceKind || slices.Contains(keep, kind) {
			continue
		}

		// a saved manifest includes objects that a failed apply never reached. Check
		// ownership on the live object before deleting it, even for uncached kinds.
		current, err := getObject(ctx, client, object)
		if err != nil {
			return err
		}
		if current == nil {
			continue
		}
		if err := owner.deleteManaged(ctx, client, current); err != nil {
			return fmt.Errorf("failed to delete %s: %w", describe(object), err)
		}
	}

	return deleteSecret(ctx, client, saved.Secret)
}

func getObject(ctx context.Context, client ctrlruntimeclient.Client, object *unstructured.Unstructured) (*unstructured.Unstructured, error) {
	current := &unstructured.Unstructured{}
	current.SetGroupVersionKind(object.GroupVersionKind())
	if err := client.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(object), current); err != nil {
		if apierrors.IsNotFound(err) || meta.IsNoMatchError(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("failed to get %s: %w", describe(object), err)
	}
	return current, nil
}

// PruneKept deletes the objects of the kinds that KKP created in the namespace, and that the manifest does not
// have. No saved manifest contains objects that stayed when the component was turned off.
func (owner Owner) PruneKept(ctx context.Context, client ctrlruntimeclient.Client, kinds []schema.GroupKind, namespace string, objects []*unstructured.Unstructured) error {
	needed := idsOf(objects)
	for _, kind := range kinds {
		mapping, err := client.RESTMapper().RESTMapping(kind)
		if err != nil {
			return fmt.Errorf("failed to find %s: %w", kind, err)
		}
		// a typed list comes from the cache
		list, err := client.Scheme().New(mapping.GroupVersionKind.GroupVersion().WithKind(kind.Kind + "List"))
		if err != nil {
			return fmt.Errorf("failed to create a list of %s: %w", kind, err)
		}
		if err := client.List(ctx, list.(ctrlruntimeclient.ObjectList), ctrlruntimeclient.InNamespace(namespace)); err != nil {
			return fmt.Errorf("failed to list %s: %w", kind, err)
		}

		err = meta.EachListItem(list, func(item runtime.Object) error {
			object := item.(ctrlruntimeclient.Object)
			key := ctrlruntimeclient.ObjectKeyFromObject(object)
			if _, ok := needed[objectID{GroupKind: kind, ObjectKey: key}]; ok {
				return nil
			}
			if err := owner.deleteManaged(ctx, client, object); err != nil {
				return fmt.Errorf("failed to delete %s %s: %w", kind, key, err)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	return nil
}

// a customer who copies an object also copies its labels, but not its field managers.
func (owner Owner) applied(object ctrlruntimeclient.Object) bool {
	return slices.ContainsFunc(object.GetManagedFields(), func(entry metav1.ManagedFieldsEntry) bool {
		return entry.Manager == string(owner.fieldManager()) && entry.Operation == metav1.ManagedFieldsOperationApply
	})
}

func (owner Owner) deleteManaged(ctx context.Context, client ctrlruntimeclient.Client, object ctrlruntimeclient.Object) error {
	if !owner.applied(object) {
		return nil
	}

	uid := object.GetUID()
	err := client.Delete(ctx, object, ctrlruntimeclient.Preconditions{UID: &uid})
	if meta.IsNoMatchError(err) {
		return nil
	}
	return ctrlruntimeclient.IgnoreNotFound(err)
}

type objectID struct {
	schema.GroupKind
	ctrlruntimeclient.ObjectKey
}

func idOf(object *unstructured.Unstructured) objectID {
	return objectID{
		GroupKind: object.GroupVersionKind().GroupKind(),
		ObjectKey: ctrlruntimeclient.ObjectKeyFromObject(object),
	}
}

func idsOf(objects []*unstructured.Unstructured) map[objectID]struct{} {
	ids := make(map[objectID]struct{}, len(objects))
	for _, object := range objects {
		ids[idOf(object)] = struct{}{}
	}

	return ids
}

// Ownership records the objects each component has installed or wants to install on one Seed.
type Ownership struct {
	saved      map[objectID][]Owner
	wanted     map[objectID][]Owner
	kept       map[schema.GroupKind][]Owner
	incomplete []Owner
}

func NewOwnership() *Ownership {
	return &Ownership{
		saved:  map[objectID][]Owner{},
		wanted: map[objectID][]Owner{},
		kept:   map[schema.GroupKind][]Owner{},
	}
}

func (o *Ownership) Add(owner Owner, saved []Saved, objects []*unstructured.Unstructured, keep []schema.GroupKind, missing bool) {
	for _, revision := range saved {
		if revision.Err != nil {
			missing = true
			continue
		}
		for _, object := range revision.Objects {
			id := idOf(object)
			o.saved[id] = append(o.saved[id], owner)
		}
	}
	if missing {
		o.incomplete = append(o.incomplete, owner)
	}
	for _, object := range objects {
		id := idOf(object)
		o.wanted[id] = append(o.wanted[id], owner)
	}
	for _, kind := range keep {
		o.kept[kind] = append(o.kept[kind], owner)
	}
}

// Conflict gives an existing owner priority. Without one, all competing requests fail.
func (o *Ownership) Conflict(ctx context.Context, client ctrlruntimeclient.Client, owner Owner, objects []*unstructured.Unstructured) (string, error) {
	other := func(peer Owner) bool { return peer != owner }
	for _, object := range objects {
		id := idOf(object)
		if id.GroupKind == crdKind || id.GroupKind == namespaceKind {
			continue
		}

		owners, known := o.saved[id]
		// a retained object or a lost inventory can leave a live owner without a reservation
		if !known {
			candidates := slices.Concat(o.kept[id.GroupKind], o.incomplete, o.wanted[id])
			if !slices.ContainsFunc(candidates, other) {
				continue
			}
			current, err := getObject(ctx, client, object)
			if err != nil {
				return "", err
			}
			for _, peer := range candidates {
				if current != nil && peer.applied(current) {
					owners = append(owners, peer)
				}
			}
			o.saved[id] = owners
		}
		if len(owners) == 0 {
			owners = o.wanted[id]
		}
		slices.Sort(owners)
		for _, peer := range owners {
			if peer != owner {
				return fmt.Sprintf("%s is also claimed by component %s", describe(object), peer), nil
			}
		}
	}
	return "", nil
}

func describe(object *unstructured.Unstructured) string {
	name := object.GetName()
	if namespace := object.GetNamespace(); namespace != "" {
		name = namespace + "/" + name
	}

	return object.GetKind() + " " + name
}

// safeReason describes an error of the API server without its message, because the message can quote
// a value of the object, for example a password.
func safeReason(err error) string {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return err.Error()
	}

	reason := string(apierrors.ReasonForError(err))
	if reason == "" {
		reason = fmt.Sprintf("status code %d", status.Status().Code)
	}

	var fields []string
	if details := status.Status().Details; details != nil {
		for _, cause := range details.Causes {
			fields = append(fields, fmt.Sprintf("%s: %s", cause.Field, cause.Type))
		}
	}
	if len(fields) > 0 {
		reason += " (" + strings.Join(fields, ", ") + ")"
	}

	return reason
}
