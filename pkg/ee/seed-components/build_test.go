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
	"strings"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
)

func TestCustomManifestWorkload(t *testing.T) {
	component := Component{
		Namespace:     "example",
		MainContainer: manifest.ContainerRef{Kind: appsv1.SchemeGroupVersion.WithKind("Deployment").GroupKind(), Name: "server", Container: "main"},
	}
	const custom = `apiVersion: apps/v1
kind: Deployment
metadata: {name: custom}
spec:
  template:
    spec:
      containers: [{name: main, image: server:v2}]
`
	const metrics = `apiVersion: apps/v1
kind: Deployment
metadata: {name: metrics}
spec:
  template:
    spec:
      containers: [{name: metrics, image: metrics:v1}]
`
	for _, tc := range []struct {
		name     string
		manifest string
		valid    bool
	}{
		{"custom name and default replicas", metrics + "---\n" + custom, true},
		{"only metrics", metrics, false},
		{"another namespace", strings.Replace(custom, "name: custom", "name: custom, namespace: other", 1), false},
		{"scaled to zero", metrics + "---\n" + strings.Replace(custom, "  template:", "  replicas: 0\n  template:", 1), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			secret := &corev1.Secret{Data: map[string][]byte{manifestsKey: []byte(tc.manifest)}}
			var wanted wantedManifest
			if err := wanted.useCustomManifest(component, secret); (err == nil) != tc.valid {
				t.Fatalf("Expected valid=%t, got error %v", tc.valid, err)
			}
			if tc.valid && component.MainContainer.Version(wanted.objects, component.Namespace) != "v2" {
				t.Fatal("Expected the version of the custom server")
			}
		})
	}
}

func TestCRDWarningNamesTheSource(t *testing.T) {
	const customSource = "key manifests.yaml of Secret kubermatic/own"

	testCases := []struct {
		source   kubermaticv1.SeedComponentManifestSource
		expected string
	}{
		{source: kubermaticv1.SeedComponentManifestChart, expected: "the chart of KKP"},
		{source: kubermaticv1.SeedComponentManifestChartWithValues, expected: "the chart of KKP"},
		{source: kubermaticv1.SeedComponentManifestCustom, expected: customSource},
	}

	for _, tc := range testCases {
		t.Run(string(tc.source), func(t *testing.T) {
			wanted := &wantedManifest{source: tc.source, customSource: customSource}
			warnings := crdWarnings(Component{}, wanted, &manifest.CRDResult{NotReplaced: map[string][]string{"things.example.com": {"v1: .field"}}})
			if len(warnings) != 1 || !strings.Contains(warnings[0].Message, "the one in "+tc.expected+" does not have: v1: .field") {
				t.Fatalf("Expected one warning that names %s, but got %v", tc.expected, warnings)
			}
		})
	}
}
