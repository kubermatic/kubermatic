# KubeLB CCM integration

KKP runs KubeLB EE CCM v1.6.0 in the Seed cluster and manages its RBAC,
SyncSecret CRD and TenantWAFPolicy CRD in the user cluster. The CRDs are sourced
from the KubeLB EE v1.6.0 CCM chart. In mTLS mode, the tenant proxy runs in the
user cluster's `kube-system` namespace.

## Project defaults

Changes to `Project.spec.defaultTenantSpec` are applied to new and existing
KubeLB Tenants with Server-Side Apply. Removing a previously adopted default
removes fields owned only by KKP. Other managers' settings are preserved;
conflicts are reported as reconciliation errors without forcing ownership.
Conflicts on active Tenants do not stop CCM maintenance.

Legacy ownership from `seed-controller-manager` is adopted only for KKP labels
and fields explicitly set in the current project defaults. Omitted legacy fields
are retained because their original configuration is unknown. Once a field is
adopted, subsequent removal from the project defaults works normally.

Custom management-cluster credentials must allow `patch` on
`tenants.kubelb.k8c.io`.

## Data plane classification

KKP always sets `spec.dataPlane: Managed` on the Tenants it creates. A
`dataPlane` value in `Project.spec.defaultTenantSpec` is ignored. If another
manager changes the field, KKP takes ownership of it and sets it back to
`Managed` the next time it reconciles the cluster. The kubelb-manager chart can
reject such changes; see `kkpintegration.tenantProtection` in KubeLB.

Upgrade the KubeLB CRDs before KKP. With a Tenant CRD older than KubeLB v1.6,
KKP leaves the field out and the Tenant stays `External` until the CRDs are
upgraded and the cluster is reconciled again.

## Validating webhook

The CCM serves a validating webhook for Services of type LoadBalancer, Ingresses
and Gateway API resources. It refuses requests that KubeLB would reject later.
This is early feedback and not the enforcement: the KubeLB manager applies the
same rules without the webhook.

The webhook is on by default. `disableWebhook` in the datacenter or cluster KubeLB
settings turns it off, and a cluster cannot turn it on again if the datacenter
turned it off. `extraArgs` cannot change the webhook flags. With
`ingress-conversion-only` in `extraArgs`, the webhook is off.

`webhookFailurePolicy` in the cluster settings overrides the datacenter:

- `Ignore` (default): if the CCM does not answer, the API server accepts the
  request without a message. If the API server cannot reach the CCM, such a
  request can take up to 5 seconds longer.
- `Fail`: if the CCM does not answer, new and changed Services of type
  LoadBalancer, Ingresses and Gateway API resources outside of `kube-system` are
  refused. Other Services and objects in deletion are not affected. This also
  applies until the first CCM runs, for example after KubeLB was turned on.

The controller in the Seed cluster creates the Service, the network policies and
the serving certificate `kubelb-ccm-webhook-serving-cert`. The
user-cluster-controller-manager registers the webhook as
`kubermatic-kubelb-ccm` while this Secret exists, and reads the failure policy
from its annotation.

If the management cluster is down while the webhook is turned off, the CCM
Deployment keeps the volume of the deleted Secret. A new CCM pod then waits until
the management cluster is back.

A CCM older than v1.6 does not know the webhook flags and exits. Set
`disableWebhook` when you pin such an image.

## Images

The xDS writer uses the configured CCM image. Envoy and shutdown-manager image
defaults are defined in [images.go](resources/seed-cluster/images.go).
`overwriteRegistry` applies to default images; an explicit CCM image repository
takes precedence. The installer mirrors all three images.

## Private registries

User-cluster nodes can use `Cluster.spec.imagePullSecret` for registry access.
Alternatively, create registry Secrets in user-cluster `kube-system` and reference
them through datacenter or cluster KubeLB settings:

```yaml
extraArgs:
  tenant-proxy-image-pull-secrets: "registry-credentials"
```

A cluster `extraArgs` map replaces the datacenter map, including when empty.
Custom images supplied through `extraArgs` must also be listed in
KubermaticConfiguration `spec.mirrorImages` for mirroring.
