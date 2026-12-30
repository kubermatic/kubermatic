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

// Package manifest renders the Helm chart of a component, and saves, applies and removes the result.
package manifest

import (
	"bytes"
	"fmt"

	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/chartutil"

	yamlutil "k8c.io/kubermatic/v2/pkg/util/yaml"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery"
)

// LoadChart reads a chart from a folder. The archives of its dependencies must already be in the folder.
func LoadChart(directory string) (*chart.Chart, error) {
	ch, err := loader.LoadDir(directory)
	if err != nil {
		return nil, fmt.Errorf("failed to load chart: %w", err)
	}

	if err := action.CheckDependencies(ch, ch.Metadata.Dependencies); err != nil {
		return nil, fmt.Errorf("chart %s is incomplete: %w", ch.Name(), err)
	}

	return ch, nil
}

// Capabilities returns the Kubernetes version and the API versions of a cluster.
func Capabilities(client discovery.DiscoveryInterface) (*chartutil.Capabilities, error) {
	version, err := client.ServerVersion()
	if err != nil {
		return nil, fmt.Errorf("failed to get Kubernetes version: %w", err)
	}

	apiVersions, err := action.GetVersionSet(client)
	if err != nil {
		return nil, fmt.Errorf("failed to get API versions: %w", err)
	}

	return &chartutil.Capabilities{
		KubeVersion: chartutil.KubeVersion{
			Version: version.GitVersion,
			Major:   version.Major,
			Minor:   version.Minor,
		},
		APIVersions: apiVersions,
	}, nil
}

// Helm logs the losing value when a global table conflicts with a scalar in a dependency.
// Check both directions before Helm sees any Secret data.
func checkGlobals(ch *chart.Chart, values, parent map[string]any) error {
	defaults, _ := ch.Values[chartutil.GlobalKey].(map[string]any)
	custom, _ := values[chartutil.GlobalKey].(map[string]any)
	local := overrideAll(defaults, custom)
	if _, err := override(parent, local, "global."); err != nil {
		return err
	}
	globals, err := override(local, parent, "global.")
	if err != nil {
		return err
	}
	for _, dep := range ch.Dependencies() {
		names := []string{dep.Name()}
		for _, ref := range ch.Metadata.Dependencies {
			if ref.Name == dep.Name() && ref.Alias != "" {
				names = append(names, ref.Alias)
			}
		}
		for _, name := range names {
			child, _ := values[name].(map[string]any)
			if defaults, ok := ch.Values[name].(map[string]any); ok {
				child = overrideAll(defaults, child)
			}
			if err := checkGlobals(dep, child, globals); err != nil {
				return err
			}
		}
	}
	return nil
}

// Render returns all objects of a chart, including its CRDs, but without its Helm hooks.
// Templates cannot read objects from a cluster.
func Render(ch *chart.Chart, releaseName, namespace string, values map[string]any, capabilities *chartutil.Capabilities) ([]*unstructured.Unstructured, error) {
	if err := checkGlobals(ch, values, nil); err != nil {
		return nil, err
	}

	install := action.NewInstall(&action.Configuration{
		Log: func(string, ...any) {},
	})
	install.ReleaseName = releaseName
	install.Namespace = namespace
	install.IncludeCRDs = true
	install.KubeVersion = &capabilities.KubeVersion
	install.APIVersions = capabilities.APIVersions
	// both are needed to keep Helm away from any cluster
	install.ClientOnly = true
	install.DryRun = true

	release, err := install.Run(ch, values)
	if err != nil {
		return nil, fmt.Errorf("failed to render chart %s: %w", ch.Name(), err)
	}

	return Parse([]byte(release.Manifest))
}

// CRDNames returns the names of all CRDs of a chart.
func CRDNames(ch *chart.Chart) ([]string, error) {
	var names []string
	for _, file := range ch.CRDObjects() {
		crds, err := Parse(file.File.Data)
		if err != nil {
			return nil, fmt.Errorf("failed to read %s: %w", file.Filename, err)
		}
		for _, crd := range crds {
			names = append(names, crd.GetName())
		}
	}

	return names, nil
}

// Parse reads the objects of a manifest. The errors never contain a part of it.
func Parse(content []byte) ([]*unstructured.Unstructured, error) {
	documents, err := yamlutil.ParseMultipleDocuments(bytes.NewReader(content))
	if err != nil {
		return nil, safeParseError(err)
	}

	objects := make([]*unstructured.Unstructured, 0, len(documents))
	for i, document := range documents {
		object := &unstructured.Unstructured{}
		if err := object.UnmarshalJSON(document.Raw); err != nil {
			return nil, fmt.Errorf("document %d is not a Kubernetes object", i+1)
		}

		items := []unstructured.Unstructured{*object}
		if object.GetName() == "" && object.IsList() {
			list, err := object.ToList()
			if err != nil {
				return nil, fmt.Errorf("document %d is not a list of Kubernetes objects", i+1)
			}
			items = list.Items
		}
		for _, item := range items {
			if item.GetAPIVersion() == "" || item.GetKind() == "" || item.GetName() == "" {
				return nil, fmt.Errorf("document %d contains an object without apiVersion, kind or metadata.name", i+1)
			}
			// the inventory stores each item as a separate document, where an items array looks like a list.
			if item.IsList() {
				return nil, fmt.Errorf("document %d contains a named object with an unsupported items array", i+1)
			}
			objects = append(objects, &item)
		}
	}

	return objects, nil
}
