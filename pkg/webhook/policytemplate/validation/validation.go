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
	"fmt"
	"strings"

	kubermaticv1 "k8c.io/kubermatic/sdk/v2/apis/kubermatic/v1"
	"k8c.io/kubermatic/v2/pkg/controller/master-controller-manager/rbac"
	"k8c.io/kubermatic/v2/pkg/validation"

	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/webhook/admission"
)

var _ admission.Validator[*kubermaticv1.PolicyTemplate] = &validator{}

// validator for validating Kubermatic PolicyTemplate CRs.
type validator struct {
	client ctrlruntimeclient.Client
}

// NewValidator returns a new policy template validator.
func NewValidator(client ctrlruntimeclient.Client) *validator {
	return &validator{
		client: client,
	}
}

func (v *validator) ValidateCreate(ctx context.Context, obj *kubermaticv1.PolicyTemplate) (admission.Warnings, error) {
	// fail closed: without the admission request the caller cannot be checked
	req, err := admission.RequestFromContext(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get the admission request: %w", err)
	}

	creatorErrs, err := v.validateCreator(ctx, req.UserInfo.Groups, obj)
	if err != nil {
		return nil, err
	}

	allErrs := v.validate(ctx, obj)
	allErrs = append(allErrs, creatorErrs...)

	return validation.PolicyTemplateWarnings(obj), allErrs.ToAggregate()
}

func (v *validator) ValidateUpdate(ctx context.Context, oldTemplate, newTemplate *kubermaticv1.PolicyTemplate) (admission.Warnings, error) {
	allErrs := v.validate(ctx, newTemplate)

	specPath := field.NewPath("spec")
	if oldTemplate.Spec.Visibility != newTemplate.Spec.Visibility {
		allErrs = append(allErrs, field.Invalid(specPath.Child("visibility"), newTemplate.Spec.Visibility, "visibility is immutable"))
	}
	if oldTemplate.Spec.ProjectID != newTemplate.Spec.ProjectID {
		allErrs = append(allErrs, field.Invalid(specPath.Child("projectID"), newTemplate.Spec.ProjectID, "projectID is immutable"))
	}

	return validation.PolicyTemplateWarnings(newTemplate), allErrs.ToAggregate()
}

func (v *validator) ValidateDelete(ctx context.Context, obj *kubermaticv1.PolicyTemplate) (admission.Warnings, error) {
	return nil, nil
}

func (v *validator) validate(ctx context.Context, template *kubermaticv1.PolicyTemplate) field.ErrorList {
	err := validation.ValidatePolicyTemplate(template)

	return err
}

// validateCreator lets project members create only Project templates for a project they own or
// edit, since RBAC cannot limit "create" by spec. Other callers (admins via the KKP API, KKP
// controllers, cluster admins) are not restricted.
func (v *validator) validateCreator(ctx context.Context, groups []string, template *kubermaticv1.PolicyTemplate) (field.ErrorList, error) {
	bindings := &kubermaticv1.GroupProjectBindingList{}
	if err := v.client.List(ctx, bindings); err != nil {
		return nil, fmt.Errorf("failed to list GroupProjectBindings: %w", err)
	}

	isMember, roles := projectMembership(groups, bindings.Items, template.Spec.ProjectID)
	if !isMember {
		return nil, nil
	}

	specPath := field.NewPath("spec")
	if template.Spec.Visibility != kubermaticv1.PolicyTemplateVisibilityProject {
		return field.ErrorList{field.Forbidden(specPath.Child("visibility"),
			fmt.Sprintf("only administrators can create policy templates with visibility %q", template.Spec.Visibility))}, nil
	}

	if !roles.HasAny(rbac.OwnerGroupNamePrefix, rbac.EditorGroupNamePrefix) {
		return field.ErrorList{field.Forbidden(specPath.Child("projectID"),
			fmt.Sprintf("only owners and editors of project %q can create policy templates for it", template.Spec.ProjectID))}, nil
	}

	return nil, nil
}

// projectMembership returns whether any group comes from a project membership, and the roles
// the groups carry in the given project. The KKP API impersonates members with
// "<role>-<projectID>" (UserProjectBinding) or "<idp group>-<projectID>" (GroupProjectBinding).
func projectMembership(groups []string, bindings []kubermaticv1.GroupProjectBinding, projectID string) (bool, sets.Set[string]) {
	bindingsByGroup := map[string][]kubermaticv1.GroupProjectBinding{}
	for _, binding := range bindings {
		group := fmt.Sprintf("%s-%s", binding.Spec.Group, binding.Spec.ProjectID)
		bindingsByGroup[group] = append(bindingsByGroup[group], binding)
	}

	isMember := false
	roles := sets.New[string]()

	for _, group := range groups {
		for _, binding := range bindingsByGroup[group] {
			isMember = true
			if binding.Spec.ProjectID == projectID {
				roles.Insert(binding.Spec.Role)
			}
		}

		for _, role := range rbac.AllGroupsPrefixes {
			if strings.HasPrefix(group, role+"-") {
				isMember = true
			}
			if group == fmt.Sprintf("%s-%s", role, projectID) {
				roles.Insert(role)
			}
		}
	}

	return isMember, roles
}
