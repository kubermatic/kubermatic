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
	"testing"

	"k8c.io/kubermatic/v2/pkg/test/fake"

	authorizationv1 "k8s.io/api/authorization/v1"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

func TestCheckAccess(t *testing.T) {
	table := []access{
		{verbs: "get list", resource: "pods/log", namespace: "ns", allowed: canRead},
		{verbs: "delete", resource: "deployments.apps", name: "web", allowed: nobody},
	}

	testcases := []struct {
		name     string
		allow    func(group string, attr *authorizationv1.ResourceAttributes) bool
		expected string
	}{
		{
			name: "all permissions are correct",
			allow: func(group string, attr *authorizationv1.ResourceAttributes) bool {
				return group != "projectmanagers-p1" && attr.Resource == "pods" && attr.Subresource == "log" && attr.Namespace == "ns"
			},
		},
		{
			name: "the error lists all wrong permissions",
			allow: func(group string, attr *authorizationv1.ResourceAttributes) bool {
				switch attr.Verb {
				case "list":
					return true
				case "get":
					return group != "projectmanagers-p1"
				default:
					return group == "editors-p1" && attr.Group == "apps" && attr.Name == "web"
				}
			},
			expected: "wrong permissions:\n" +
				"projectmanagers: list pods/log in namespace ns: expected denied, actual allowed (test)\n" +
				"editors: delete deployments.apps web: expected denied, actual allowed (test)",
		},
	}

	for _, tc := range testcases {
		t.Run(tc.name, func(t *testing.T) {
			client := fake.NewClientBuilder().WithInterceptorFuncs(interceptor.Funcs{
				Create: func(_ context.Context, _ ctrlruntimeclient.WithWatch, obj ctrlruntimeclient.Object, _ ...ctrlruntimeclient.CreateOption) error {
					review := obj.(*authorizationv1.SubjectAccessReview)
					review.Status.Allowed = tc.allow(review.Spec.Groups[0], review.Spec.ResourceAttributes)
					review.Status.Reason = "test"
					return nil
				},
			}).Build()

			actual := ""
			if err := checkAccess(t.Context(), client, groupsOf("p1"), table); err != nil {
				actual = err.Error()
			}

			if actual != tc.expected {
				t.Fatalf("expected error %q, got %q", tc.expected, actual)
			}
		})
	}
}
