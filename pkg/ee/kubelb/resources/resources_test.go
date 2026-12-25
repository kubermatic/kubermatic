//go:build ee

/*
                  Kubermatic Enterprise Read-Only License
                         Version 1.0 ("KERO-1.0”)
                     Copyright © 2021 Kubermatic GmbH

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
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
)

func TestWebhookFailurePolicy(t *testing.T) {
	const (
		ignore = admissionregistrationv1.Ignore
		fail   = admissionregistrationv1.Fail
	)
	conversionOnly := func(key, value string) map[string]string { return map[string]string{key: value} }

	for _, test := range []struct {
		name    string
		cluster *kubermaticv1.KubeLB
		dc      *kubermaticv1.KubeLBDatacenterSettings
		want    admissionregistrationv1.FailurePolicyType
		wantOff bool
	}{
		{name: "nothing configured", want: ignore},
		{name: "empty settings", cluster: &kubermaticv1.KubeLB{}, dc: &kubermaticv1.KubeLBDatacenterSettings{}, want: ignore},
		{name: "datacenter off", cluster: &kubermaticv1.KubeLB{WebhookFailurePolicy: fail}, dc: &kubermaticv1.KubeLBDatacenterSettings{DisableWebhook: true}, wantOff: true},
		{name: "cluster off", cluster: &kubermaticv1.KubeLB{DisableWebhook: true}, dc: &kubermaticv1.KubeLBDatacenterSettings{WebhookFailurePolicy: fail}, wantOff: true},
		{name: "datacenter strict", cluster: &kubermaticv1.KubeLB{}, dc: &kubermaticv1.KubeLBDatacenterSettings{WebhookFailurePolicy: fail}, want: fail},
		{name: "cluster strict", cluster: &kubermaticv1.KubeLB{WebhookFailurePolicy: fail}, want: fail},
		{name: "cluster turns strict off", cluster: &kubermaticv1.KubeLB{WebhookFailurePolicy: ignore}, dc: &kubermaticv1.KubeLBDatacenterSettings{WebhookFailurePolicy: fail}, want: ignore},
		{name: "conversion only", cluster: &kubermaticv1.KubeLB{ExtraArgs: conversionOnly("ingress-conversion-only", "true")}, wantOff: true},
		{name: "conversion only with dash", cluster: &kubermaticv1.KubeLB{ExtraArgs: conversionOnly("-ingress-conversion-only", "1")}, wantOff: true},
		{
			name:    "last flag wins, conversion only",
			cluster: &kubermaticv1.KubeLB{ExtraArgs: map[string]string{"-ingress-conversion-only": "false", "ingress-conversion-only": "true"}},
			wantOff: true,
		},
		{
			name:    "last flag wins, not conversion only",
			cluster: &kubermaticv1.KubeLB{ExtraArgs: map[string]string{"-ingress-conversion-only": "true", "ingress-conversion-only": "false"}},
			want:    ignore,
		},
		{name: "conversion only on datacenter", dc: &kubermaticv1.KubeLBDatacenterSettings{ExtraArgs: conversionOnly("ingress-conversion-only", "true")}, wantOff: true},
		{name: "conversion only false", cluster: &kubermaticv1.KubeLB{ExtraArgs: conversionOnly("ingress-conversion-only", "false")}, want: ignore},
		{
			name:    "cluster args replace conversion only of the datacenter",
			cluster: &kubermaticv1.KubeLB{ExtraArgs: map[string]string{}},
			dc:      &kubermaticv1.KubeLBDatacenterSettings{ExtraArgs: conversionOnly("ingress-conversion-only", "true")},
			want:    ignore,
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			got, enabled := WebhookFailurePolicy(test.cluster, test.dc)
			if got != test.want || enabled == test.wantOff {
				t.Errorf("got (%q, %v), want (%q, %v)", got, enabled, test.want, !test.wantOff)
			}
		})
	}
}
