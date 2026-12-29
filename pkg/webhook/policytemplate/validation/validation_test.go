/*
Copyright 2025 The Kubermatic Kubernetes Platform contributors.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package validation

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/test/fake"

	admissionv1 "k8s.io/api/admission/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

// Minimal valid Kyverno policy spec for testing.
var validMinimalPolicySpec = map[string]interface{}{
	"validationFailureAction": "Audit",
	"background":              true,
	"rules": []map[string]interface{}{
		{
			"name": "sample-rule",
			"match": map[string]interface{}{
				"any": []map[string]interface{}{
					{
						"resources": map[string]interface{}{
							"kinds": []string{"Pod"},
						},
					},
				},
			},
			"validate": map[string]interface{}{
				"message": "Sample validation message.",
				"pattern": map[string]interface{}{
					"metadata": map[string]interface{}{
						"labels": map[string]string{
							"app": "?*",
						},
					},
				},
			},
		},
	},
}

func mustMarshalJSON(v interface{}) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

func createTestPolicyTemplate(name string, mutators ...func(*kubermaticv1.PolicyTemplate)) *kubermaticv1.PolicyTemplate {
	base := &kubermaticv1.PolicyTemplate{
		TypeMeta:   metav1.TypeMeta{Kind: "PolicyTemplate", APIVersion: "kubermatic.k8c.io/v1"},
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: kubermaticv1.PolicyTemplateSpec{
			Title:       "Test Title - " + name,
			Description: "Test Description - " + name,
			Visibility:  kubermaticv1.PolicyTemplateVisibilityGlobal,
			PolicySpec:  runtime.RawExtension{Raw: mustMarshalJSON(validMinimalPolicySpec)},
		},
	}
	for _, m := range mutators {
		m(base)
	}
	return base
}

// checkErrors asserts whether the validation result matches the expected error state
// and verifies the presence of expected error paths if errors were expected.
func checkErrors(t *testing.T, name string, err error, wantErrors bool, expectedPaths []string) {
	t.Helper()

	hasErrors := (err != nil)
	if hasErrors != wantErrors {
		t.Errorf("%s: error presence mismatch: got error = %v, wantErrors %v", name, err, wantErrors)
	}

	if wantErrors && err != nil && len(expectedPaths) > 0 {
		foundPaths := sets.NewString()
		fieldErrs := field.ErrorList{}

		var agg kerrors.Aggregate
		if errors.As(err, &agg) {
			for _, wrappedErr := range agg.Errors() {
				var fieldErr *field.Error
				if errors.As(wrappedErr, &fieldErr) {
					fieldErrs = append(fieldErrs, fieldErr)
				}
			}
		} else {
			var fieldErr *field.Error
			if errors.As(err, &fieldErr) {
				fieldErrs = append(fieldErrs, fieldErr)
			}
		}

		for _, fe := range fieldErrs {
			foundPaths.Insert(fe.Field)
		}

		for _, expectedPath := range expectedPaths {
			if !foundPaths.Has(expectedPath) {
				t.Errorf("%s: Expected error on path %q, but not found. Actual error: %v", name, expectedPath, err)
			}
		}
	} else if wantErrors && err == nil {
		t.Errorf("%s: Expected errors on paths %v but got no error", name, expectedPaths)
	}
}

func TestAdmissionValidationPolicyTemplate(t *testing.T) {
	validator := NewValidator(fake.NewClientBuilder().Build())

	tests := []struct {
		name       string
		template   *kubermaticv1.PolicyTemplate
		wantErrors bool
		errorPaths []string
	}{
		{
			name:       "Allow minimal Global template",
			template:   createTestPolicyTemplate("valid-global-min"),
			wantErrors: false,
		},
		{
			name: "Allow minimal Project template",
			template: createTestPolicyTemplate("valid-project-min", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
				pt.Spec.ProjectID = "my-project-id"
			}),
			wantErrors: false,
		},
		{
			name: "Allow Global template with target selectors",
			template: createTestPolicyTemplate("valid-global-selectors", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{
					ProjectSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"env": "prod"}},
				}
			}),
			wantErrors: false,
		},
		{
			name: "Allow Project template with only Cluster selector",
			template: createTestPolicyTemplate("valid-project-cluster-selector", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
				pt.Spec.ProjectID = "proj-abc"
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{
					ClusterSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"tier": "test"}},
				}
			}),
			wantErrors: false,
		},
		{
			name: "Allow template with optional fields filled",
			template: createTestPolicyTemplate("valid-optional-fields", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Category = "Security"
				pt.Spec.Severity = "High"
				pt.Spec.Enforced = true
			}),
			wantErrors: false,
		},
		{
			name: "Reject namespaced policy when enforced is true",
			template: createTestPolicyTemplate("invalid-namespaced-enforced", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.NamespacedPolicy = true
				pt.Spec.Enforced = true
			}),
			wantErrors: true, errorPaths: []string{"spec.namespacedPolicy"},
		},
		{
			name: "Reject template missing Title",
			template: createTestPolicyTemplate("invalid-missing-title", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Title = ""
			}),
			wantErrors: true, errorPaths: []string{"spec.title"},
		},
		{
			name: "Reject template missing Description",
			template: createTestPolicyTemplate("invalid-missing-desc", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Description = ""
			}),
			wantErrors: true, errorPaths: []string{"spec.description"},
		},
		{
			name: "Reject template missing Visibility",
			template: createTestPolicyTemplate("invalid-missing-vis", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = ""
			}),
			wantErrors: true, errorPaths: []string{"spec.visibility"},
		},
		{
			name: "Reject template with bad Visibility Value",
			template: createTestPolicyTemplate("invalid-bad-vis", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = "Local" // Invalid enum
			}),
			wantErrors: true, errorPaths: []string{"spec.visibility"},
		},
		{
			name: "Reject Project template missing ProjectID",
			template: createTestPolicyTemplate("invalid-proj-no-id", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
			}),
			wantErrors: true, errorPaths: []string{"spec.projectID"},
		},
		{
			name: "Reject Global template having ProjectID",
			template: createTestPolicyTemplate("invalid-global-with-id", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityGlobal
				pt.Spec.ProjectID = "should-be-empty"
			}),
			wantErrors: true, errorPaths: []string{"spec.projectID"},
		},
		{
			name: "Reject Project template having ProjectSelector",
			template: createTestPolicyTemplate("invalid-proj-has-projselector", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
				pt.Spec.ProjectID = "proj-xyz"
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{
					ProjectSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test": "one"}},
				}
			}),
			wantErrors: true, errorPaths: []string{"spec.target.projectSelector"},
		},
		{
			name: "Reject template with bad ProjectSelector Syntax",
			template: createTestPolicyTemplate("invalid-bad-projselector", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityGlobal
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{
					ProjectSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test/": "two"}},
				}
			}),
			wantErrors: true, errorPaths: []string{"spec.target.projectSelector"},
		},
		{
			name: "Reject template with bad ClusterSelector Syntax",
			template: createTestPolicyTemplate("invalid-bad-clusterselector", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{
					ClusterSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"invalid/test/slash": "v"}},
				}
			}),
			wantErrors: true, errorPaths: []string{"spec.target.clusterSelector"},
		},
		{
			name: "Reject template missing PolicySpec",
			template: createTestPolicyTemplate("invalid-no-policyspec", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.PolicySpec = runtime.RawExtension{}
			}),
			wantErrors: true, errorPaths: []string{"spec.policySpec"},
		},
		{
			name: "Reject template with malformed PolicySpec JSON",
			template: createTestPolicyTemplate("invalid-policyspec-json", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.PolicySpec = runtime.RawExtension{Raw: []byte(`{"rules:[]}`)}
			}),
			wantErrors: true, errorPaths: []string{"spec.policySpec"},
		},
		{
			name: "Reject template where PolicySpec does not match Kyverno structure (missing rules)",
			template: createTestPolicyTemplate("invalid-policyspec-norules", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.PolicySpec = runtime.RawExtension{Raw: mustMarshalJSON(map[string]interface{}{"validationFailureAction": "Audit"})}
			}),
			wantErrors: true, errorPaths: []string{"spec.policySpec.rules"},
		},
		{
			name: "Reject template where PolicySpec rule missing name",
			template: createTestPolicyTemplate("invalid-policyspec-norulename", func(pt *kubermaticv1.PolicyTemplate) {
				spec := map[string]interface{}{
					"rules": []map[string]interface{}{
						{ /* "name": "missing", */ "match": validMinimalPolicySpec["rules"].([]map[string]interface{})[0]["match"], "validate": validMinimalPolicySpec["rules"].([]map[string]interface{})[0]["validate"]},
					},
				}
				pt.Spec.PolicySpec = runtime.RawExtension{Raw: mustMarshalJSON(spec)}
			}),
			wantErrors: true, errorPaths: []string{"spec.policySpec.rules[0].name"},
		},
		{
			name: "Reject template where PolicySpec rule missing action",
			template: createTestPolicyTemplate("invalid-policyspec-noaction", func(pt *kubermaticv1.PolicyTemplate) {
				spec := map[string]interface{}{
					"rules": []map[string]interface{}{
						{"name": "rule1", "match": validMinimalPolicySpec["rules"].([]map[string]interface{})[0]["match"]},
					},
				}
				pt.Spec.PolicySpec = runtime.RawExtension{Raw: mustMarshalJSON(spec)}
			}),
			wantErrors: true, errorPaths: []string{"spec.policySpec.rules[0].<action>"},
		},
	}

	t.Run("ValidateCreate", func(t *testing.T) {
		for _, tt := range tests {
			t.Run(tt.name, func(t *testing.T) {
				t.Parallel()
				_, err := validator.ValidateCreate(adminRequestContext(), tt.template.DeepCopy())
				checkErrors(t, tt.name+" [Create]", err, tt.wantErrors, tt.errorPaths)
			})
		}
	})

	t.Run("ValidateUpdate", func(t *testing.T) {
		testImmutability(t, validator)
	})

	t.Run("ValidateDelete", func(t *testing.T) {
		template := createTestPolicyTemplate("delete-test")
		_, err := validator.ValidateDelete(context.Background(), template)
		if err != nil {
			t.Errorf("ValidateDelete() returned error = %v, expected nil", err)
		}
	})
}

func testImmutability(t *testing.T, validator *validator) {
	oldGlobal := createTestPolicyTemplate("immutable-global")
	oldProject := createTestPolicyTemplate("immutable-project", func(pt *kubermaticv1.PolicyTemplate) {
		pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
		pt.Spec.ProjectID = "proj-1"
	})

	tests := []struct {
		name        string
		oldTemplate *kubermaticv1.PolicyTemplate
		newTemplate *kubermaticv1.PolicyTemplate
		wantErrors  bool
		errorPaths  []string
	}{
		{
			name:        "Allow Update Description",
			oldTemplate: oldGlobal.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Description = "New Description"
			}),
			wantErrors: false,
		},
		{
			name:        "Allow Update Title",
			oldTemplate: oldGlobal.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Title = "New Title"
			}),
			wantErrors: false,
		},
		{
			name:        "Allow Update Category",
			oldTemplate: oldGlobal.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Category = "New Category"
			}),
			wantErrors: false,
		},
		{
			name:        "Allow Update Severity",
			oldTemplate: oldGlobal.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Severity = "Low"
			}),
			wantErrors: false,
		},
		{
			name:        "Allow Update Enforced flag",
			oldTemplate: oldGlobal.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Enforced = true
			}),
			wantErrors: false,
		},
		{
			name:        "Allow Update Adding Target",
			oldTemplate: oldGlobal.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{ClusterSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test": "prod"}}}
			}),
			wantErrors: false,
		},
		{
			name: "Allow Update Modifying Target",
			oldTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{ClusterSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test": "prod"}}}
			}),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{ClusterSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test": "dev"}}}
			}),
			wantErrors: false,
		},
		{
			name: "Allow Update Removing Target",
			oldTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Target = &kubermaticv1.PolicyTemplateTarget{ClusterSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"test": "prod"}}}
			}),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Target = nil
			}),
			wantErrors: false,
		},
		{
			name:        "Reject Update Visibility Global to Project",
			oldTemplate: oldGlobal.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
				pt.Spec.ProjectID = "new-proj"
			}),
			wantErrors: true, errorPaths: []string{"spec.visibility"},
		},
		{
			name:        "Reject Update Visibility Project to Global",
			oldTemplate: oldProject.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-project", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityGlobal
				pt.Spec.ProjectID = ""
			}),
			wantErrors: true, errorPaths: []string{"spec.visibility"},
		},
		{
			name:        "Reject Update ProjectID change",
			oldTemplate: oldProject.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-project", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
				pt.Spec.ProjectID = "proj-2"
			}),
			wantErrors: true, errorPaths: []string{"spec.projectID"},
		},
		{
			name:        "Reject Update Adding ProjectID to Global",
			oldTemplate: oldGlobal.DeepCopy(),
			newTemplate: createTestPolicyTemplate("immutable-global", func(pt *kubermaticv1.PolicyTemplate) {
				pt.Spec.ProjectID = "should-be-empty"
			}),
			wantErrors: true, errorPaths: []string{"spec.projectID"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := validator.ValidateUpdate(context.Background(), tt.oldTemplate.DeepCopy(), tt.newTemplate.DeepCopy())
			checkErrors(t, tt.name+" [Update]", err, tt.wantErrors, tt.errorPaths)
		})
	}
}

func TestAssertWarnings(t *testing.T) {
	validator := NewValidator(fake.NewClientBuilder().Build())
	match := map[string]interface{}{"any": []map[string]interface{}{{"resources": map[string]interface{}{"kinds": []string{"Pod"}}}}}
	templateWithRules := func(validates ...map[string]interface{}) *kubermaticv1.PolicyTemplate {
		rules := []map[string]interface{}{}
		for i, validate := range validates {
			rules = append(rules, map[string]interface{}{"name": fmt.Sprintf("rule-%d", i), "match": match, "validate": validate})
		}
		return createTestPolicyTemplate("assert", func(pt *kubermaticv1.PolicyTemplate) {
			pt.Spec.PolicySpec = runtime.RawExtension{Raw: mustMarshalJSON(map[string]interface{}{"rules": rules})}
		})
	}
	pattern := map[string]interface{}{"message": "name is required", "pattern": map[string]interface{}{"metadata": map[string]interface{}{"name": "?*"}}}
	assert := map[string]interface{}{"message": "name is required", "assert": map[string]interface{}{"object": map[string]interface{}{"metadata": map[string]interface{}{"name": "x"}}}}

	tests := []struct {
		name     string
		template *kubermaticv1.PolicyTemplate
		wantPath string
	}{
		{name: "pattern gives no warning", template: templateWithRules(pattern)},
		{name: "assert gives a warning for its rule", template: templateWithRules(pattern, assert), wantPath: "spec.policySpec.rules[1].validate.assert"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := admission.NewContextWithRequest(context.Background(), admission.Request{})
			createWarnings, err := validator.ValidateCreate(ctx, tt.template)
			if err != nil {
				t.Fatalf("create: %v", err)
			}
			updateWarnings, err := validator.ValidateUpdate(ctx, tt.template, tt.template)
			if err != nil {
				t.Fatalf("update: %v", err)
			}

			for operation, warnings := range map[string]admission.Warnings{"create": createWarnings, "update": updateWarnings} {
				if tt.wantPath == "" {
					if len(warnings) != 0 {
						t.Errorf("%s: expected no warnings, got %v", operation, warnings)
					}
					continue
				}
				if len(warnings) != 1 || !strings.HasPrefix(warnings[0], tt.wantPath+":") {
					t.Errorf("%s: expected one warning for %s, got %v", operation, tt.wantPath, warnings)
				}
			}
		})
	}
}

func TestValidateCreateCaller(t *testing.T) {
	// The KKP API impersonates GroupProjectBinding members with "<idp group>-<projectID>".
	validator := NewValidator(fake.NewClientBuilder().WithObjects(
		groupProjectBinding("sig-api-ui-editors", "kubermatic:sig-api-ui", "editors", "project-a"),
		groupProjectBinding("sig-api-ui-owners", "kubermatic:sig-api-ui", "owners", "project-c"),
		groupProjectBinding("auditors-viewers", "auditors", "viewers", "project-a"),
		groupProjectBinding("editors-team-editors", "editors-team", "editors", "project-a"),
		groupProjectBinding("owners-board-viewers", "owners-board", "viewers", "project-a"),
	).Build())

	projectTemplate := func(projectID string) *kubermaticv1.PolicyTemplate {
		return createTestPolicyTemplate("project-template", func(pt *kubermaticv1.PolicyTemplate) {
			pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
			pt.Spec.ProjectID = projectID
		})
	}
	globalEnforcedTemplate := createTestPolicyTemplate("global-template", func(pt *kubermaticv1.PolicyTemplate) {
		pt.Spec.Enforced = true
	})
	clusterTemplate := createTestPolicyTemplate("cluster-template", func(pt *kubermaticv1.PolicyTemplate) {
		pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityCluster
	})

	tests := []struct {
		name       string
		groups     []string
		noRequest  bool
		template   *kubermaticv1.PolicyTemplate
		wantError  bool
		errorPaths []string
	}{
		{
			name:      "no admission request in the context is rejected (fail closed)",
			noRequest: true,
			template:  projectTemplate("project-a"),
			wantError: true,
		},
		{
			name:     "caller without project groups (admin, KKP controllers) can create a Global template",
			groups:   []string{"system:masters", "system:authenticated"},
			template: globalEnforcedTemplate,
		},
		{
			name:     "owner can create a Project template for their project",
			groups:   []string{"owners-project-a", "system:authenticated"},
			template: projectTemplate("project-a"),
		},
		{
			name:     "editor can create a Project template for their project",
			groups:   []string{"editors-project-a", "system:authenticated"},
			template: projectTemplate("project-a"),
		},
		{
			name:     "editor of two projects can create a Project template for the second one",
			groups:   []string{"editors-project-a", "editors-project-b", "system:authenticated"},
			template: projectTemplate("project-b"),
		},
		{
			name:       "editor cannot create a Project template for another project",
			groups:     []string{"editors-project-a", "system:authenticated"},
			template:   projectTemplate("project-b"),
			errorPaths: []string{"spec.projectID"},
		},
		{
			name:       "viewer cannot create a Project template",
			groups:     []string{"viewers-project-a"},
			template:   projectTemplate("project-a"),
			errorPaths: []string{"spec.projectID"},
		},
		{
			name:       "project manager cannot create a Project template",
			groups:     []string{"projectmanagers-project-a"},
			template:   projectTemplate("project-a"),
			errorPaths: []string{"spec.projectID"},
		},
		{
			name:       "editor cannot create a Global template",
			groups:     []string{"editors-project-a"},
			template:   globalEnforcedTemplate,
			errorPaths: []string{"spec.visibility"},
		},
		{
			name:       "owner cannot create a Cluster template",
			groups:     []string{"owners-project-a"},
			template:   clusterTemplate,
			errorPaths: []string{"spec.visibility"},
		},
		{
			name:     "editor via GroupProjectBinding can create a Project template for their project",
			groups:   []string{"kubermatic:sig-api-ui-project-a", "system:authenticated"},
			template: projectTemplate("project-a"),
		},
		{
			name:     "owner via GroupProjectBinding can create a Project template for their project",
			groups:   []string{"kubermatic:sig-api-ui-project-c", "system:authenticated"},
			template: projectTemplate("project-c"),
		},
		{
			name:       "editor via GroupProjectBinding cannot create a Project template for another project",
			groups:     []string{"kubermatic:sig-api-ui-project-a", "system:authenticated"},
			template:   projectTemplate("project-b"),
			errorPaths: []string{"spec.projectID"},
		},
		{
			name:       "editor via GroupProjectBinding cannot create a Cluster template",
			groups:     []string{"kubermatic:sig-api-ui-project-a", "system:authenticated"},
			template:   clusterTemplate,
			errorPaths: []string{"spec.visibility"},
		},
		{
			name:       "editor via GroupProjectBinding cannot create a Global template",
			groups:     []string{"kubermatic:sig-api-ui-project-a", "system:authenticated"},
			template:   globalEnforcedTemplate,
			errorPaths: []string{"spec.visibility"},
		},
		{
			name:       "viewer via GroupProjectBinding cannot create a Project template",
			groups:     []string{"auditors-project-a", "system:authenticated"},
			template:   projectTemplate("project-a"),
			errorPaths: []string{"spec.projectID"},
		},
		{
			name:     "editor via GroupProjectBinding whose IdP group starts with a role name can create for their project",
			groups:   []string{"editors-team-project-a", "system:authenticated"},
			template: projectTemplate("project-a"),
		},
		{
			name:       "viewer via GroupProjectBinding whose IdP group starts with a role name cannot create",
			groups:     []string{"owners-board-project-a", "system:authenticated"},
			template:   projectTemplate("project-a"),
			errorPaths: []string{"spec.projectID"},
		},
		{
			name:       "IdP group bound in other projects gives no role in this project",
			groups:     []string{"editors-team-project-c", "system:authenticated"},
			template:   projectTemplate("project-c"),
			errorPaths: []string{"spec.projectID"},
		},
		{
			name:     "direct viewer who is also an editor via GroupProjectBinding can create for the project",
			groups:   []string{"kubermatic:sig-api-ui-project-a", "system:authenticated", "viewers-project-a"},
			template: projectTemplate("project-a"),
		},
		{
			name:     "group that only starts with a role word is not a project group",
			groups:   []string{"ownership-team", "system:authenticated"},
			template: globalEnforcedTemplate,
		},
		{
			name:     "group matching no binding is not a project group",
			groups:   []string{"kubermatic:sig-api-ui-project-b", "system:authenticated"},
			template: clusterTemplate,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			if !tt.noRequest {
				ctx = requestContext(admissionv1.Create, "user@example.com", tt.groups...)
			}

			_, err := validator.ValidateCreate(ctx, tt.template.DeepCopy())
			checkErrors(t, tt.name, err, tt.wantError || len(tt.errorPaths) > 0, tt.errorPaths)
		})
	}
}

func TestValidateCreateFailsWhenGroupProjectBindingsCannotBeListed(t *testing.T) {
	client := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
		List: func(_ context.Context, _ ctrlruntimeclient.WithWatch, _ ctrlruntimeclient.ObjectList, _ ...ctrlruntimeclient.ListOption) error {
			return errors.New("list failed")
		},
	}).Build()
	validator := NewValidator(client)

	template := createTestPolicyTemplate("cluster-template", func(pt *kubermaticv1.PolicyTemplate) {
		pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityCluster
	})
	ctx := requestContext(admissionv1.Create, "user@example.com", "kubermatic:sig-api-ui-project-a")

	if _, err := validator.ValidateCreate(ctx, template); err == nil || !strings.Contains(err.Error(), "failed to list GroupProjectBindings") {
		t.Fatalf("expected the GroupProjectBinding list error, got %v", err)
	}
}

func TestValidateCreateWithDuplicateGroupProjectBindings(t *testing.T) {
	// duplicates from before the GroupProjectBinding webhook rejected them; RBAC grants all of them
	validator := NewValidator(fake.NewClientBuilder().WithObjects(
		groupProjectBinding("legacy-1-editors", "legacy", "editors", "project-a"),
		groupProjectBinding("legacy-2-viewers", "legacy", "viewers", "project-a"),
	).Build())

	template := createTestPolicyTemplate("project-template", func(pt *kubermaticv1.PolicyTemplate) {
		pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
		pt.Spec.ProjectID = "project-a"
	})
	ctx := requestContext(admissionv1.Create, "user@example.com", "legacy-project-a", "system:authenticated")

	_, err := validator.ValidateCreate(ctx, template)
	checkErrors(t, "duplicate bindings", err, false, nil)
}

// groupProjectBinding returns a binding that gives an IdP group a role in a project.
func groupProjectBinding(name, group, role, projectID string) ctrlruntimeclient.Object {
	return &kubermaticv1.GroupProjectBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		Spec: kubermaticv1.GroupProjectBindingSpec{
			Group:     group,
			Role:      role,
			ProjectID: projectID,
		},
	}
}

// requestContext returns a context with an admission request, as the webhook server passes it.
func requestContext(op admissionv1.Operation, username string, groups ...string) context.Context {
	return admission.NewContextWithRequest(context.Background(), admission.Request{
		AdmissionRequest: admissionv1.AdmissionRequest{
			Operation: op,
			UserInfo: authenticationv1.UserInfo{
				Username: username,
				Groups:   groups,
			},
		},
	})
}

// adminRequestContext returns a create request of a caller without project groups, like the KKP API's privileged client.
func adminRequestContext() context.Context {
	return requestContext(admissionv1.Create, "system:serviceaccount:kubermatic:kubermatic-api",
		"system:serviceaccounts", "system:authenticated")
}

func TestValidateUpdateIgnoresCaller(t *testing.T) {
	validator := NewValidator(fake.NewClientBuilder().Build())

	template := createTestPolicyTemplate("project-template", func(pt *kubermaticv1.PolicyTemplate) {
		pt.Spec.Visibility = kubermaticv1.PolicyTemplateVisibilityProject
		pt.Spec.ProjectID = "project-a"
	})
	updated := template.DeepCopy()
	updated.Spec.Description = "changed"

	// updates are authorized by the per-template RBAC, the webhook does not check the caller
	ctx := requestContext(admissionv1.Update, "user@example.com", "editors-project-a")

	_, err := validator.ValidateUpdate(ctx, template, updated)
	checkErrors(t, "update by an editor", err, false, nil)
}
