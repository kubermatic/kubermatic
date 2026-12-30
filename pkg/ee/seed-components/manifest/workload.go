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
	"fmt"

	semverlib "github.com/Masterminds/semver/v3"
	"github.com/distribution/reference"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// ContainerRef names a container in the Pod template of a workload.
type ContainerRef struct {
	Kind      schema.GroupKind
	Name      string
	Container string
}

// PodSettings are settings for a workload. Only the ones that are set have an effect, and each of them
// replaces the complete setting in the manifest.
type PodSettings struct {
	ContainerRef

	Resources         *corev1.ResourceRequirements
	NodeSelector      map[string]string
	Affinity          *corev1.Affinity
	Tolerations       []corev1.Toleration
	PriorityClassName *string
}

// Apply changes the workload in the objects.
func (s PodSettings) Apply(objects []*unstructured.Unstructured) error {
	workload, pod, container := s.find(objects, "")
	if workload == nil || workload.GetName() != s.Name {
		return fmt.Errorf("the chart has no container %s in %s %s", s.Container, s.Kind.Kind, s.Name)
	}

	settings, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&corev1.PodSpec{
		NodeSelector: s.NodeSelector,
		Affinity:     s.Affinity,
		Tolerations:  s.Tolerations,
	})
	if err != nil {
		return fmt.Errorf("failed to convert settings of %s: %w", s.Name, err)
	}
	// PodSpec omits empty maps and slices, but an explicit empty setting clears the chart default.
	if s.NodeSelector != nil && len(s.NodeSelector) == 0 {
		delete(pod, "nodeSelector")
	}
	if s.Tolerations != nil && len(s.Tolerations) == 0 {
		delete(pod, "tolerations")
	}
	if s.PriorityClassName != nil {
		pod["priorityClassName"] = *s.PriorityClassName
	}
	for _, key := range []string{"nodeSelector", "affinity", "tolerations"} {
		if value, ok := settings[key]; ok {
			pod[key] = value
		}
	}

	if s.Resources != nil {
		resources, err := runtime.DefaultUnstructuredConverter.ToUnstructured(s.Resources)
		if err != nil {
			return fmt.Errorf("failed to convert resources of %s: %w", s.Name, err)
		}
		container["resources"] = resources
	}

	return nil
}

// Version returns the tag of the container's image. It is empty if the container does not exist, or if its
// image has no tag.
func (c ContainerRef) Version(objects []*unstructured.Unstructured, namespace string) string {
	_, _, container := c.find(objects, namespace)
	image, _ := container["image"].(string)

	return imageVersion(image)
}

func imageVersion(image string) string {
	named, err := reference.ParseNormalizedNamed(image)
	if err != nil {
		return ""
	}
	if tagged, ok := named.(reference.Tagged); ok {
		return tagged.Tag()
	}

	return ""
}

// Workload finds the object that runs this container.
func (c ContainerRef) Workload(objects []*unstructured.Unstructured, namespace string) *unstructured.Unstructured {
	workload, _, _ := c.find(objects, namespace)
	return workload
}

// InstalledVersion reads the workload of a possibly interrupted installation.
func (owner Owner) InstalledVersion(ctx context.Context, reader ctrlruntimeclient.Reader, c ContainerRef, objects []*unstructured.Unstructured, namespace string) (string, error) {
	object := c.Workload(objects, namespace)
	if object == nil {
		return "", nil
	}
	current := newWorkload(object)
	if current == nil {
		return "", nil
	}
	if err := reader.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(object), current); err != nil {
		return "", ctrlruntimeclient.IgnoreNotFound(err)
	}
	if !owner.Applied(current) {
		return "", nil
	}
	for _, container := range podTemplate(current).Spec.Containers {
		if container.Name == c.Container {
			return imageVersion(container.Image), nil
		}
	}

	return "", nil
}

// find prefers the chart name. A custom manifest may rename the workload if the container identifies it.
func (c ContainerRef) find(objects []*unstructured.Unstructured, namespace string) (workload *unstructured.Unstructured, pod, container map[string]any) {
	ambiguous := false
	for _, object := range objects {
		if object.GroupVersionKind().GroupKind() != c.Kind || (namespace != "" && object.GetNamespace() != "" && object.GetNamespace() != namespace) {
			continue
		}
		value, _, _ := unstructured.NestedFieldNoCopy(object.Object, "spec", "template", "spec")
		spec, _ := value.(map[string]any)
		containers, _ := spec["containers"].([]any)
		for _, candidate := range containers {
			match, ok := candidate.(map[string]any)
			if !ok || match["name"] != c.Container {
				continue
			}
			if object.GetName() == c.Name {
				return object, spec, match
			}
			ambiguous = workload != nil
			workload, pod, container = object, spec, match
		}
	}
	if ambiguous {
		return nil, nil, nil
	}
	return workload, pod, container
}

// IsOlder returns false if one of the versions is not a semantic version.
func IsOlder(version, than string) bool {
	a, err := semverlib.NewVersion(version)
	if err != nil {
		return false
	}
	b, err := semverlib.NewVersion(than)
	if err != nil {
		return false
	}

	return a.LessThan(b)
}
