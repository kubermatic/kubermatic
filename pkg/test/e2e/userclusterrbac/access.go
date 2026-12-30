/*
Copyright 2026 The Kubermatic Kubernetes Platform contributors.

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

package userclusterrbac

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"k8c.io/kubermatic/v2/pkg/util/wait"

	authorizationv1 "k8s.io/api/authorization/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
)

// access is one row of a permission table: the roles in allowed can use each of
// the verbs on the resource, and all other roles can use none of them.
type access struct {
	verbs string
	// resource is written like in "kubectl auth can-i", for example "deployments.apps" or "pods/log".
	resource string
	// without a namespace, the row is about all namespaces.
	namespace string
	// without a name, the row is about all objects. This is the only correct way
	// to check "create", because the name is not known to RBAC at that point.
	name    string
	allowed []string
}

// checkAccess asks the API server about each role, verb and resource in the
// table. It waits for access that is missing, because KKP needs some time to
// create the RBAC objects of a new cluster. The error lists all wrong entries.
func checkAccess(ctx context.Context, client ctrlruntimeclient.Client, groupName func(role string) string, table []access) error {
	return wait.PollImmediate(ctx, pollInterval, reconcileTimeout, func(context.Context) (transient error, terminal error) {
		var (
			wrong   []string
			missing bool
		)

		for _, row := range table {
			for _, role := range allRoles {
				for _, verb := range strings.Fields(row.verbs) {
					// the context of the poll is not used here. close to its deadline, an error of
					// the rate limiter would replace the list of wrong entries.
					status, err := reviewAccess(ctx, client, groupName(role), verb, row)
					if err != nil {
						return fmt.Errorf("failed to check if %s can %s: %w", role, row.describe(verb), err), nil
					}

					expected := slices.Contains(row.allowed, role)
					switch {
					case expected && !status.Allowed:
						missing = true
						line := fmt.Sprintf("%s: %s: expected allowed, actual denied", role, row.describe(verb))
						if status.EvaluationError != "" {
							line += " (" + status.EvaluationError + ")"
						}
						wrong = append(wrong, line)
					case !expected && status.Allowed:
						wrong = append(wrong, fmt.Sprintf("%s: %s: expected denied, actual allowed (%s)", role, row.describe(verb), status.Reason))
					}
				}
			}
		}

		if len(wrong) == 0 {
			return nil, nil
		}

		err := errors.New("wrong permissions:\n" + strings.Join(wrong, "\n"))
		if missing {
			return err, nil
		}

		return nil, err
	})
}

func reviewAccess(ctx context.Context, client ctrlruntimeclient.Client, group, verb string, row access) (authorizationv1.SubjectAccessReviewStatus, error) {
	name, subresource, _ := strings.Cut(row.resource, "/")
	resource := schema.ParseGroupResource(name)

	review := &authorizationv1.SubjectAccessReview{
		Spec: authorizationv1.SubjectAccessReviewSpec{
			// the API server adds system:authenticated to real requests, but not to reviews
			Groups: []string{group, "system:authenticated"},
			ResourceAttributes: &authorizationv1.ResourceAttributes{
				Verb:        verb,
				Group:       resource.Group,
				Resource:    resource.Resource,
				Subresource: subresource,
				Namespace:   row.namespace,
				Name:        row.name,
			},
		},
	}

	err := client.Create(ctx, review)

	return review.Status, err
}

func (a access) describe(verb string) string {
	s := verb + " " + a.resource
	if a.name != "" {
		s += " " + a.name
	}
	if a.namespace != "" {
		s += " in namespace " + a.namespace
	}

	return s
}
