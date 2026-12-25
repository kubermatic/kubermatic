//go:build ee

/*
                  Kubermatic Enterprise Read-Only License
                         Version 1.0 ("KERO-1.0”)
                     Copyright © 2024 Kubermatic GmbH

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

package resources

import (
	"strconv"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
)

const (
	TenantNamespacePattern = "tenant-%s"

	// WebhookServiceName is the name of the Service in front of the CCM webhook.
	WebhookServiceName = "kubelb-ccm-webhook"
	// WebhookServingCertSecretName is the name of the Secret with the serving certificate of the CCM webhook.
	// It exists only while the webhook is enabled. The user-cluster-controller-manager keeps the webhook
	// registration in the user cluster only as long as this Secret exists.
	WebhookServingCertSecretName = "kubelb-ccm-webhook-serving-cert"
	// WebhookFailurePolicyAnnotation carries the effective failure policy on the serving certificate Secret.
	WebhookFailurePolicyAnnotation = "kubermatic.k8c.io/kubelb-webhook-failure-policy"
)

// WebhookFailurePolicy returns the effective failure policy of the CCM webhook, and whether the webhook is
// enabled at all. If the datacenter or the cluster disables the webhook, it is off.
func WebhookFailurePolicy(cluster *kubermaticv1.KubeLB, dc *kubermaticv1.KubeLBDatacenterSettings) (admissionregistrationv1.FailurePolicyType, bool) {
	if (dc != nil && dc.DisableWebhook) || (cluster != nil && cluster.DisableWebhook) {
		return "", false
	}

	// in this mode, the CCM only converts Ingresses and does not start the webhook server.
	if value, ok := LookupExtraArg(ExtraArgs(cluster, dc), "ingress-conversion-only"); ok {
		if conversionOnly, err := strconv.ParseBool(value); err == nil && conversionOnly {
			return "", false
		}
	}

	if cluster != nil && cluster.WebhookFailurePolicy != "" {
		return cluster.WebhookFailurePolicy, true
	}
	if dc != nil && dc.WebhookFailurePolicy != "" {
		return dc.WebhookFailurePolicy, true
	}

	return admissionregistrationv1.Ignore, true
}

// ExtraArgs returns the additional CCM flags. The flags of the cluster replace those of the datacenter.
func ExtraArgs(cluster *kubermaticv1.KubeLB, dc *kubermaticv1.KubeLBDatacenterSettings) map[string]string {
	if cluster != nil && cluster.ExtraArgs != nil {
		return cluster.ExtraArgs
	}
	if dc != nil {
		return dc.ExtraArgs
	}
	return nil
}

// LookupExtraArg finds a flag in the extra args. KKP adds one dash to each key, so a key that already
// starts with a dash is a valid flag, too. If both exist, the key without the dash wins, because KKP sorts
// the keys and the CCM uses the last value.
func LookupExtraArg(extraArgs map[string]string, name string) (string, bool) {
	for _, key := range []string{name, "-" + name} {
		if value, ok := extraArgs[key]; ok {
			return value, true
		}
	}
	return "", false
}
