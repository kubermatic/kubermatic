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
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strings"
	"time"

	"k8c.io/kubermatic/v2/pkg/kubernetes"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	ctrlruntimeclient "sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

const (
	// ComponentLabel is set on the Secrets with the installed manifests.
	// Its value is the name of the component.
	ComponentLabel = "kubermatic.k8c.io/seed-component"

	// secretFinalizer keeps a deleted Secret until KKP has read it, because only this Secret tells which
	// objects KKP created.
	secretFinalizer = "kubermatic.k8c.io/seed-component-manifest"

	secretKey         = "manifests.yaml"
	manifestSeparator = "-manifest-"
	hashBytes         = 8
	recoverySuffix    = "-recovery"
)

// Saved is a manifest that was read from its Secret.
type Saved struct {
	Secret  *corev1.Secret
	Objects []*unstructured.Unstructured
	// Err is set if the Secret does not contain the manifest that KKP wrote.
	Err error
}

// NewSecret returns the Secret for a manifest. Its name contains a hash of the content, so another
// manifest has another name. The Secret is immutable.
func NewSecret(component, namespace string, objects []*unstructured.Unstructured) (*corev1.Secret, error) {
	var content bytes.Buffer
	for _, object := range objects {
		encoded, err := yaml.Marshal(object.Object)
		if err != nil {
			return nil, fmt.Errorf("failed to encode %s: %w", describe(object), err)
		}
		content.WriteString("---\n")
		content.Write(encoded)
	}

	return newSecret(component, namespace, content.Bytes()), nil
}

func newSecret(component, namespace string, content []byte) *corev1.Secret {
	return &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:       secretName(component, content),
			Namespace:  namespace,
			Labels:     map[string]string{ComponentLabel: component},
			Finalizers: []string{secretFinalizer},
		},
		Data:      map[string][]byte{secretKey: content},
		Immutable: ptr.To(true),
	}
}

func secretName(component string, content []byte) string {
	hash := sha256.Sum256(content)

	return component + manifestSeparator + hex.EncodeToString(hash[:hashBytes])
}

func belongsTo(component, name string) bool {
	hash, ok := strings.CutPrefix(strings.TrimSuffix(name, recoverySuffix), component+manifestSeparator)
	if !ok || len(hash) != hex.EncodedLen(hashBytes) {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil
}

// Save creates the Secret. A Secret with the same name and other content is replaced.
// The reader must not use the cache, because the cache can still show a Secret that was already deleted.
func Save(ctx context.Context, client ctrlruntimeclient.Client, reader ctrlruntimeclient.Reader, secret *corev1.Secret) error {
	existing := &corev1.Secret{}
	err := reader.Get(ctx, ctrlruntimeclient.ObjectKeyFromObject(secret), existing)
	switch {
	case apierrors.IsNotFound(err):
		return create(ctx, client, secret)
	case err != nil:
		return fmt.Errorf("failed to get the Secret with the manifest: %w", err)
	case !equality.Semantic.DeepEqual(existing.Data, secret.Data):
		if err := deleteSecret(ctx, client, existing); err != nil {
			return err
		}
		return create(ctx, client, secret)
	}

	// Kubernetes protects only the content of an immutable Secret
	updated := existing.DeepCopy()
	updated.Immutable = secret.Immutable
	kubernetes.EnsureLabels(updated, secret.Labels)
	kubernetes.AddFinalizer(updated, secret.Finalizers...)
	if !equality.Semantic.DeepEqual(existing, updated) {
		if err := client.Update(ctx, updated); err != nil {
			return err
		}
	}

	return waitForCache(ctx, client, updated)
}

func create(ctx context.Context, client ctrlruntimeclient.Client, secret *corev1.Secret) error {
	key := ctrlruntimeclient.ObjectKeyFromObject(secret)
	if err := client.Create(ctx, secret); err != nil {
		return fmt.Errorf("failed to save the manifest in Secret %s: %s", key, safeReason(err))
	}

	return waitForCache(ctx, client, secret)
}

// waitForCache makes sure that the next List contains the Secret, and not one with the same name that was
// deleted before.
func waitForCache(ctx context.Context, client ctrlruntimeclient.Client, secret *corev1.Secret) error {
	key := ctrlruntimeclient.ObjectKeyFromObject(secret)
	err := wait.PollUntilContextTimeout(ctx, 10*time.Millisecond, 10*time.Second, true, func(ctx context.Context) (bool, error) {
		current := &corev1.Secret{}
		err := client.Get(ctx, key, current)
		return current.UID == secret.UID, ctrlruntimeclient.IgnoreNotFound(err)
	})
	if err != nil {
		return fmt.Errorf("failed to wait for Secret %s: %w", key, err)
	}

	return nil
}

func deleteSecret(ctx context.Context, client ctrlruntimeclient.Client, secret *corev1.Secret) error {
	if err := kubernetes.TryRemoveFinalizer(ctx, client, secret.DeepCopy(), secretFinalizer); err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if err := client.Delete(ctx, secret, ctrlruntimeclient.Preconditions{UID: &secret.UID}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("failed to delete Secret %s: %w", ctrlruntimeclient.ObjectKeyFromObject(secret), err)
	}

	return nil
}

// IsManifest includes Secrets whose label was removed while the operator was offline.
func IsManifest(secret ctrlruntimeclient.Object) bool {
	return secret.GetLabels()[ComponentLabel] != "" || kubernetes.HasFinalizer(secret, secretFinalizer)
}

// List returns all saved manifests of a component. There can be more than one if an upgrade was interrupted.
// Only restore deleted Secrets while the component is enabled. Removal can use the terminating Secret.
func List(ctx context.Context, client ctrlruntimeclient.Client, component, namespace string, restore bool) ([]Saved, error) {
	secrets := &corev1.SecretList{}
	if err := client.List(ctx, secrets, ctrlruntimeclient.InNamespace(namespace)); err != nil {
		return nil, fmt.Errorf("failed to list the Secrets with the manifests: %w", err)
	}

	var saved []Saved
	var restoreErr error
	byName := map[string]Saved{}
	for i := range secrets.Items {
		secret := &secrets.Items[i]
		if !IsManifest(secret) || !belongsTo(component, secret.Name) {
			continue
		}
		objects, err := read(component, secret)
		if err != nil && secret.DeletionTimestamp != nil {
			if cleanupErr := deleteSecret(ctx, client, secret); cleanupErr != nil {
				restoreErr = cleanupErr
				saved = append(saved, Saved{Secret: secret, Err: err})
			}
			continue
		}

		item := Saved{Secret: secret, Objects: objects, Err: err}
		if restore && err == nil {
			byName[secret.Name] = item
		} else {
			saved = append(saved, item)
		}
	}

	// keep the inventory for ownership checks even when a Secret cannot be restored
	for name, item := range byName {
		original := strings.TrimSuffix(name, recoverySuffix)
		if name != original && byName[original].Secret != nil {
			continue
		}
		if restoreErr == nil {
			secret, err := restoreSecret(ctx, client, component, byName[original].Secret, byName[original+recoverySuffix].Secret)
			if err != nil {
				restoreErr = err
			} else {
				item.Secret = secret
			}
		}
		saved = append(saved, item)
	}
	return saved, restoreErr
}

// keep a second copy until the original name is available again. Either create can be
// refused, and the controller can restart between any two writes.
func restoreSecret(ctx context.Context, client ctrlruntimeclient.Client, component string, original, recovery *corev1.Secret) (*corev1.Secret, error) {
	if original != nil && original.DeletionTimestamp != nil {
		if recovery == nil {
			recovery = newSecret(component, original.Namespace, original.Data[secretKey])
			recovery.Name += recoverySuffix
			if err := create(ctx, client, recovery); err != nil {
				return nil, err
			}
		}
		if err := deleteSecret(ctx, client, original); err != nil {
			return nil, err
		}
		original = nil
	}

	if original == nil {
		original = newSecret(component, recovery.Namespace, recovery.Data[secretKey])
		if err := create(ctx, client, original); err != nil {
			return nil, err
		}
	}
	if recovery != nil {
		if err := deleteSecret(ctx, client, recovery); err != nil {
			return nil, err
		}
	}
	return original, nil
}

func read(component string, secret *corev1.Secret) ([]*unstructured.Unstructured, error) {
	content := secret.Data[secretKey]

	// the list of objects decides what KKP deletes, so it must be the one that KKP wrote
	if strings.TrimSuffix(secret.Name, recoverySuffix) != secretName(component, content) {
		return nil, fmt.Errorf("the content of Secret %s/%s was changed, delete this Secret", secret.Namespace, secret.Name)
	}

	objects, err := Parse(content)
	if err != nil {
		return nil, fmt.Errorf("cannot read the manifest in Secret %s/%s: %w", secret.Namespace, secret.Name, err)
	}

	return objects, nil
}
