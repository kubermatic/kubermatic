//go:build ee && integration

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
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"log"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/operator/common"
	"k8c.io/kubermatic/v2/pkg/controller/util"
	"k8c.io/kubermatic/v2/pkg/ee/seed-components/manifest"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

// exercise Helm's dependency merge with the same chart layout as KKP.
func newChartTest(t *testing.T) *componentTest {
	t.Helper()
	f := newComponentTest(t)
	c := &f.r.components[0]
	c.VersionValue = "app.tag"
	c.Customization = func(*kubermaticv1.Seed) kubermaticv1.ComponentCustomization {
		return kubermaticv1.ComponentCustomization{ValuesSecretRef: &kubermaticv1.SecretNameReference{Name: "overrides"}}
	}
	ch := &chart.Chart{Metadata: &chart.Metadata{APIVersion: "v2", Name: c.Chart, Version: "1.0.0"}}
	ch.Metadata.Dependencies = []*chart.Dependency{{Name: "app", Version: "1.0.0"}, {Name: "extra", Version: "1.0.0", Alias: "alias"}}
	ch.AddDependency(&chart.Chart{Metadata: &chart.Metadata{APIVersion: "v2", Name: "extra", Version: "1.0.0"}})
	ch.AddDependency(&chart.Chart{
		Metadata: &chart.Metadata{APIVersion: "v2", Name: "app", Version: "1.0.0"},
		Raw:      []*chart.File{{Name: "values.yaml", Data: []byte("tag: v1.0.0\nsettings: {level: info}\n")}},
		Templates: []*chart.File{{Name: "templates/server.yaml", Data: []byte(`
{{ if .Values.problem }}{{ fail .Values.problem }}{{ end }}
apiVersion: apps/v1
kind: Deployment
metadata:
  name: server
  annotations:
    level: {{ with .Values.settings }}{{ .level | quote }}{{ end }}
    note: {{ with .Values.settings }}{{ .note | default "none" | quote }}{{ end }}
    mode: {{ index .Values "mode" | default "none" | quote }}
    literal: {{ index .Values "literal.key" | default "none" | quote }}
    plugins: {{ .Values.plugins | toJson | quote }}
spec:
  selector: {matchLabels: {app: server}}
  template:
    metadata: {labels: {app: server}}
    spec:
      priorityClassName: {{ .Values.priority | default "normal" }}
      nodeSelector: {disk: ssd}
      tolerations: [{operator: Exists}]
      affinity: {nodeAffinity: {}}
      containers:
        - name: main
          image: {{ .Values.repository | default "example.com/server" }}:{{ .Values.tag }}
          resources: {limits: {cpu: "2", memory: {{ .Values.memory | default "1Gi" }}}}
`)}},
	})
	f.r.chartsDirectory = t.TempDir()
	require.NoError(t, chartutil.SaveDir(ch, f.r.chartsDirectory))
	return f
}

func TestRenderErrorDoesNotLeakSecretValue(t *testing.T) {
	f := newChartTest(t)
	ctx := t.Context()
	const marker = "synthetic-private-value"
	const unknownAnchor = "app: *" + marker
	_, err := chartutil.ReadValues([]byte(unknownAnchor))
	require.ErrorContains(t, err, marker)
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "credentials", Namespace: testNamespace}, Data: map[string][]byte{"password": []byte(marker)}}
	require.NoError(t, f.master.Create(ctx, secret))
	overrides := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "overrides", Namespace: testNamespace}}
	require.NoError(t, f.master.Create(ctx, overrides))
	require.NoError(t, f.run(t)) // add finalizer
	original := f.r.components[0]
	for _, tc := range []struct {
		name     string
		values   string
		callback string
	}{
		{"chart without values", "", ""},
		{"chart with values", "app: {problem: " + marker + "}", ""},
		{"nested dependency globals", "global: {config: {field: {option: x}}}\napp: {global: {config: {field: " + marker + "}}}", ""},
		{"alias globals", "global: {config: {field: text}}\nalias: {global: {config: {field: {nested: " + marker + "}}}}", ""},
		{"values callback", "", "values"},
		{"objects callback", "", "objects"},
		{"safe validation", "", "validation"},
		{"unknown YAML anchor", unknownAnchor, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := original
			c.SecretNames = func(*kubermaticv1.Seed) []string { return []string{secret.Name} }
			if tc.values == "" {
				c.Customization = func(*kubermaticv1.Seed) kubermaticv1.ComponentCustomization {
					return kubermaticv1.ComponentCustomization{}
				}
			} else {
				overrides.Data = map[string][]byte{valuesKey: []byte(tc.values)}
				require.NoError(t, f.master.Update(ctx, overrides))
			}
			c.Values = func(in *Input) (*manifest.Values, error) {
				value := string(in.Secrets[secret.Name].Data["password"])
				if tc.callback == "validation" {
					return nil, fmt.Errorf("invalid value %s: %w", value, &NotReadyError{Reason: ReasonSecretInvalid, Message: "check password in Secret credentials"})
				}
				if tc.callback == "values" {
					return nil, fmt.Errorf("invalid value %s", value)
				}
				if tc.values == "" && tc.callback == "" {
					return &manifest.Values{Defaults: map[string]any{"app": map[string]any{"problem": value}}}, nil
				}
				return &manifest.Values{}, nil
			}
			if tc.callback == "objects" {
				c.Objects = func(in *Input) ([]ctrlruntimeclient.Object, error) {
					return nil, fmt.Errorf("invalid object %s", in.Secrets[secret.Name].Data["password"])
				}
			}
			f.r.components[0] = c
			var helmLogs, controllerLogs bytes.Buffer
			originalLog := log.Writer()
			f.r.log = zap.New(zapcore.NewCore(zapcore.NewJSONEncoder(zap.NewProductionEncoderConfig()), zapcore.AddSync(&controllerLogs), zap.DebugLevel)).Sugar()
			err := func() error {
				defer log.SetOutput(originalLog)
				log.SetOutput(&helmLogs)
				return f.run(t)
			}()
			assert.NotContains(t, helmLogs.String(), marker)
			assert.NotContains(t, controllerLogs.String(), marker)
			assert.NotContains(t, fmt.Sprint(err), marker)
			assert.NotContains(t, fmt.Sprint(f.seed.Status), marker)
			for _, client := range []ctrlruntimeclient.Client{f.master, f.cluster} {
				events := &corev1.EventList{}
				require.NoError(t, client.List(ctx, events))
				assert.NotContains(t, fmt.Sprint(events.Items), marker)
			}
			condition := f.seed.Status.Conditions[c.ReadyCondition]
			require.Equal(t, corev1.ConditionFalse, condition.Status)
			if tc.values != "" {
				require.Contains(t, condition.Message, overrides.Name)
				require.Contains(t, condition.Message, valuesKey)
			} else {
				require.Contains(t, condition.Message, secret.Name)
				if tc.callback == "validation" {
					require.Contains(t, condition.Message, "password")
				}
			}
		})
	}
}

func TestComponentChartOverrides(t *testing.T) {
	f := newChartTest(t)
	c := &f.r.components[0]
	config, err := f.r.configGetter(t.Context())
	require.NoError(t, err)
	config.Spec.UserCluster.OverwriteRegistry = "mirror.example.com"
	config.Spec.ImagePullSecret = `{"auths":{"mirror.example.com":{"auth":"dGVzdDp0ZXN0"}}}`
	c.Values = func(in *Input) (*manifest.Values, error) {
		image, err := in.RewriteImage("example.com/server")
		if err != nil {
			return nil, err
		}
		return &manifest.Values{
			Defaults: map[string]any{"app": map[string]any{"repository": image}},
			Required: map[string]any{"app": map[string]any{"settings": map[string]any{"level": "info"}}},
			Lists:    []manifest.ListAddition{{Path: "app.plugins", Entries: []any{"required"}}},
		}, nil
	}
	secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "overrides", Namespace: testNamespace}, Data: map[string][]byte{valuesKey: []byte(`
tag: v9.0.0
app:
  mode: debug
  literal.key: custom
  settings: {level: trace, note: used}
  memory: 3Gi
  plugins: [extra]
`)}}
	require.NoError(t, f.master.Create(t.Context(), secret))
	ch, err := manifest.LoadChart(filepath.Join(f.r.chartsDirectory, c.Chart))
	require.NoError(t, err)
	crd := exampleCRD(t)
	definition := &chart.File{Name: "crds/widgets.yaml"}
	ch.Files = append(ch.Files, definition)
	saveChart := func(t *testing.T) {
		t.Helper()
		raw, err := yaml.Marshal(crd)
		require.NoError(t, err)
		definition.Data = raw
		require.NoError(t, chartutil.SaveDir(ch, f.r.chartsDirectory))
	}
	saveChart(t)
	f.install(t)
	pull := &corev1.Secret{}
	require.NoError(t, f.cluster.Get(t.Context(), ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: common.DockercfgSecretName}, pull))
	require.Equal(t, corev1.SecretTypeDockerConfigJson, pull.Type)
	require.JSONEq(t, config.Spec.ImagePullSecret, string(pull.Data[corev1.DockerConfigJsonKey]))
	for _, tc := range []struct {
		name  string
		clear bool
	}{
		{"preserve omitted defaults", false},
		{"clear explicit empty settings", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			settings := manifest.PodSettings{ContainerRef: c.MainContainer, Resources: &corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}}}
			if tc.clear {
				settings.PriorityClassName = ptr.To("")
				settings.Tolerations = []corev1.Toleration{}
				settings.NodeSelector = map[string]string{}
			}
			c.PodSettings = func(*kubermaticv1.Seed) []manifest.PodSettings { return []manifest.PodSettings{settings} }
			require.NoError(t, f.run(t))
			server := &appsv1.Deployment{}
			require.NoError(t, f.cluster.Get(t.Context(), ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}, server))
			pod := server.Spec.Template.Spec
			require.Equal(t, "mirror.example.com/server:v1.0.0", pod.Containers[0].Image)
			require.Equal(t, settings.Resources.Limits, pod.Containers[0].Resources.Limits)
			require.NotNil(t, pod.Affinity)
			require.NotNil(t, pod.Affinity.NodeAffinity)
			if tc.clear {
				assert.Empty(t, pod.PriorityClassName)
			} else {
				assert.Equal(t, "normal", pod.PriorityClassName)
			}
			assert.Equal(t, tc.clear, len(pod.Tolerations) == 0)
			assert.Equal(t, tc.clear, len(pod.NodeSelector) == 0)
			require.Equal(t, "info", server.Annotations["level"])
			require.Equal(t, "debug", server.Annotations["mode"])
			require.Equal(t, "used", server.Annotations["note"])
			require.Equal(t, "custom", server.Annotations["literal"])
			require.JSONEq(t, `["required","extra"]`, server.Annotations["plugins"])
			warnings := f.seed.Status.Components[c.Name].Warnings
			require.Len(t, warnings, 2)
			require.Contains(t, warnings[0].Message, "app.settings.level")
			require.Contains(t, warnings[1].Message, "tag")
		})
	}

	t.Run("chart upgrade preserves customer settings", func(t *testing.T) {
		ch.Metadata.Version = "1.1.0"
		ch.Raw = append(ch.Raw, &chart.File{Name: "values.yaml", Data: []byte("app: {tag: v1.1.0, mode: quiet, priority: high}\n")})
		crd.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties = map[string]apiextensionsv1.JSONSchemaProps{"extra": {Type: "string"}}
		saveChart(t)
		c.PodSettings = exampleComponent().PodSettings
		require.NoError(t, f.run(t))
		current := f.establishedCRD(t, ctrlruntimeclient.ObjectKeyFromObject(crd))
		require.Contains(t, current.Spec.Versions[0].Schema.OpenAPIV3Schema.Properties, "extra")
		server := &appsv1.Deployment{}
		require.NoError(t, f.cluster.Get(t.Context(), ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}, server))
		pod := server.Spec.Template.Spec
		require.Equal(t, "mirror.example.com/server:v1.1.0", pod.Containers[0].Image)
		require.Equal(t, "high", pod.PriorityClassName)
		require.Equal(t, "debug", server.Annotations["mode"])
		require.Equal(t, "3Gi", pod.Containers[0].Resources.Limits.Memory().String())
		require.Equal(t, "v1.1.0", f.seed.Status.Components[c.Name].Version)
	})

	t.Run("missing list parent", func(t *testing.T) {
		c.PodSettings = exampleComponent().PodSettings
		secret.Data[valuesKey] = []byte("{}")
		require.NoError(t, f.master.Update(t.Context(), secret))
		require.NoError(t, f.run(t))
		server := &appsv1.Deployment{}
		require.NoError(t, f.cluster.Get(t.Context(), ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}, server))
		require.JSONEq(t, `["required"]`, server.Annotations["plugins"])
	})
}

func TestComponentSecretChanges(t *testing.T) {
	f := newChartTest(t)
	ctx := t.Context()
	c := &f.r.components[0]
	credentials := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "credentials"}, Data: map[string][]byte{"token": []byte("old-token")}}
	overrides := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: "overrides"}, Data: map[string][]byte{valuesKey: []byte("app: {tag: v2.0.0}")}}
	require.NoError(t, f.master.Create(ctx, credentials))
	require.NoError(t, f.master.Create(ctx, overrides))
	c.SecretNames = func(*kubermaticv1.Seed) []string { return []string{"credentials"} }
	c.Objects = func(in *Input) ([]ctrlruntimeclient.Object, error) {
		return []ctrlruntimeclient.Object{&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "app-credentials"}, Data: in.Secrets["credentials"].Data}}, nil
	}
	f.start(t)
	server := &appsv1.Deployment{}
	key := ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}
	rollout := func(version string) {
		t.Helper()
		f.waitForReady(t, corev1.ConditionFalse, ReasonNotRunning)
		require.NoError(t, f.cluster.Get(ctx, key, server))
		require.Equal(t, "example.com/server:"+version, server.Spec.Template.Spec.Containers[0].Image)
		installed := f.seed.Status.Components[c.Name]
		require.Equal(t, kubermaticv1.SeedComponentManifestChartWithValues, installed.ManifestSource)
		require.Equal(t, version, installed.Version)
		require.Equal(t, "v1.0.0", installed.ShippedVersion)
		require.Len(t, installed.Warnings, 1)
		require.Equal(t, kubermaticv1.SeedComponentVersionDiffers, installed.Warnings[0].Reason)
		require.Contains(t, installed.Warnings[0].Message, installed.Version)
		require.Contains(t, installed.Warnings[0].Message, installed.ShippedVersion)
		require.Contains(t, installed.Warnings[0].Message, exampleDocumentation)
		server.Status = appsv1.DeploymentStatus{ObservedGeneration: server.Generation, Replicas: 1, UpdatedReplicas: 1, AvailableReplicas: 1, ReadyReplicas: 1}
		require.NoError(t, f.cluster.Status().Update(ctx, server))
		f.waitForReady(t, corev1.ConditionTrue, "")
		live := &corev1.Secret{}
		require.NoError(t, f.master.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(overrides), live))
		require.Equal(t, overrides.ResourceVersion, live.ResourceVersion)
	}
	rollout("v2.0.0")
	overrides.Data[valuesKey] = []byte("app: {tag: v2.1.0}")
	require.NoError(t, f.master.Update(ctx, overrides))
	rollout("v2.1.0")

	version := server.ResourceVersion
	installed := f.seed.Status.Components[c.Name].ManifestSecretName
	delete(overrides.Data, valuesKey)
	require.NoError(t, f.master.Update(ctx, overrides))
	f.waitForReady(t, corev1.ConditionFalse, ReasonSecretInvalid)
	require.Contains(t, f.seed.Status.Conditions[c.ReadyCondition].Message, valuesKey)
	require.Equal(t, installed, f.seed.Status.Components[c.Name].ManifestSecretName)
	require.NoError(t, f.cluster.Get(ctx, key, server))
	require.Equal(t, version, server.ResourceVersion)
	overrides.Data = map[string][]byte{valuesKey: []byte("app: {tag: v2.1.0}")}
	require.NoError(t, f.master.Update(ctx, overrides))
	f.waitForReady(t, corev1.ConditionTrue, "")

	credentials.Data["token"] = []byte("new-token")
	require.NoError(t, f.master.Update(ctx, credentials))
	require.NoError(t, wait.PollUntilContextTimeout(ctx, 50*time.Millisecond, 20*time.Second, true, func(ctx context.Context) (bool, error) {
		if err := f.master.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(f.seed), f.seed); err != nil {
			return false, err
		}
		return f.seed.Status.Components[c.Name].ManifestSecretName != installed && f.seed.Status.Conditions[c.ReadyCondition].Status == corev1.ConditionTrue, nil
	}))
	generated := &corev1.Secret{}
	require.NoError(t, f.cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: "app-credentials"}, generated))
	require.Equal(t, credentials.Data, generated.Data)
	saved := &corev1.SecretList{}
	require.NoError(t, f.cluster.List(ctx, saved, ctrlruntimeclient.InNamespace(testNamespace)))
	require.Len(t, saved.Items, 1)
	require.Equal(t, f.seed.Status.Components[c.Name].ManifestSecretName, saved.Items[0].Name)
	require.Contains(t, string(saved.Items[0].Data[manifestsKey]), base64.StdEncoding.EncodeToString(credentials.Data["token"]))
	require.NotContains(t, string(saved.Items[0].Data[manifestsKey]), base64.StdEncoding.EncodeToString([]byte("old-token")))
}

func TestComponentDowngrade(t *testing.T) {
	f := newChartTest(t)
	c := f.r.components[0]
	ctx := t.Context()
	input := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "overrides", Namespace: testNamespace}, Data: map[string][]byte{valuesKey: []byte("app: {tag: v2.0.0}")}}
	require.NoError(t, f.master.Create(ctx, input))
	util.SetSeedCondition(f.seed, kubermaticv1.SeedConditionResourcesReconciled, corev1.ConditionTrue, "", "")
	require.NoError(t, f.master.Status().Update(ctx, f.seed))
	operator := f.seed.Status.Conditions[kubermaticv1.SeedConditionResourcesReconciled]

	key := ctrlruntimeclient.ObjectKey{Namespace: c.Namespace, Name: c.MainContainer.Name}
	server := &appsv1.Deployment{}
	require.NoError(t, f.cluster.Create(ctx, newNamespace(c.Namespace)))
	objects, err := manifest.Parse([]byte(update))
	require.NoError(t, err)
	objects[0].SetNamespace(c.Namespace)
	require.NoError(t, f.cluster.Create(ctx, objects[0]))
	for _, tc := range []struct {
		name        string
		annotations map[string]string
	}{
		{"disabled", nil},
		{"paused", map[string]string{"example.com/enabled": "true", common.SkipReconcilingAnnotation: ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.seed.Annotations = tc.annotations
			require.NoError(t, f.master.Update(ctx, f.seed))
			before := f.seed.ResourceVersion
			require.NoError(t, f.run(t))
			require.Equal(t, before, f.seed.ResourceVersion)
			require.NoError(t, f.cluster.Get(ctx, key, server))
			require.Equal(t, objects[0].GetResourceVersion(), server.ResourceVersion)
		})
	}
	f.seed.Annotations = map[string]string{"example.com/enabled": "true"}
	require.NoError(t, f.master.Update(ctx, f.seed))
	f.install(t)
	require.Equal(t, "v2.0.0", f.seed.Status.Components[c.Name].Version)
	chartDir := f.r.chartsDirectory
	upgraded, err := manifest.LoadChart(filepath.Join(chartDir, c.Chart))
	require.NoError(t, err)
	upgraded.Metadata.Version = "1.1.0"
	upgraded.Raw = append(upgraded.Raw, &chart.File{Name: "values.yaml", Data: []byte("app: {tag: v1.1.0}\n")})
	require.NoError(t, chartutil.SaveDir(upgraded, chartDir))
	require.NoError(t, f.run(t))
	require.NoError(t, f.cluster.Get(ctx, key, server))
	require.Equal(t, "example.com/server:v2.0.0", server.Spec.Template.Spec.Containers[0].Image)
	require.Equal(t, "v1.1.0", f.seed.Status.Components[c.Name].ShippedVersion)
	require.Equal(t, "v2.0.0", f.seed.Status.Components[c.Name].Version)

	setValues := func(values string) {
		t.Helper()
		input.Data[valuesKey] = []byte(values)
		require.NoError(t, f.master.Update(ctx, input))
	}
	setValues("app: {tag: v1.8.0}")
	require.NoError(t, f.run(t))
	require.NoError(t, f.cluster.Get(ctx, key, server))
	require.Equal(t, "example.com/server:v1.8.0", server.Spec.Template.Spec.Containers[0].Image)
	installed := f.seed.Status.Components[c.Name]
	saved := &corev1.Secret{}
	require.NoError(t, f.cluster.Get(ctx, ctrlruntimeclient.ObjectKey{Namespace: testNamespace, Name: installed.ManifestSecretName}, saved))
	dropInventory(t, f.cluster, saved)
	damaged := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Namespace: testNamespace, Name: saved.Name, Labels: saved.Labels}}
	require.NoError(t, f.cluster.Create(ctx, damaged))
	setValues("{}")
	for _, state := range []string{"damaged", "lost"} {
		t.Run(state, func(t *testing.T) {
			if state == "lost" {
				require.NoError(t, f.cluster.Delete(ctx, damaged))
			}
			err := f.run(t)
			condition := f.seed.Status.Conditions[c.ReadyCondition]
			require.Equal(t, ReasonDowngradeRefused, condition.Reason)
			assert.NoError(t, err)
			assert.Contains(t, condition.Message, installed.Version)
			assert.Contains(t, condition.Message, installed.ShippedVersion)
			assert.Contains(t, condition.Message, kubermaticv1.SeedComponentDowngradeAnnotation)
			require.Equal(t, operator, f.seed.Status.Conditions[kubermaticv1.SeedConditionResourcesReconciled])
			require.NoError(t, f.cluster.Get(ctx, key, server))
			require.Equal(t, "example.com/server:v1.8.0", server.Spec.Template.Spec.Containers[0].Image)
		})
	}

	f.seed.Annotations[kubermaticv1.SeedComponentDowngradeAnnotation] = string(c.Name)
	require.NoError(t, f.master.Update(ctx, f.seed))
	require.NoError(t, f.run(t))
	require.NoError(t, f.cluster.Get(ctx, key, server))
	require.Equal(t, "example.com/server:v1.1.0", server.Spec.Template.Spec.Containers[0].Image)
	delete(f.seed.Annotations, kubermaticv1.SeedComponentDowngradeAnnotation)
	require.NoError(t, f.master.Update(ctx, f.seed))
	// a readable manifest takes precedence over a stale status version
	stale := f.seed.Status.Components[c.Name]
	stale.Version = installed.Version
	f.seed.Status.Components[c.Name] = stale
	require.NoError(t, f.master.Status().Update(ctx, f.seed))
	require.NoError(t, f.run(t))
	require.Equal(t, "v1.1.0", f.seed.Status.Components[c.Name].Version)
}
