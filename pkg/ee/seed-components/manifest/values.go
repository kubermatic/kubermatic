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
	"cmp"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
)

// Values are the Helm values that KKP sets for a chart.
type Values struct {
	// Defaults can be changed by the customer.
	Defaults map[string]any
	// Lists are added to the lists of the customer.
	Lists []ListAddition
	// Required values replace the ones of the customer.
	Required map[string]any
}

// ListAddition contains entries that KKP adds to a list in the values. Each entry is a name, or a table with
// the key "name".
type ListAddition struct {
	// Path is the place of the list in the values.
	Path    string
	Entries []any
	// DefaultName is the name that the chart gives to an entry without a name.
	DefaultName string
	// Replaceable means that the customer can replace an entry with one of the same name.
	Replaceable bool
}

// ParseValues reads a values file. The errors never contain a part of the file.
func ParseValues(content []byte) (map[string]any, error) {
	values, err := chartutil.ReadValues(content)
	if err != nil {
		return nil, safeParseError(err)
	}

	return values, nil
}

// Merge adds the values of the customer. The errors never contain a value.
func (v *Values) Merge(custom map[string]any) (map[string]any, error) {
	merged, err := override(v.Defaults, custom, "")
	if err != nil {
		return nil, err
	}

	for _, list := range v.Lists {
		if err := list.addTo(merged); err != nil {
			return nil, err
		}
	}

	return overrideAll(merged, v.Required), nil
}

// override returns a copy of the base with all values from changes. Helm has functions for this, but they
// write values into the log if a type does not match.
func override(base, changes map[string]any, path string) (map[string]any, error) {
	result := map[string]any{}
	maps.Copy(result, base)
	maps.Copy(result, changes)

	for _, key := range slices.Sorted(maps.Keys(base)) {
		baseTable, ok := base[key].(map[string]any)
		if !ok {
			continue
		}

		// Helm removes a default with null, but KKP needs its own tables
		table, ok := changes[key].(map[string]any)
		if !ok && changes[key] != nil {
			return nil, fmt.Errorf("%s must be a table", path+key)
		}
		merged, err := override(baseTable, table, path+key+".")
		if err != nil {
			return nil, err
		}
		result[key] = merged
	}

	return result, nil
}

// overrideAll is like override, but also replaces a value that is not a table with a table.
func overrideAll(base, changes map[string]any) map[string]any {
	result := map[string]any{}
	maps.Copy(result, base)

	for key, value := range changes {
		if table, ok := value.(map[string]any); ok {
			baseTable, _ := base[key].(map[string]any)
			value = overrideAll(baseTable, table)
		}
		result[key] = value
	}

	return result
}

func (l *ListAddition) addTo(values map[string]any) error {
	path := strings.Split(l.Path, ".")
	parent := values
	for _, key := range path[:len(path)-1] {
		// the defaults of KKP contain this table
		parent = parent[key].(map[string]any)
	}
	key := path[len(path)-1]

	custom, ok := parent[key].([]any)
	if !ok && parent[key] != nil {
		return fmt.Errorf("%s must be a list", l.Path)
	}

	names := map[string]struct{}{}
	for _, entry := range custom {
		names[cmp.Or(entryName(entry), l.DefaultName)] = struct{}{}
	}

	// the entries of the customer come last, so they can change the result of the ones from KKP
	joined := make([]any, 0, len(l.Entries)+len(custom))
	for _, entry := range l.Entries {
		if _, ok := names[entryName(entry)]; !ok {
			joined = append(joined, entry)
		} else if !l.Replaceable {
			return fmt.Errorf("%s must not contain an entry with the name %s, because KKP adds one", l.Path, entryName(entry))
		}
	}
	parent[key] = append(joined, custom...)

	return nil
}

func entryName(entry any) string {
	if table, ok := entry.(map[string]any); ok {
		entry = table["name"]
	}
	name, _ := entry.(string)

	return name
}

// Ignored returns the paths of the customer's values that have no effect: keys that the chart does not know,
// and values that KKP replaces.
func (v *Values) Ignored(ch *chart.Chart, custom map[string]any) []string {
	ignored := append(unknownKeys(ch, custom, ""), replaced(custom, v.Required, "")...)
	slices.Sort(ignored)

	return ignored
}

func replaced(custom, required map[string]any, path string) []string {
	var paths []string
	for key, value := range required {
		customValue, ok := custom[key]
		if !ok || reflect.DeepEqual(customValue, value) {
			continue
		}

		customTable, isCustomTable := customValue.(map[string]any)
		requiredTable, isRequiredTable := value.(map[string]any)
		if isCustomTable && isRequiredTable {
			paths = append(paths, replaced(customTable, requiredTable, path+key+".")...)
		} else {
			paths = append(paths, path+key)
		}
	}

	return paths
}

func unknownKeys(ch *chart.Chart, values map[string]any, path string) []string {
	var templates strings.Builder
	for _, template := range ch.Templates {
		templates.Write(template.Data)
	}

	var unknown []string
	own := maps.Clone(values)
	delete(own, chartutil.GlobalKey)
	for _, dependency := range ch.Dependencies() {
		if table, ok := own[dependency.Name()].(map[string]any); ok {
			unknown = append(unknown, unknownKeys(dependency, table, path+dependency.Name()+".")...)
		}
		delete(own, dependency.Name())
	}

	for _, key := range unknownFields(own, ch.Values, templates.String(), "") {
		unknown = append(unknown, path+key)
	}

	return unknown
}

// unknownFields looks for each key in the default values and in the templates. Charts do not list all their
// values in the defaults, and the content of some tables is free, for example annotations.
func unknownFields(values, defaults map[string]any, templates, path string) []string {
	var unknown []string
	for key, value := range values {
		keyPath := path + key
		expression := `\.Values\.` + regexp.QuoteMeta(keyPath)
		usedInside := regexp.MustCompile(expression + `\.\w`).MatchString(templates)

		defaultValue, hasDefault := defaults[key]
		if !hasDefault && !usedInside && !regexp.MustCompile(expression+`\b`).MatchString(templates) {
			unknown = append(unknown, keyPath)
			continue
		}

		table, isTable := value.(map[string]any)
		defaultTable, _ := defaultValue.(map[string]any)
		if !isTable || (len(defaultTable) == 0 && !usedInside) {
			continue
		}

		// the template writes the complete table, directly or as the content of a "with" block
		usedAsWhole := regexp.MustCompile(`(toYaml|range [^}]*) ?` + expression + `[ )]|` +
			`with ` + expression + ` ?-?\}\}[^{]*\{\{-? ?(toYaml \.|\. \|)`)
		if !usedAsWhole.MatchString(templates) {
			unknown = append(unknown, unknownFields(table, defaultTable, templates, keyPath+".")...)
		}
	}

	return unknown
}

var (
	linePattern     = regexp.MustCompile(`\bline \d+`)
	templatePattern = regexp.MustCompile(`templates/[\w./-]+(:\d+)?`)
)

// safeParseError keeps only the line number of an error, because parsers quote the content.
func safeParseError(err error) error {
	if line := linePattern.FindString(err.Error()); line != "" {
		return fmt.Errorf("it is not valid YAML, see %s", line)
	}

	return errors.New("it is not valid YAML")
}

// SafeRenderError keeps only the place in the chart of an error from Render, because Helm quotes values.
func SafeRenderError(err error) error {
	if template := templatePattern.FindString(err.Error()); template != "" {
		return fmt.Errorf("Helm cannot render %s with these values", template)
	}

	return errors.New("Helm cannot render the chart with these values")
}
