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
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/operator/common"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"
	"k8c.io/kubermatic/v2/pkg/resources"
	"k8c.io/kubermatic/v2/pkg/resources/certificates"
	"k8c.io/kubermatic/v2/pkg/resources/registry"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// The customer cannot choose the keys. Users of KKP can store text in other Secrets of the KKP namespace, but
// not with these keys, so they cannot use them to get access to a Seed cluster.
const (
	valuesKey    = "values.yaml"
	manifestsKey = "manifests.yaml"
)

// wantedManifest is what KKP wants to install.
type wantedManifest struct {
	objects []*unstructured.Unstructured
	source  kubermaticv1.SeedComponentManifestSource
	// version is empty if it is not known.
	version        string
	shippedVersion string
	// customVersion means that the customer chose the version.
	customVersion bool
	// neededCRDs are the names of all CRDs that the component needs.
	neededCRDs []string
	warnings   []kubermaticv1.SeedComponentWarning
	// customSource tells where the settings of the customer are. It is empty if there are none.
	customSource string
}

// explain adds the place of the customer's settings to an error, because the error itself can only name the
// object and the field.
func (w *wantedManifest) explain(err error) error {
	if w.customSource == "" {
		return err
	}

	return fmt.Errorf("%w. The object is possibly changed by %s", err, w.customSource)
}

func (r *reconciler) buildManifest(ctx context.Context, seed *kubermaticv1.Seed, cluster *seedCluster, component Component) (*wantedManifest, error) {
	secrets, err := r.getSecrets(ctx, seed.Namespace, allSecretNames(component, seed))
	if err != nil {
		return nil, err
	}

	ch, err := manifest.LoadChart(filepath.Join(r.chartsDirectory, component.Chart))
	if err != nil {
		return nil, err
	}
	chartValues, err := chartutil.CoalesceValues(ch, nil)
	if err != nil {
		return nil, fmt.Errorf("failed to read the values of the chart: %w", err)
	}
	shippedVersion, err := chartValues.PathValue(component.VersionValue)
	if err != nil {
		return nil, fmt.Errorf("failed to read the version from the chart: %w", err)
	}
	neededCRDs, err := manifest.CRDNames(ch)
	if err != nil {
		return nil, err
	}

	wanted := &wantedManifest{
		source:         kubermaticv1.SeedComponentManifestChart,
		shippedVersion: fmt.Sprint(shippedVersion),
		neededCRDs:     neededCRDs,
	}

	customization := component.Customization(seed)
	if ref := customization.ManifestsSecretRef; ref != nil {
		err = wanted.useCustomManifest(component, secrets[ref.Name])
	} else {
		if ref := customization.ValuesSecretRef; ref != nil {
			wanted.source = kubermaticv1.SeedComponentManifestChartWithValues
			wanted.customSource = describeKey(secrets[ref.Name], valuesKey)
		}
		err = r.renderChart(ctx, seed, cluster, component, ch, chartValues, secrets, wanted)
	}
	if err != nil {
		return nil, err
	}

	wanted.version = component.MainContainer.Version(wanted.objects, component.Namespace)

	return wanted, nil
}

// useCustomManifest takes all objects from the customer. KKP adds only the namespace.
func (w *wantedManifest) useCustomManifest(component Component, secret *corev1.Secret) error {
	w.source = kubermaticv1.SeedComponentManifestCustom
	w.customSource = describeKey(secret, manifestsKey)
	w.customVersion = true

	content, err := readKey(secret, manifestsKey)
	if err != nil {
		return err
	}
	objects, err := manifest.Parse(content)
	if err != nil {
		return invalidKey(secret, manifestsKey, err)
	}
	if len(objects) == 0 {
		return invalidKey(secret, manifestsKey, errors.New("it contains no objects"))
	}

	if err := validateWorkload(component, objects); err != nil {
		return invalidKey(secret, manifestsKey, err)
	}

	// all other objects can need the namespaces
	var namespaces, others []*unstructured.Unstructured
	hasNamespace := false
	for _, object := range objects {
		if object.GroupVersionKind() == corev1.SchemeGroupVersion.WithKind("Namespace") {
			namespaces = append(namespaces, object)
			hasNamespace = hasNamespace || object.GetName() == component.Namespace
		} else {
			others = append(others, object)
		}
	}
	if !hasNamespace {
		namespaces = append(namespaces, newNamespace(component.Namespace))
	}
	w.objects = slices.Concat(namespaces, others)

	return nil
}

func validateWorkload(component Component, objects []*unstructured.Unstructured) error {
	main := component.MainContainer
	workload := main.Workload(objects, component.Namespace)
	if workload == nil {
		return fmt.Errorf("expected one %s with container %s in namespace %s", main.Kind.Kind, main.Container, component.Namespace)
	}
	replicas, found, err := unstructured.NestedInt64(workload.Object, "spec", "replicas")
	if err != nil || (found && replicas < 1) {
		return fmt.Errorf("%s %s must have at least one replica", main.Kind.Kind, workload.GetName())
	}

	return nil
}

func (r *reconciler) renderChart(
	ctx context.Context,
	seed *kubermaticv1.Seed,
	cluster *seedCluster,
	component Component,
	ch *chart.Chart,
	chartValues chartutil.Values,
	secrets map[string]*corev1.Secret,
	wanted *wantedManifest,
) error {
	config, err := r.configGetter(ctx)
	if err != nil {
		return fmt.Errorf("failed to get KubermaticConfiguration: %w", err)
	}
	caBundle, err := certificates.GlobalCABundle(ctx, r.masterClient, config)
	if err != nil {
		return err
	}

	input := &Input{
		Seed:         seed,
		Config:       config,
		CABundle:     caBundle.Data[resources.CABundleConfigMapKey],
		Secrets:      secrets,
		ChartValues:  chartValues,
		RewriteImage: registry.GetImageRewriterFunc(config.Spec.UserCluster.OverwriteRegistry),
	}

	var valuesSecret *corev1.Secret
	if ref := component.Customization(seed).ValuesSecretRef; ref != nil {
		valuesSecret = secrets[ref.Name]
		content, err := readKey(valuesSecret, valuesKey)
		if err != nil {
			return err
		}
		input.CustomValues, err = manifest.ParseValues(content)
		if err != nil {
			return invalidKey(valuesSecret, valuesKey, err)
		}
	}

	kkpValues, err := component.Values(input)
	if err != nil {
		return input.failure(err, "failed to prepare chart values", wanted.customSource)
	}
	values, err := kkpValues.Merge(input.CustomValues)
	if err != nil {
		if valuesSecret == nil {
			return input.failure(err, "failed to merge chart values", "")
		}
		return invalidKey(valuesSecret, valuesKey, err)
	}
	for _, path := range kkpValues.Ignored(ch, input.CustomValues) {
		wanted.warnings = append(wanted.warnings, kubermaticv1.SeedComponentWarning{
			Reason:  kubermaticv1.SeedComponentValueIgnored,
			Message: fmt.Sprintf("The value %s in %s has no effect, because the chart does not know it or KKP needs another value", path, wanted.customSource),
		})
	}
	wanted.customVersion = hasValue(input.CustomValues, component.VersionValue) || hasValue(input.CustomValues, component.DigestValue)

	capabilities, err := manifest.Capabilities(cluster.discovery)
	if err != nil {
		return err
	}
	rendered, err := manifest.Render(ch, string(component.Name), component.Namespace, values, capabilities)
	if err != nil {
		safe := manifest.SafeRenderError(err)
		if valuesSecret != nil {
			return invalidKey(valuesSecret, valuesKey, safe)
		}
		return input.failure(err, safe.Error(), "")
	}
	if err := validateWorkload(component, rendered); err != nil {
		if valuesSecret != nil {
			return invalidKey(valuesSecret, valuesKey, err)
		}
		return fmt.Errorf("invalid chart %s: %w", component.Chart, err)
	}
	for _, settings := range component.PodSettings(seed) {
		if err := settings.Apply(rendered); err != nil {
			return err
		}
	}

	extraObjects, err := component.Objects(input)
	if err != nil {
		return input.failure(err, "failed to prepare component objects", wanted.customSource)
	}
	if config.Spec.ImagePullSecret != "" {
		pullSecret, err := pullSecret(config, component.Namespace)
		if err != nil {
			return err
		}
		extraObjects = append(extraObjects, pullSecret)
	}

	wanted.objects = append(wanted.objects, newNamespace(component.Namespace))
	for _, object := range extraObjects {
		converted, err := toUnstructured(cluster.client, object)
		if err != nil {
			return err
		}
		wanted.objects = append(wanted.objects, converted)
	}
	wanted.objects = append(wanted.objects, rendered...)

	return nil
}

// only NotReadyError is safe to show. Even a wrapper around it can contain Secret data.
func (in *Input) failure(err error, message, source string) error {
	var notReady *NotReadyError
	if errors.As(err, &notReady) {
		if source == "" {
			return notReady
		}
		return &NotReadyError{Reason: notReady.Reason, Message: fmt.Sprintf("%s. See %s", notReady.Message, source)}
	}
	if source != "" {
		return fmt.Errorf("%s. Check %s", message, source)
	}
	if len(in.Secrets) > 0 {
		return fmt.Errorf("%s. Check Secrets: %s", message, strings.Join(slices.Sorted(maps.Keys(in.Secrets)), ", "))
	}
	return errors.New(message)
}

func hasValue(values chartutil.Values, path string) bool {
	value, err := values.PathValue(path)

	return err == nil && value != nil && value != ""
}

// allSecretNames returns the Secrets on the master cluster that the component uses.
func allSecretNames(component Component, seed *kubermaticv1.Seed) []string {
	names := component.SecretNames(seed)
	customization := component.Customization(seed)
	for _, ref := range []*kubermaticv1.SecretNameReference{customization.ValuesSecretRef, customization.ManifestsSecretRef} {
		if ref != nil {
			names = append(names, ref.Name)
		}
	}

	return names
}

func (r *reconciler) getSecrets(ctx context.Context, namespace string, names []string) (map[string]*corev1.Secret, error) {
	secrets := make(map[string]*corev1.Secret, len(names))
	for _, name := range names {
		key := types.NamespacedName{Namespace: namespace, Name: name}
		secret := &corev1.Secret{}
		if err := r.masterClient.Get(ctx, key, secret); err != nil {
			if apierrors.IsNotFound(err) {
				return nil, &NotReadyError{
					Reason:  ReasonSecretInvalid,
					Message: fmt.Sprintf("Secret %s does not exist on the master cluster", key),
				}
			}
			return nil, fmt.Errorf("failed to get Secret %s: %w", key, err)
		}
		secrets[name] = secret
	}

	return secrets, nil
}

func describeKey(secret *corev1.Secret, key string) string {
	return fmt.Sprintf("key %s of Secret %s", key, ctrlruntimeclient.ObjectKeyFromObject(secret))
}

func invalidKey(secret *corev1.Secret, key string, err error) error {
	return &NotReadyError{
		Reason:  ReasonSecretInvalid,
		Message: fmt.Sprintf("The %s is invalid: %v", describeKey(secret, key), err),
	}
}

func readKey(secret *corev1.Secret, key string) ([]byte, error) {
	content, ok := secret.Data[key]
	if !ok {
		return nil, invalidKey(secret, key, errors.New("it does not exist"))
	}

	return content, nil
}

func newNamespace(name string) *unstructured.Unstructured {
	namespace := &unstructured.Unstructured{}
	namespace.SetGroupVersionKind(corev1.SchemeGroupVersion.WithKind("Namespace"))
	namespace.SetName(name)

	return namespace
}

func pullSecret(config *kubermaticv1.KubermaticConfiguration, namespace string) (*corev1.Secret, error) {
	name, reconciler := common.DockercfgSecretReconciler(config)()

	return reconciler(&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: namespace}})
}

func toUnstructured(client ctrlruntimeclient.Client, object ctrlruntimeclient.Object) (*unstructured.Unstructured, error) {
	gvk, err := client.GroupVersionKindFor(object)
	if err != nil {
		return nil, fmt.Errorf("failed to determine kind of %T: %w", object, err)
	}

	content, err := runtime.DefaultUnstructuredConverter.ToUnstructured(object)
	if err != nil {
		return nil, fmt.Errorf("failed to convert %T: %w", object, err)
	}

	converted := &unstructured.Unstructured{Object: content}
	converted.SetGroupVersionKind(gvk)

	return converted, nil
}

func versionWarnings(component Component, wanted *wantedManifest) []kubermaticv1.SeedComponentWarning {
	const advice = "Check that the image, its plugins and the CRDs fit together, see"

	switch wanted.version {
	case wanted.shippedVersion:
		return nil
	case "":
		return []kubermaticv1.SeedComponentWarning{{
			Reason:  kubermaticv1.SeedComponentVersionUnknown,
			Message: fmt.Sprintf("The version of %s is unknown, because its image has no tag. This version of KKP ships %s. %s %s", component.Name, wanted.shippedVersion, advice, component.Documentation),
		}}
	default:
		return []kubermaticv1.SeedComponentWarning{{
			Reason:  kubermaticv1.SeedComponentVersionDiffers,
			Message: fmt.Sprintf("The version of %s is %s, but this version of KKP ships %s. %s %s", component.Name, wanted.version, wanted.shippedVersion, advice, component.Documentation),
		}}
	}
}

func crdWarnings(component Component, wanted *wantedManifest, result *manifest.CRDResult) []kubermaticv1.SeedComponentWarning {
	const maxFields = 5

	source := "the chart of KKP"
	if wanted.source == kubermaticv1.SeedComponentManifestCustom {
		source = wanted.customSource
	}

	var warnings []kubermaticv1.SeedComponentWarning
	for _, name := range result.LeftBehind {
		warnings = append(warnings, kubermaticv1.SeedComponentWarning{
			Reason:  kubermaticv1.SeedComponentCRDLeftBehind,
			Message: fmt.Sprintf("The manifest for %s no longer includes the CRD %s. KKP keeps it because deleting it would delete all objects of this kind", component.Name, name),
		})
	}

	for _, name := range slices.Sorted(maps.Keys(result.NotReplaced)) {
		lost := result.NotReplaced[name]
		fields := strings.Join(lost[:min(len(lost), maxFields)], ", ")
		if len(lost) > maxFields {
			fields = fmt.Sprintf("%s and %d more", fields, len(lost)-maxFields)
		}
		warnings = append(warnings, kubermaticv1.SeedComponentWarning{
			Reason:  kubermaticv1.SeedComponentCRDNotReplaced,
			Message: fmt.Sprintf("KKP does not replace the CRD %s, because the one on the Seed cluster has fields or values that the one in %s does not have: %s", name, source, fields),
		})
	}

	return warnings
}
