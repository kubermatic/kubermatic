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
	"slices"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
)

func testChart(templates map[string]string) *chart.Chart {
	ch := &chart.Chart{
		Metadata: &chart.Metadata{APIVersion: chart.APIVersionV2, Name: "test", Version: "1.0.0"},
		Files: []*chart.File{{
			Name: "crds/things.yaml",
			Data: []byte("apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata:\n  name: things.example.com\n"),
		}},
	}
	for name, content := range templates {
		ch.Templates = append(ch.Templates, &chart.File{Name: "templates/" + name, Data: []byte(content)})
	}

	return ch
}

const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: "

func TestRender(t *testing.T) {
	capabilities := &chartutil.Capabilities{
		KubeVersion: chartutil.KubeVersion{Version: "v1.37.0", Major: "1", Minor: "37"},
		APIVersions: chartutil.VersionSet{"monitoring.coreos.com/v1"},
	}

	testCases := []struct {
		name      string
		templates map[string]string
		expected  []string
	}{
		{
			name:      "objects come after the CRDs",
			templates: map[string]string{"a.yaml": configMap + "{{ .Release.Name }}-{{ .Release.Namespace }}-{{ .Values.key }}"},
			expected:  []string{"things.example.com", "release-namespace-value"},
		},
		{
			name:      "hooks are left out",
			templates: map[string]string{"a.yaml": configMap + "hook\n  annotations:\n    helm.sh/hook: pre-install"},
			expected:  []string{"things.example.com"},
		},
		{
			name:      "templates see the API versions of the cluster",
			templates: map[string]string{"a.yaml": `{{ if .Capabilities.APIVersions.Has "monitoring.coreos.com/v1" }}` + configMap + "monitoring{{ end }}"},
			expected:  []string{"things.example.com", "monitoring"},
		},
		{
			name:      "templates cannot read objects from a cluster",
			templates: map[string]string{"a.yaml": configMap + `{{ if lookup "v1" "Namespace" "" "kube-system" }}found{{ else }}nothing{{ end }}`},
			expected:  []string{"things.example.com", "nothing"},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			objects, err := Render(testChart(tc.templates), "release", "namespace", map[string]any{"key": "value"}, capabilities)
			if err != nil {
				t.Fatalf("Failed to render chart: %v", err)
			}

			var names []string
			for _, object := range objects {
				names = append(names, object.GetName())
			}
			if !slices.Equal(names, tc.expected) {
				t.Fatalf("Expected objects %v, but got %v", tc.expected, names)
			}
		})
	}
}

func TestLoadChartWithoutDependency(t *testing.T) {
	directory := t.TempDir()
	ch := testChart(nil)
	ch.Metadata.Dependencies = []*chart.Dependency{{Name: "upstream", Version: "1.0.0", Repository: "https://example.com"}}
	if err := chartutil.SaveDir(ch, directory); err != nil {
		t.Fatalf("Failed to save chart: %v", err)
	}

	if _, err := LoadChart(directory + "/test"); err == nil || !strings.Contains(err.Error(), "upstream") {
		t.Fatalf("Expected an error that names the missing dependency, but got: %v", err)
	}
}
