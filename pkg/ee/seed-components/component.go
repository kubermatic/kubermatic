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
	"slices"

	"helm.sh/helm/v3/pkg/chartutil"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"
	"k8c.io/kubermatic/v2/pkg/resources/registry"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// Component describes a component that KKP installs on a Seed cluster from a Helm chart.
// Only the component itself knows the settings of the Seed that belong to it.
type Component struct {
	Name kubermaticv1.SeedComponentName
	// Chart is the folder of the chart below the charts directory.
	Chart string
	// Namespace is the namespace on the Seed cluster. It belongs to the component alone.
	Namespace string
	// Documentation is the URL of the page for administrators.
	Documentation string
	// MainContainer runs the image whose tag is the version of the component.
	MainContainer manifest.ContainerRef
	// VersionValue is the path of the value for the tag of that image.
	VersionValue string
	// DigestValue is the path of the value that replaces the tag with a digest.
	DigestValue string

	// Enabled returns true if the component must run on the Seed cluster.
	Enabled func(seed *kubermaticv1.Seed) bool
	// Customization returns the references to the values and the manifest of the customer.
	Customization func(seed *kubermaticv1.Seed) kubermaticv1.ComponentCustomization
	// SecretNames returns the other Secrets in the KKP namespace on the master cluster that the Seed
	// refers to.
	SecretNames func(seed *kubermaticv1.Seed) []string
	// Values returns the values of KKP for the chart. It also refuses values of the customer that would
	// break the component.
	Values func(input *Input) (*manifest.Values, error)
	// PodSettings returns the settings from the Seed that KKP sets in the rendered objects.
	PodSettings func(seed *kubermaticv1.Seed) []manifest.PodSettings
	// Objects returns the objects that KKP installs beside the ones from the chart.
	Objects func(input *Input) ([]ctrlruntimeclient.Object, error)

	// Keep are the kinds that KKP never deletes, in addition to CRDs and namespaces.
	Keep []schema.GroupKind
	// KeepWhenDisabled are the kinds that also stay when the component is turned off.
	KeepWhenDisabled []schema.GroupKind

	// WatchedKinds are the kinds from the CRDs of the component that Busy and Usable read.
	WatchedKinds []ctrlruntimeclient.Object
	// Changed returns true if the change of an object of the watched kinds is relevant.
	Changed func(oldObject, newObject ctrlruntimeclient.Object) bool

	// Busy returns a NotReadyError if the component does something that a restart would break.
	Busy func(ctx context.Context, seedClient ctrlruntimeclient.Client) error

	// ReadyCondition tells if the component runs with the wanted configuration.
	ReadyCondition kubermaticv1.SeedConditionType
	// UsableCondition tells if the component, once it runs, also does its work.
	UsableCondition kubermaticv1.SeedConditionType
	// Usable returns a NotReadyError for the reason why UsableCondition is false.
	Usable func(ctx context.Context, seedClient ctrlruntimeclient.Client) error
}

func (c Component) keptOnDisable() []schema.GroupKind {
	return slices.Concat(c.Keep, c.KeepWhenDisabled)
}

// Input is everything that a component needs to create its values and objects.
type Input struct {
	Seed   *kubermaticv1.Seed
	Config *kubermaticv1.KubermaticConfiguration
	// CABundle contains the PEM encoded certificates of the KKP CA bundle.
	CABundle string
	// Secrets contains the Secrets from SecretNames by their name.
	Secrets map[string]*corev1.Secret
	// CustomValues are the values of the customer. They can be empty.
	CustomValues chartutil.Values
	// ChartValues are the default values of the chart and its dependencies.
	ChartValues chartutil.Values
	// RewriteImage applies the registry from the KubermaticConfiguration.
	RewriteImage registry.ImageRewriter
}

// Reasons for a condition that is false.
const (
	ReasonResourceOwnershipConflict = "ResourceOwnershipConflict"
	ReasonSecretInvalid             = "SecretInvalid"
	ReasonCRDMissing                = "CRDMissing"
	ReasonWaitingForCRDs            = "WaitingForCRDs"
	ReasonNotRunning                = "NotRunning"
	ReasonDowngradeRefused          = "DowngradeRefused"
	// ReasonReconcilingFailed is used for all errors that KKP retries.
	ReasonReconcilingFailed = "ReconcilingFailed"
)

// NotReadyError is a state that does not get better with a retry. The controller shows it in the Seed and
// waits for the next event. The message must not contain content of a Secret.
type NotReadyError struct {
	Reason  string
	Message string
}

func (e *NotReadyError) Error() string {
	return e.Message
}
