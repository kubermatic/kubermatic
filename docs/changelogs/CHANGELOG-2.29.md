# Kubermatic 2.29

- [v2.29.0](#v2290)
- [v2.29.1](#v2291)
- [v2.29.2](#v2292)
- [v2.29.3](#v2293)
- [v2.29.4](#v2294)
- [v2.29.5](#v2295)
- [v2.29.6](#v2296)
- [v2.29.7](#v2297)
- [v2.29.8](#v2298)
- [v2.29.9](#v2299)
- [v2.29.10](#v22910)
- [v2.29.11](#v22911)
- [v2.29.13](#v22913)
- [v2.29.14](#v22914)
- [v2.29.15](#v22915)
- [v2.29.16](#v22916)

## v2.29.16

**GitHub release: [v2.29.16](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.16)**

### Cloud Providers

#### Hetzner

- The CCM now defaults the load balancer location to the datacenter location. LoadBalancer Services without a Hetzner location or network-zone annotation no longer stay Pending; Services that were stuck will get a load balancer created after the upgrade. New load balancers for Services that set only `load-balancer.hetzner.cloud/network-zone` are now created in the datacenter location; add `load-balancer.hetzner.cloud/location: ""` to keep using the network zone ([#16788](https://github.com/kubermatic/kubermatic/pull/16788))

### Bugfixes

- The Prometheus recording rules for pod CPU and memory requests no longer count completed pods, which could cause false KubeCPUOvercommit and KubeMemOvercommit alerts ([#16939](https://github.com/kubermatic/kubermatic/pull/16939))
- The `UserClusterPrometheusAbsent` alert no longer fails to evaluate for user clusters that run more than one Prometheus replica ([#16987](https://github.com/kubermatic/kubermatic/pull/16987))

### Updates

- Update KubeLB to [v1.2.2](https://docs.kubermatic.com/kubelb/v1.2/release-notes/#v122) ([#17037](https://github.com/kubermatic/kubermatic/pull/17037))

### Dashboard and API

#### Bugfixes

- Fix cut-off borders and misaligned provider buttons in the cluster creation wizard ([#8532](https://github.com/kubermatic/dashboard/pull/8532))

## v2.29.15

**GitHub release: [v2.29.15](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.15)**

### Supported Kubernetes Versions

- Add support for k8s patch release v1.34.13 ([#16838](https://github.com/kubermatic/kubermatic/pull/16838))

#### Supported Versions

- v1.34.13

### Bugfixes

- Only project owners and admins can create GroupProjectBindings, and a GroupProjectBinding cannot grant a role higher than the requester's own project role ([#16926](https://github.com/kubermatic/kubermatic/pull/16926))
- Leftover web terminal `kubeconfig-*` Secrets are now removed from `kube-system` in user clusters ([#16883](https://github.com/kubermatic/kubermatic/pull/16883))
- The seed alert KubeletTooManyPods fires again ([#16829](https://github.com/kubermatic/kubermatic/pull/16829))
- The seed alerts PromBadConfig, PromRuleFailures, PromRemoteStorageFailures, PromAlertmanagerBadConfig and PromAlertsFailed fire again, so seeds with a failing Alertmanager receiver now get a PromAlertsFailed alert ([#16824](https://github.com/kubermatic/kubermatic/pull/16824))

### Updates

- Update the machine-controller image to [v1.64.6](https://github.com/kubermatic/machine-controller/releases/tag/v1.64.6) and the operating-system-manager image to [v1.8.2](https://github.com/kubermatic/operating-system-manager/releases/tag/v1.8.2) ([#16935](https://github.com/kubermatic/kubermatic/pull/16935))
- Update Go version to 1.25.14 ([#16915](https://github.com/kubermatic/kubermatic/pull/16915))
- Update the kubectl binaries in the KKP image to v1.34.13 and v1.32.13, and helm to v3.22.1 ([#16908](https://github.com/kubermatic/kubermatic/pull/16908))
- Update the utility container image to 2.11.0 across all charts and controllers ([#16840](https://github.com/kubermatic/kubermatic/pull/16840))
- Update the Envoy Gateway proxy to v1.36.12, and the nodeport-proxy and MLA alertmanager-proxy Envoy to v1.37.8 ([#16796](https://github.com/kubermatic/kubermatic/pull/16796), [#16799](https://github.com/kubermatic/kubermatic/pull/16799))

### Dashboard and API

#### New Features

- Add an "OIDC group" option to user cluster group bindings that adds the cluster's OIDC groups prefix (e.g. `oidc:`) to the group name, so bindings for OIDC groups take effect ([#8522](https://github.com/kubermatic/dashboard/pull/8522))

#### Bugfixes

- Only admins and project owners can create group bindings of a project through the API ([#8519](https://github.com/kubermatic/dashboard/pull/8519))
- The web terminal websocket now answers refused requests with an HTTP error status. `GET /api/v2/kubeconfig/secret` is rejected when the web terminal is disabled, and when the OIDC login does not belong to the user the terminal was opened for ([#8478](https://github.com/kubermatic/dashboard/pull/8478))
- The web terminal cleanup Job now also deletes the kubeconfig Secret when the session expires, and the Secret gets the `app=webterminal` label like the other web terminal resources ([#8470](https://github.com/kubermatic/dashboard/pull/8470))
- Fix project and cluster pages staying empty when loading the project list takes longer than the refresh interval ([#8517](https://github.com/kubermatic/dashboard/pull/8517))
- Fix applications selected during cluster creation or from a cluster template ignoring the ApplicationInstallation namespace configured in `KubermaticConfiguration.spec.userCluster.applications.namespace` ([#8421](https://github.com/kubermatic/dashboard/pull/8421))
- Align the icon box and the version field of the Control Plane and CNI Plugin boxes on the cluster details page ([#8460](https://github.com/kubermatic/dashboard/pull/8460))

#### Updates

- Update Go version to 1.25.14 ([#8501](https://github.com/kubermatic/dashboard/pull/8501))
- Update web dependencies to fix known security vulnerabilities ([#8473](https://github.com/kubermatic/dashboard/pull/8473))

## v2.29.14

**GitHub release: [v2.29.14](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.14)**

### Bugfixes

- Fix the KubeVirt cluster isolation NetworkPolicy (namespaced mode with `networkPolicy.mode: deny`) allowing egress to all ports on the configured DNS nameservers. Egress to the nameservers is now restricted to 53/TCP and 53/UDP, and existing policies are updated automatically ([#16758](https://github.com/kubermatic/kubermatic/pull/16758))

## v2.29.13

**GitHub release: [v2.29.13](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.13)**

### Supported Kubernetes Versions

- Add support for k8s patch release v1.34.12 ([#16550](https://github.com/kubermatic/kubermatic/pull/16550))

#### Supported Versions

- v1.34.12

### Bugfixes

- Fix Flatcar node auto-upgrades by updating flatcar-linux-update-operator to v0.10.0 ([#16610](https://github.com/kubermatic/kubermatic/pull/16610))
- Fix PolicyBindings staying inactive when Kyverno policies contain server-defaulted fields ([#16619](https://github.com/kubermatic/kubermatic/pull/16619))

### Updates

- Pull MinIO images and charts from the Kubermatic mirror registry ([#16517](https://github.com/kubermatic/kubermatic/pull/16517))

### Dashboard and API

#### Bugfixes

- Fix empty rows in the admin static labels form ([#8327](https://github.com/kubermatic/dashboard/pull/8327))

#### Updates

- Update web-terminal image version to v0.11.1 ([#8332](https://github.com/kubermatic/dashboard/pull/8332))

## v2.29.11

**GitHub release: [v2.29.11](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.11)**

### Supported Kubernetes Versions

- Add support for k8s patch release v1.34.11 ([#16301](https://github.com/kubermatic/kubermatic/pull/16301))

#### Supported Versions

- v1.34.11

### Cloud Providers

#### OpenStack

- Update OpenStack Cinder CSI sidecar images (csi-attacher v4.12.0, csi-snapshotter v8.6.0, livenessprobe v2.19.0, csi-node-driver-registrar v2.17.0) to address known CVEs ([#16333](https://github.com/kubermatic/kubermatic/pull/16333))

### Updates

- Update machine-controller to [v1.64.5](https://github.com/kubermatic/machine-controller/releases/tag/v1.64.5) ([#16349](https://github.com/kubermatic/kubermatic/pull/16349))
- Update machine-controller to [v1.64.4](https://github.com/kubermatic/machine-controller/releases/tag/v1.64.4) ([#16278](https://github.com/kubermatic/kubermatic/pull/16278))
- Update the utility container image to 2.10.0 across all charts and controllers ([#16341](https://github.com/kubermatic/kubermatic/pull/16341))

### Dashboard and API

#### Bugfixes

- Hide cluster backup options in Community Edition, where the feature is not supported ([#8255](https://github.com/kubermatic/dashboard/pull/8255))

## v2.29.10

**GitHub release: [v2.29.10](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.10)**

### Bugfixes

- Fix a bug where multiple GroupProjectBindings with the same group and project could be created. The admission webhook now rejects duplicate bindings at creation time and prevents  an existing binding from being updated into a conflicting group/project pair ([#16162](https://github.com/kubermatic/kubermatic/pull/16162))
- Fix nodeport-proxy-envoy Prometheus annotations to include the standard `prometheus.io/path` metrics path annotation ([#16092](https://github.com/kubermatic/kubermatic/pull/16092))
- Fix the kubevirt-network-controller emitting spurious "invalid NetworkPolicy" warning events and potentially panicking when reconciling cluster-isolation NetworkPolicies in default-deny mode before the cluster's apiserver address or DNS configuration were available ([#16074](https://github.com/kubermatic/kubermatic/pull/16074))
- Fix UserProjectBindings being deleted before their User logs in for the first time ([#16131](https://github.com/kubermatic/kubermatic/pull/16131))
- Fix KubeLB option precedence so enforced datacenters always show the option regardless of the enabled flag ([#8174](https://github.com/kubermatic/dashboard/pull/8174))

### Updates

- Add support for k8s patch release v1.34.10 ([#16167](https://github.com/kubermatic/kubermatic/pull/16167))
- Update machine-controller to v1.64.3 ([#16176](https://github.com/kubermatic/kubermatic/pull/16176))
- Update MLA Gateway nginx image to v1.31.2-alpine ([#16084](https://github.com/kubermatic/kubermatic/pull/16084))

## v2.29.9

**GitHub release: [v2.29.9](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.9)**

### Supported Kubernetes Versions

- Add support for k8s patch releases 1.34.9/1.33.13 ([#15994](https://github.com/kubermatic/kubermatic/pull/15994))

### Bugfixes

- Fix a kkp-master-operator issue where the /nvidia-gpu-operator ApplicationDefinition would fail with a context deadline exceeded error during KKP upgrades ([#15960](https://github.com/kubermatic/kubermatic/pull/15960))
- Fix seed Prometheus scraping envoy-agent directly via worker private IPs for tunneling user clusters ([#16024](https://github.com/kubermatic/kubermatic/pull/16024))
- KKP now configures Cilium to exclude the reserved (KKP) NodeLocalDNS address from local address detection when NodeLocalDNS is enabled. This fixes DNS access to NodeLocalDNS for Cilium clusters with restrictive egress NetworkPolicies, for example Web Terminal sessions with internet access disabled. Existing clusters require a restart of the Cilium DaemonSet for the new startup configuration to take effect if needed. Admins can either restart it manually or set Cilium's `rollOutCiliumPods=true` Helm value, this will roll the agents automatically on configmap changes ([#15996](https://github.com/kubermatic/kubermatic/pull/15996))
- Fix the user cluster event count and last occurrence date ([#8102](https://github.com/kubermatic/dashboard/pull/8102))
- Fix the web terminal failing with a TLS "unknown authority" error ([#8135](https://github.com/kubermatic/dashboard/pull/8135))
- Vim is now pre-installed in the web-terminal image ([#8134](https://github.com/kubermatic/dashboard/pull/8134))

### Updates

- Update the default Cilium CNI version to 1.18.10 and added Cilium 1.17.16 and 1.18.10 as supported CNI versions ([#15969](https://github.com/kubermatic/kubermatic/pull/15969))

### Cleanup

- The dashboard now reports its real version and edition at startup instead of always logging "Development" ([#8131](https://github.com/kubermatic/dashboard/pull/8131))

## v2.29.8

**GitHub release: [v2.29.8](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.8)**

### Bugfixes

- Fix recovery for Helm-based ApplicationInstallations whose Helm release is stuck in a pending state or whose retry state no longer matches the deployed Helm release ([#15915](https://github.com/kubermatic/kubermatic/pull/15915))
- SSH keys from machine deployment providerSpec are no longer removed from worker nodes by the user-ssh-key-agent ([#15863](https://github.com/kubermatic/kubermatic/pull/15863))
- Cluster/machine metrics endpoints return an empty result for unavailable BYO CNI user clusters to avoid triggering KubermaticAPITooManyErrors alerts ([#8060](https://github.com/kubermatic/Dashboard/pull/8060))
- Fix background-repeat for multi-line 'menu-item' icons on low zoom ([#8054](https://github.com/kubermatic/Dashboard/pull/8054))
- Fix VSphere provider ignoring project-level allowed operating system restrictions during cluster creation ([#8010](https://github.com/kubermatic/Dashboard/pull/8010))
- Fix the Azure availability zone selector data population within the MachineDeployment edit dialog ([#8028](https://github.com/kubermatic/Dashboard/pull/8028))
- Fix the default OS image selection to correctly use the enabled OS when Ubuntu is disabled globally or per project ([#7927](https://github.com/kubermatic/Dashboard/pull/7927))
- Fix project creation dialog not applying admin-configured allowed operating systems to new projects ([#7956](https://github.com/kubermatic/Dashboard/pull/7956))

### Cleanups

- The `Project.spec.defaultTenantSpec` field is now schemaless and preserves unknown fields. Existing values are forward-compatible. Refer to the KubeLB `TenantSpec` reference (https://docs.kubermatic.com/kubelb/latest/references/ee/#tenantspec) for details ([#15855](https://github.com/kubermatic/kubermatic/pull/15855))


### Updates

- Update vSphere CSI driver to v3.6.0 to pick up upstream session and ListView handling improvements that address vSphere volume attach failures after vCenter session expiry ([#15766](https://github.com/kubermatic/kubermatic/pull/15766))
- Add support of k8s patch releases v1.34.8/v1.33.12 ([#15871](https://github.com/kubermatic/kubermatic/pull/15871))
- Update kubeone package to v1.12.3 ([#8047](https://github.com/kubermatic/Dashboard/pull/8047))
- Update Operating System Manager to v1.8.1 ([#15921](https://github.com/kubermatic/kubermatic/pull/15921))
- Update Machine Controller to v1.64.2 ([#15928](https://github.com/kubermatic/kubermatic/pull/15928))

## v2.29.7

**GitHub release: [v2.29.7](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.7)**

### Supported Kubernetes Versions

- Add support for k8s patch releases v1.34.7/v1.33.11 ([#15749](https://github.com/kubermatic/kubermatic/pull/15749))

### New Features

- Add cluster-level resource configuration for Kyverno. Users can now configure resource requests and limits for the Kyverno admission, background, cleanup, and reports controllers ([#15770](https://github.com/kubermatic/kubermatic/pull/15770))

### Bugfixes

- Kubermatic-operator now reconciles Gateway API resources before Deployments, preventing missing ConfigMaps from blocking Gateway creation ([#15712](https://github.com/kubermatic/kubermatic/pull/15712))

### Updates

- Update gpu-operator application to v26.3.0 ([#15760](https://github.com/kubermatic/kubermatic/pull/15760))

## v2.29.6

**GitHub release: [v2.29.6](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.6)**

### Supported Kubernetes Versions

- Add support for k8s patch releases v1.34.6/v1.33.10 ([#15680](https://github.com/kubermatic/kubermatic/pull/15680))

### API Changes

- Add `spec.ingress.gateway.infrastructureAnnotations` to `KubermaticConfiguration` to configure `Gateway.spec.infrastructure.annotations` on the operator managed Gateway ([#15725](https://github.com/kubermatic/kubermatic/pull/15725))

### New Features

- Add new alerts providing insights into health of cortex used by user-cluster MLA ([#15630](https://github.com/kubermatic/kubermatic/pull/15630))
- Dex HTTPRoute path and pathType are now configurable via `httpRoute.path` and `httpRoute.pathType` values, allowing users to deploy Dex on a separate subdomain with root path instead of being limited to path-based routing ([#15627](https://github.com/kubermatic/kubermatic/pull/15627))
- Envoy-gateway-controller: The envoyProxy image configuration now supports separate repository and tag fields for easier image mirroring. The legacy single-string format continues to work for backward compatibility ([#15595](https://github.com/kubermatic/kubermatic/pull/15595))
- Seed Grafana now has 12 new grafana dashboards under MLA Stack folder ([#15603](https://github.com/kubermatic/kubermatic/pull/15603))

### Bugfixes

- Add missing condition to skip MLA Secrets deployment ([#15659](https://github.com/kubermatic/kubermatic/pull/15659))
- Fix Gateway API listener churn where kubermatic-operator would cyclically remove and re-add dynamic listeners during reconciliation. Dynamic listeners added by httproute-gateway-sync controller are now preserved ([#15677](https://github.com/kubermatic/kubermatic/pull/15677))
- Fix ineffective anti-affinity for the seed nodeport-proxy-envoy Deployment by aligning its anti-affinity selector with the pod labels actually used by the Deployment ([#15601](https://github.com/kubermatic/kubermatic/pull/15601))
- Gateway and HTTPRoute resources are now properly owned by KubermaticConfiguration and will be garbage collected on deletion. User-added labels and annotations on these resources are no longer overwritten during reconciliation ([#15688](https://github.com/kubermatic/kubermatic/pull/15688))
- The label key used for network policies for kubevirt virtual machines changed from `cluster.x-k8s.io/cluster-name` to `kubermatic.k8c.io/cluster-id` ([#15606](https://github.com/kubermatic/kubermatic/pull/15606))
- Fixed Kubeconfig download with non nginx ingresses ([#7800](https://github.com/kubermatic/dashboard/pull/7800))
- Fix missing OIDC group scope for kubelogin kubeconfig to fix group mapping for KKP user clusters ([#7990](https://github.com/kubermatic/dashboard/pull/7990))
- Respect datacenter selectors for default/enforced apps.Prevent duplicate app additions when switching datacenters.Fix loading enforced apps in the edit/customize cluster template ([#7936](https://github.com/kubermatic/dashboard/pull/7936))

## v2.29.5

**GitHub release: [v2.29.5](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.5)**

### Supported Kubernetes Versions

- Add support for k8s patch release v1.34.5/v1.33.9/v1.32.13 ([#15546](https://github.com/kubermatic/kubermatic/pull/15546))

### New Features

- Add HTTPRoute-Gateway sync controller to enable automatic certificate provisioning via cert-manager for KKP components ([#15522](https://github.com/kubermatic/kubermatic/pull/15522))

### Bugfixes

- Add missing envoy-gateway-controller chart in release artifacts ([#15491](https://github.com/kubermatic/kubermatic/pull/15491))
- Fix alertmanager service port name reference after upstream chart migration ([#15512](https://github.com/kubermatic/kubermatic/pull/15512))
- Set `hostname` on Gateway while using cert-manager ([#15496](https://github.com/kubermatic/kubermatic/pull/15496))
- EE: Upgraded Kyverno to v1.15.3 to address CVE-2026-22039 and regenerated user-cluster Kyverno CRDs. ([#15540](https://github.com/kubermatic/kubermatic/pull/15540))

### Cleanup

- Update nodeport-proxy Envoy to v1.35.8 ([#15521](https://github.com/kubermatic/kubermatic/pull/15521))

## v2.29.4

**GitHub release: [v2.29.4](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.4)**

### Supported Kubernetes Versions

- Add support of new Kubernetes patch releases v1.34.4/v1.33.8/v1.32.12 ([#15472](https://github.com/kubermatic/kubermatic/pull/15472))

### New Features

- Add Gateway API support to the IAP chart, allowing IAP deployments to use HTTPRoute resources instead of Ingress when migrating to Gateway API ([#15365](https://github.com/kubermatic/kubermatic/pull/15365))
- Kubermatic now supports Gateway API for external traffic routing as an alternative to NGINX Ingress. It can be enabled via the `--enable-gateway-api` operator flag (set via `migrateGatewayAPI: true` in Helm values and `--migrate-gateway-api` in `kubermatic-installer`) ([#15402](https://github.com/kubermatic/kubermatic/pull/15402))
- The installer now uses a consistent scheme setup for both `deploy` and `local kind` commands ([#15288](https://github.com/kubermatic/kubermatic/pull/15288))

### Bugfixes

- Add optional Seed setting `spec.nodeportProxy.envoy.replicas` to configure the `nodeport-proxy-envoy` replica count. If unset, existing default behavior remains (`3` replicas) ([#15464](https://github.com/kubermatic/kubermatic/pull/15464))

### Updates

- Update nginx-ingress-controller version to 1.14.3 ([#15364](https://github.com/kubermatic/kubermatic/pull/15364))

## v2.29.3

**GitHub release: [v2.29.3](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.3)**

### New Features

- Add status conditions for policy binding resources ([#15209](https://github.com/kubermatic/kubermatic/pull/15209))

### Bugfixes

- Fix issue where OIDC kubeconfig downloads would fail with RBAC "Forbidden" errors when the identity provider returns uppercase email addresses ([#7740](https://github.com/kubermatic/dashboard/pull/7740))

### Updates

- Update Go version to 1.25.6 ([#15332](https://github.com/kubermatic/kubermatic/pull/15332), [#7782](https://github.com/kubermatic/dashboard/pull/7782))

## v2.29.2

**GitHub release: [v2.29.2](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.2)**

### Breaking Changes

- Fix cluster-autoscaler RBAC permissions.cluster-autoscaler application needs to be re-installed to force recreating ApplicationInstallation resource, in order to get the new updated default values.yaml ([#15152](https://github.com/kubermatic/kubermatic/pull/15152))
- Update oauth2-proxy to appversion v7.13.0. If your configuration relies on matching query parameters in `skip_auth_routes` patterns, you must update your regex patterns to match paths only. Review all `skip_auth_routes` entries for potential impact. For detailed information, migration guidance, and security implications, see the upstream [security advisory](https://github.com/oauth2-proxy/oauth2-proxy/security/advisories/GHSA-7rh7-c77v-6434) ([#15174](https://github.com/kubermatic/kubermatic/pull/15174))

### New Features

- Add new env vars for KubeVirt provider in machine controller ([#15253](https://github.com/kubermatic/kubermatic/pull/15253))
- Set Tolerations overrides for control plane components ([#15252](https://github.com/kubermatic/kubermatic/pull/15252))
- Users can now configure additional arguments to oauth2-proxy pods. (useful for seed and user-mla) ([#15241](https://github.com/kubermatic/kubermatic/pull/15241))

### Bugfixes

- Cortex upgrade to 1.16.1 fixing issue of cortex-ingester taking up a lot of storage space ([#15242](https://github.com/kubermatic/kubermatic/pull/15242))
- Delete orphaned UserProjectBinding resources on User or Project deletion ([#15181](https://github.com/kubermatic/kubermatic/pull/15181))
- Velero backup hook annotations have been corrected to use proper JSON format and ASCII quotes, fixing backup failures caused by invalid exec commands ([#15217](https://github.com/kubermatic/kubermatic/pull/15217))
- Fix Operating System Manager args, for flags like containerd-registry-mirrors ([#15154](https://github.com/kubermatic/kubermatic/pull/15154))
- Add omitempty to component settings fields to allow partial configuration ([#15182](https://github.com/kubermatic/kubermatic/pull/15182))
- Fix encryption at rest feature failing in environments with separate master and seed clusters ([#7718](https://github.com/kubermatic/dashboard/pull/7718))
### Updates

- Update machine-controller to [v1.64.1](https://github.com/kubermatic/machine-controller/releases/tag/v1.64.1) ([#15267](https://github.com/kubermatic/kubermatic/pull/15267))
- Add support of the latest k8s patch releases v1.34.3/v1.33.7 ([#15239](https://github.com/kubermatic/kubermatic/pull/15239))

## v2.29.1

**GitHub release: [v2.29.1](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.1)**

### Supported Kubernetes Versions

- Add support for k8s patch releases v1.34.2/v1.33.6/v1.32.10/v1.31.14 ([#15170](https://github.com/kubermatic/kubermatic/pull/15170))

### New Features

- The image for KubeLB CCM can be overridden using `.spec.userCluster.kubelb` in the KubermaticConfiguration ([#15159](https://github.com/kubermatic/kubermatic/pull/15159))
- Update to KubeLB [v1.2.1](https://docs.kubermatic.com/kubelb/v1.2/release-notes/#v121) ([#15165](https://github.com/kubermatic/kubermatic/pull/15165))

### Bugfixes

- Fix azurefile-csi with kubernetes 1.31 and 1.32 ([#15162](https://github.com/kubermatic/kubermatic/pull/15162))
- Fix policy template selector targeting with empty target selectors ([#15145](https://github.com/kubermatic/kubermatic/pull/15145))
- A regression bug was fixed which introduced errors when a user tried to login with a user email containing uppercase letters and the one with only lowercase was already stored ([#7671](https://github.com/kubermatic/dashboard/pull/7671))
- Fix a bug where the user cluster logging/monitoring checkboxes were shown even though user cluster MLA was disabled in the seed settings ([#7681](https://github.com/kubermatic/dashboard/pull/7681))

### Updates

- Update azuredisk-csi-driver to 1.32.11 for 1.32 kubernetes version and to 1.31.12 for 1.31 kubernetes version ([#15147](https://github.com/kubermatic/kubermatic/pull/15147))

## v2.29.0

**GitHub release: [v2.29.0](https://github.com/kubermatic/kubermatic/releases/tag/v2.29.0)**

### Breaking Changes

- Bump cert-manager to v1.17.4 ([#14853](https://github.com/kubermatic/kubermatic/pull/14853))
	-  Cert-manager now hashes large RSA keys (3072 & 4096bit) with SHA-384 or SHA-512 respectively. If you are using these key sizes in your certificates, make sure your environment can handle the aforementioned hashing algorithms
	- Log messages that were not structured have now been replaced with structured logs. If you were matching on specific log strings, this could break your setup.

- Update default Cilium version to 1.18.2 ([#15095](https://github.com/kubermatic/kubermatic/pull/15095))
	- Cilium 1.18 will fail to start on Ubuntu 22.04 nodes using kernel 5.15.0-47-generic due to missing BPF verifier fixes. 
Upgrading to a newer kernel (either enabling "Upgrade system on first boot" from KKP UI, or using a newer kernel like 5.15.0-160), or using Ubuntu 24.04 will resolve the issue.

### Supported Kubernetes Versions

- Add support for Kubernetes version 1.34 ([#14940](https://github.com/kubermatic/kubermatic/pull/14940))
- Remove support for Kubernetes version 1.30 ([#14828](https://github.com/kubermatic/kubermatic/pull/14828))
- Add support for k8s patch releases 1.33.5/1.33.4/1.33.3/1.33.2/1.32.9/1.32.8/1.32.7/1.32.6/1.31.13/1.31.12/1.31.11/1.31.10 ([#14998](https://github.com/kubermatic/kubermatic/pull/14998), [#14910](https://github.com/kubermatic/kubermatic/pull/14910), [#14830](https://github.com/kubermatic/kubermatic/pull/14830), [#14783](https://github.com/kubermatic/kubermatic/pull/14783))

#### Supported Versions

- 1.34.1
- 1.33.5
- 1.33.3
- 1.33.2
- 1.32.9
- 1.32.7
- 1.32.6
- 1.31.13
- 1.31.11
- 1.31.10 

### Cloud Providers

#### KubeVirt

- A bug was fixed where evicted KubeVirt VMs configured with evictionStrategy `LiveMigrate` were treated like VMs with `External` evictionStrategy by deleting the related machine object ([#14736](https://github.com/kubermatic/kubermatic/pull/14736))
- A bug regarding network policy cleanup in KubeVirt infra clusters when the removal of the finalizer failed after deleting the network policy was fixed ([#14802](https://github.com/kubermatic/kubermatic/pull/14802))
- Support KubeVirt vCPUs validation in the resource quota controller ([#14728](https://github.com/kubermatic/kubermatic/pull/14728))

#### OpenStack 

- Add Load Balancer Class support for OpenStack cloud provider on cluster level ([#15046](https://github.com/kubermatic/kubermatic/pull/15046))
- Support IPv4 and IPv6 custom subnet for Openstack provider ([#15080](https://github.com/kubermatic/kubermatic/pull/15080))
- Add the ability to skip router reconciliation in the OpenStack provider ([#14771](https://github.com/kubermatic/kubermatic/pull/14771))
- Fix adding router-link OpenStack finalizer in the wrong place ([#15086](https://github.com/kubermatic/kubermatic/pull/15086))

#### GCP
- Fix Load Balancer assignment in Kubernetes 1.33 and 1.34 GCP clusters.([#15123](https://github.com/kubermatic/kubermatic/pull/15123))

### New Features
- Improve `PolicyBinding` resources cleanup([#15110](https://github.com/kubermatic/kubermatic/pull/15110))
- The newly introduced external application catalog manager was added to `kubermatic-installer mirror-images` command to be respected in offline environments and fetching catalog apps from an OCI image when the external manager is enabled was introduced for that purpose. ([#14995](https://github.com/kubermatic/kubermatic/pull/14995))
- Add [Kueue](https://github.com/kubernetes-sigs/kueue) to the default applications catalog ([#15004](https://github.com/kubermatic/kubermatic/pull/15004))
- Non root device usage on worker nodes can now be enabled for containerd runtime by setting seed datacenter value `spec.datacenter.node.enableNonRootDeviceOwnership` to `true` ([#14891](https://github.com/kubermatic/kubermatic/pull/14891))
- The KubeLB tenant spec can now be defaulted at project level under `.spec.defaultTenantSpec` for KKP user cluster. For further details regarding this configuration, please take a look at [KubeLB tenant docs](https://docs.kubermatic.com/kubelb/v1.1/references/ee/#tenantspec) ([#14819](https://github.com/kubermatic/kubermatic/pull/14819))
- Add the ability to configure `kube-state-metrics` in the KKP user clusters ([#14829](https://github.com/kubermatic/kubermatic/pull/14829))
- Promtail is replaced by Grafana Alloy as the log shipper in the KKP seed clusters ([#14767](https://github.com/kubermatic/kubermatic/pull/14767))
- Add an option to restrict project modification to the admins ([#14843](https://github.com/kubermatic/kubermatic/pull/14843))
- Overwrite system application images when `overwriteRegistry` is defined ([#14773](https://github.com/kubermatic/kubermatic/pull/14773))
- KubeLB: KKP defaulting will now enable KubeLB for a cluster if it's enforced at the datacenter level ([#14732](https://github.com/kubermatic/kubermatic/pull/14732))
- Allow setting registry settings of container-runtime deployed user cluster through Cluster CR ([#14745](https://github.com/kubermatic/kubermatic/pull/14745))
- Enable DynamicResourceAllocation (DRA) for user clusters ([#14872](https://github.com/kubermatic/kubermatic/pull/14872))
- You can now use annotations and labels on user clusters to enable templating during application installations. This allows for dynamic configuration using expressions like {{- if eq (index .Cluster.Annotations "env") "dev" }}custom1{{ else }}custom2{{ end }}. This feature is useful for more flexible multi-environment setups, for example ([#14877](https://github.com/kubermatic/kubermatic/pull/14877))

### Bugfixes

- Fix invalid `PolicyTemplate` resources that set both `spec.enforced` and `spec.namespacedPolicy` ([#15110](https://github.com/kubermatic/kubermatic/pull/15110))
- Fix the default policy catalog `--deploy-default-policy-template-catalog` flag timing out in the kubermatic-installer ([#15099](https://github.com/kubermatic/kubermatic/pull/15099))
- [User Cluster MLA] Minor upgrade of Cortex to fix repeating errors in the logs ([#14944](https://github.com/kubermatic/kubermatic/pull/14944))
- The daemonset "node-local-dns" in the KKP user clusters now correctly defines port 9253 as the metrics port ([#14926](https://github.com/kubermatic/kubermatic/pull/14926))
- A caching functionality for used http.Transports when initializing MinIO clients in the seed-controller-manager is added to avoid TCP connection leaks ([#14927](https://github.com/kubermatic/kubermatic/pull/14927), [#14848](https://github.com/kubermatic/kubermatic/pull/14848))
- Fix issue with CBSL credentials and status not syncing to seed clusters ([#14703](https://github.com/kubermatic/kubermatic/pull/14703))
- Add RBAC rules for Velero Backup resources to allow get, list, and watch operations ([#14822](https://github.com/kubermatic/kubermatic/pull/14822))
- Fix log spam on deleted ResourceQuota objects ([#14714](https://github.com/kubermatic/kubermatic/pull/14714))
- Fix a regression bug regarding node-exporter pod labeling which didn't exclude node-exporter pods from pod discovery ([#14740](https://github.com/kubermatic/kubermatic/pull/14740))
- Add Velero post-backup hook to clean up /backup/* files after Prometheus backup completion to prevent disk space accumulation on the node where Prometheus is running ([#14708](https://github.com/kubermatic/kubermatic/pull/14708))
- A bug which lead to missing kube state metrics scraping was fixed ([#14759](https://github.com/kubermatic/kubermatic/pull/14759))
- Add the ETCDCTL_ENDPOINTS environment variable with name-based endpoints in all etcd pods. This enables successful execution of the `etcdctl endpoint health` command without the need for the `--cluster` flag which pulls IP based endpoints from the etcd ring ([#14724](https://github.com/kubermatic/kubermatic/pull/14724))
- Mirror the WebTerminal image ([#15108](https://github.com/kubermatic/kubermatic/pull/15108))

### Updates
- Update OpenStack CSI version to 1.34.0 ([#15115](https://github.com/kubermatic/kubermatic/pull/15115))
- Bump KubeVirt CSI Driver Operator to v0.4.5 ([#15096](https://github.com/kubermatic/kubermatic/pull/15096))
- Add Cilium 1.17.7 and 1.18.2 as supported CNI version, deprecate cilium version 1.14.16 as it's impacted by CVEs ([#15095](https://github.com/kubermatic/kubermatic/pull/15095),  [#15065](https://github.com/kubermatic/kubermatic/pull/15065), [#15048](https://github.com/kubermatic/kubermatic/pull/15048))
- Update default Canal version to v3.30.3 and deprecate v3.27 ([#15078](https://github.com/kubermatic/kubermatic/pull/15078))
- Update machine-controller to [v1.64.0](https://github.com/kubermatic/machine-controller/releases/tag/v1.64.0) ([#15131](https://github.com/kubermatic/kubermatic/pull/15131))
- Update operating-system-manager to [v1.8.0](https://github.com/kubermatic/operating-system-manager/releases/tag/v1.8.0) ([#15130](https://github.com/kubermatic/kubermatic/pull/15130))
- Update nginx-ingress-controller version to 1.13.2 ([#15036](https://github.com/kubermatic/kubermatic/pull/15036))
- Update Dex chart to appversion 2.44.0 ([#15041](https://github.com/kubermatic/kubermatic/pull/15041))
- KubeLB CCM has been upgraded to v1.2.0 ([#14961](https://github.com/kubermatic/kubermatic/pull/14961))
- Update Prometheus federation configuration to include machine deployment metrics from user clusters in the seed MLA Prometheus ([#14817](https://github.com/kubermatic/kubermatic/pull/14817))
- Update helm to v3.17.4 ([#14831](https://github.com/kubermatic/kubermatic/pull/14831))
- Update the user cluster and metering Prometheus instances in the KKP Seed cluster to scrape `kubelet_volume_stats_capacity_bytes` and `kubelet_volume_stats_used_bytes` metrics from the KKP user clusters ([#14769](https://github.com/kubermatic/kubermatic/pull/14769))
- Update `kubermatic-installer local kind` Dex static client configurations ([#14735](https://github.com/kubermatic/kubermatic/pull/14735))
- Update Go version to 1.25.1 ([#14940](https://github.com/kubermatic/kubermatic/pull/14940))
- Replace Bitnami charts and images with kubermatic-mirror charts and images to address issues identified in bitnami/containers#83267 ([#14873](https://github.com/kubermatic/kubermatic/pull/14873))

### Cleanups

- Gateway API CRDs installation and management have been delegated to KubeLB, that natively manages these CRDs using "-install-gateway-api-crds" and "-gateway-api-crds-channel" flags ([#14919](https://github.com/kubermatic/kubermatic/pull/14919))
- Remove support for Equinix Metal (Packet) provider ([#14827](https://github.com/kubermatic/kubermatic/pull/14827))
- By default the oauth2-proxy disables Dex's approval screen now. To return to the old behaviour, set `approval_prompt = "force"` for each IAP deployment in your Helm values.yaml ([#14751](https://github.com/kubermatic/kubermatic/pull/14751))
- Early deprecation of unsupported Falco versions 0.35.1 and 0.37.0 from the default application catalog, since they are not compatible with modern Linux Kernel versions present in machine templates ([#14861](https://github.com/kubermatic/kubermatic/pull/14861))
- The deprecated field `defaultComponentSettings` in the Seed Resource has been removed ([#15102](https://github.com/kubermatic/kubermatic/pull/15102))

### Dashboard and API

#### Cloud Providers

##### GCP

- Fix disk types and machine types values are not loaded in cluster template for Google Cloud Provider ([#7639](https://github.com/kubermatic/dashboard/pull/7639))

##### OpenStack

- Add OpenStack LoadBalancer Class configuration support at the Cluster level ([#7646](https://github.com/kubermatic/dashboard/pull/7646))
- Add a new option to enable the config drive on the OpenStack provider for machine deployments, along with a datacenter level option to enforce it for all machine deployments ([#7516](https://github.com/kubermatic/dashboard/pull/7516))
- Add new option in the user-cluster to skip router reconciliation option for OpenStack provider ([#7483](https://github.com/kubermatic/dashboard/pull/7483))
- Fix network selection to display network ID when name is missing in OpenStack ([#7513](https://github.com/kubermatic/dashboard/pull/7513))

##### KubeVirt

- Skip setting custom CPUs field in machine deployment for KubeVirt user clusters ([#7493](https://github.com/kubermatic/dashboard/pull/7493))

#### New Features

- Add strict validation for cluster encryption keys requiring proper 32-byte base64 format ([#7653](https://github.com/kubermatic/dashboard/pull/7653))
- Add the overwrite-registry flag in the api server ([#7651](https://github.com/kubermatic/dashboard/pull/7651))
- Add support to toggle Encryption at Rest for Edit Cluster dialog ([#7599](https://github.com/kubermatic/dashboard/pull/7599))
- Enables Encryption at rest feature for secrets ([#7525](https://github.com/kubermatic/dashboard/pull/7525))
- Display node labels in the nodes list table ([#7588](https://github.com/kubermatic/dashboard/pull/7588))
- Add dialog to choose authentication type (KKP API or OIDC-kubelogin) when downloading or sharing kubeconfig via OIDC ([#7522](https://github.com/kubermatic/dashboard/pull/7522))
- Use cabundle as key for caching http.Transport ([#7591](https://github.com/kubermatic/dashboard/pull/7591))
- Make NVIDIA GPU Operator labels accessible through Dashboard API ([#7520](https://github.com/kubermatic/dashboard/pull/7520))
- Web-terminal: k9s, krew, and krew plugins ns, ctx, and oidc-login are available to use in the web-terminal image ([#7509](https://github.com/kubermatic/dashboard/pull/7509))
- Add a new button in the initial node step of the user cluster wizard to configure the Cluster Autoscaler application ([#7500](https://github.com/kubermatic/dashboard/pull/7500))
- Add support to delete presets from the admin interface with detailed linkage information ([#7479](https://github.com/kubermatic/dashboard/pull/7479))
- Add an option to restrict project modification to admins ([#7504](https://github.com/kubermatic/dashboard/pull/7504))
- Move web-terminal cleanup job to seed to fix cleanup not working when the token is expired ([#7451](https://github.com/kubermatic/dashboard/pull/7451))

#### Bugfixes
- Kyverno policy bindings disappear when the template selector no longer matches the cluster. Enforcing Kyverno Policy disables the Namespaced option.
 ([#7654](https://github.com/kubermatic/dashboard/pull/7654))
- Fix the Kyverno Policybinding in a multi-seed setup ([#7631](https://github.com/kubermatic/dashboard/pull/7631))
- Fix encryption configuration handling during cluster editing ([#7620](https://github.com/kubermatic/dashboard/pull/7620))
- Fix cluster template editing when autoscaler application is not present ([#7619](https://github.com/kubermatic/dashboard/pull/7619))
- Fix a possible null pointer exception for `isGlobalViewer` ([#7610](https://github.com/kubermatic/dashboard/pull/7610))
- Disable min/max options if cluster autoscaler is not available ([#7559](https://github.com/kubermatic/dashboard/pull/7559))
- Fix web terminal token expiration by refreshing expired tokens automatically ([#7508](https://github.com/kubermatic/dashboard/pull/7508))
- Project viewers can now only view cluster templates. Create, update, and delete actions are restricted except deletion by the owner ([#7446](https://github.com/kubermatic/dashboard/pull/7446))
- Fix validation error when switching expose strategy from Tunneling to LoadBalancer by clearing tunnelingAgentIP automatically ([#7422](https://github.com/kubermatic/dashboard/pull/7422))
- Fix KubeLB checkbox state management and UI flickering issues in cluster creation wizard/edit cluster dialog ([#7458](https://github.com/kubermatic/dashboard/pull/7458))
- KubeLB: Fix a bug where enforcement on a datacenter was not enabling KubeLB for the user clusters in the dashboard ([#7453](https://github.com/kubermatic/dashboard/pull/7453))

#### Updates

- Update KKP SDK to include `subnetAllocationPool` and `subnetCIDR` ([#7626](https://github.com/kubermatic/dashboard/pull/7626))
- Update Go version to v1.25.1 ([#7554](https://github.com/kubermatic/dashboard/pull/7554))
- Update Node version to 22 ([#7539](https://github.com/kubermatic/dashboard/pull/7539))
- Update web-terminal image to v0.11.0 ([#7509](https://github.com/kubermatic/dashboard/pull/7509))

#### Cleanups

- Remove deprecated Azure Basic Load Balancer SKU option, defaulting to Standard SKU ([#7590](https://github.com/kubermatic/dashboard/pull/7590))
- Remove Equinix (Packet) provider support from cluster creation, KubeOne, and presets ([#7533](https://github.com/kubermatic/dashboard/pull/7533))

