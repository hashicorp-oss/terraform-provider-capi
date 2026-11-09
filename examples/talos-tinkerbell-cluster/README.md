# Talos on Tinkerbell, topology cluster

This example module does what `modules/cluster` in cluster-bootstrap does, but
with this provider's resources in place of `kubectl_manifest`. It manages a Talos
ClusterClass on Tinkerbell, the Cluster that instantiates it, one worker group
per Image Factory variant, UniFi-backed IPAM for node addresses, and the
Hardware inventory with BMCs.

The control planes run Talos native BGP, as cluster-bootstrap's config-patches
module renders it, so the cluster endpoint answers from the first control
plane CAPI brings up (see "The endpoint"). Cilium peers with Talos on its own
node instead of with the router. The module can install Cilium and deliver
its side of the peering, or leave both to whatever already owns them (see
"Cilium").

`capi_cluster.this` is the root: it names its management cluster
(`var.management`, a kubeconfig file and context), and every other resource
builds from it through `cluster = capi_cluster.this.ref`. In cluster-bootstrap
the management cluster is the cluster itself, stood up by `modules/bootstrap`
with its providers installed by `modules/core` (CAPI Operator), so
`management.providers` is left out and the module never touches providers.

```hcl
provider "capi" {}

provider "kubernetes" {
  config_path = "~/.kube/talos"
}

module "cluster" {
  source = "./examples/talos-tinkerbell-cluster"

  management          = { config_path = "~/.kube/talos", config_context = "admin@talos" }
  cluster_name        = "talos"
  namespace           = "tinkerbell"
  kubernetes_version  = "1.36.4"
  talos_version       = "v1.13.10"
  virtual_ip          = "10.1.40.100" # the endpoint and the BGP anycast VIP
  node_networks       = ["10.1.40.0/26"]
  tinkerbell_ip       = "10.1.1.111"
  gateway_ip          = "10.1.0.1"
  pod_cidr            = "10.42.0.0/16"
  service_cidr        = "10.43.0.0/16"
  node_ip_range       = { start = "10.1.40.30", end = "10.1.40.60" }
  image_factory       = { extensions = ["siderolabs/iscsi-tools"] }
  bgp                 = { service_lb_cidrs = ["10.1.1.64/26", "104.191.234.24/29"] }
  control_plane_nodes = local.control_plane_nodes
  worker_nodes        = local.worker_nodes
  worker_deployments  = local.worker_deployments
  unifi               = { api_url = "https://10.0.0.1" }
  unifi_api_key       = var.unifi_api_key
}
```

The node and deployment inputs have the same shape as the original's, so the
same locals can be passed. Attributes the module does not declare are dropped
by the type constraint (see Gaps).

The module renders the BGP documents itself. Pass `strategic_patches` without
them (cluster-bootstrap's `module.data_lookup.documents` includes them when its
`bgp.enabled` is set): when Talos merges two patches of the same document it
appends lists, so neighbours, addresses and the watcher's arguments would be
doubled.

On talos, Cilium and its BGP objects come from cluster-bootstrap's core module,
so `cilium` stays unset and `bgp.cilium_peering` off. A cluster that nothing
else sets up gets both from the module:

```hcl
  cilium = { version = "1.20.2" }
  bgp = {
    service_lb_cidrs    = ["10.1.1.64/26", "104.191.234.24/29"] # what the fabric re-originates
    load_balancer_cidrs = ["10.1.1.64/26"]                      # what Cilium hands to Services
    cilium_peering      = true
  }
```

## The endpoint

`virtual_ip` is both `Cluster.spec.controlPlaneEndpoint` and an anycast /32
that each control plane originates itself:

1. talos-vip-watcher binds the VIP to the `vip-api` dummy link while the local
   apiserver answers `/readyz`, and removes it when it stops.
2. The Talos `fabric` BGP instance advertises that link and the node's own
   link to the router (`bgp.upstream_address`, default `gateway_ip`, AS
   65000), as AS 65001.
3. The router ECMPs the endpoint across whichever control planes hold it.

None of this needs Kubernetes, Cilium or a LoadBalancer Service. The first
control plane CAPI images answers on the endpoint as soon as its apiserver is
ready, so CAPI's connection to the new cluster, and `capi_cluster`'s wait, go
through the VIP from the start. A Cilium-announced VIP is not reachable at
that point, because nothing runs yet to announce it. Talos puts the endpoint
in the apiserver certificate itself.

Plan fails, with a precondition on the control-plane template, when:

- the VIP lies inside `node_ip_range`, where IPAM could hand it to a node;
- the VIP lies inside `node_networks`, where etcd is pinned;
- the VIP lies inside one of `bgp.service_lb_cidrs`, where a Service could
  claim it and two speakers would advertise one /32;
- a control-plane address (any pool address, for an unpinned control plane)
  does not sort below the VIP. Talos takes the fabric's router-id from the
  lowest IPv4 across its advertised links; above the VIP, every control plane
  would share the VIP as its router-id.

The router needs a peer group that accepts AS 65001 from the control-plane
addresses. The original Cilium peering used the same AS, so a router set up
for that needs no change. With `bgp.enabled = false`, something else must
answer on `virtual_ip` before the first control plane can be reached.

## Cilium

Cilium peers with a `workload` BGP instance on its own node instead of with
the router. The instance is bound to a VRF and reached over a veth pair:

- Peering over the veth keeps two BGP speakers from contending for TCP/179.
- Cilium dials the VRF end (`fda1:b2c3:d4e5:1::1`) from its own end
  (`veth-workload`) as AS 4200000003, to the instance's AS 4200000002. The
  session runs over IPv6 and carries IPv4 prefixes.
- The workload instance keeps what it learns out of the host's routing table.
  The fabric re-originates the pod and service CIDRs and
  `bgp.service_lb_cidrs` from it.
- `CiliumBGPClusterConfig` selects the control planes, the only nodes with a
  Talos instance to peer with. Workers advertise nothing.

The module covers two pieces, each opt-in:

- **`cilium`** installs Cilium through a CAAPH `HelmChartProxy` in
  `capi_cluster.this`'s `manifests.management`, with
  Talos' requirements (kube-proxy replacement, KubePrism on
  `localhost:7445`, Talos-mounted cgroups, the agent's capabilities), a
  cluster-pool IPAM over `pod_cidr`, and the BGP control plane. `values`
  replaces those by top-level key. The proxy selects the cluster by name and
  is applied before the cluster objects: until a CNI runs no node is Ready,
  so a `capi_helm_chart_proxy` built from the cluster would wait behind the
  Cluster's `Available` wait and never get the chance to install. Your
  `strategic_patches` still have to turn kube-proxy off and remove the
  generated Flannel (KubeProxyConfig `enabled: false`, KubeFlannelCNIConfig
  `$patch: delete`), as cluster-bootstrap's config-patches module does.
- **`bgp.cilium_peering`** delivers Cilium's BGP objects as a
  `capi_cluster_resource_set`: CiliumBGPClusterConfig, CiliumBGPPeerConfig and
  CiliumBGPAdvertisement, plus, with `bgp.load_balancer_cidrs`, the
  CiliumLoadBalancerIPPool `ip-pool`. The pool must lie inside
  `bgp.service_lb_cidrs`, and `var.bgp` rejects one that does not, because
  the fabric re-originates only those prefixes. The pool may be narrower. On
  talos, the public /29 is re-originated but kept out of the general pool: the
  public Gateway's own /32 pool holds its address. A Service labelled
  `ip-pool=none` opts out of the general pool.

The Talos documents and the Cilium objects are the ones cluster-bootstrap
renders: `modules/data-lookup/modules/config-patches/bgp.tf` and the core base
chart's `templates/cilium.yaml`.

## Turning it on for a running cluster

A cluster created with `bgp.enabled` has nothing to cut over. For one whose
Cilium peers with the router directly, cluster-bootstrap's
`docs/PROJECTED_APPLY.md` records how the talos cutover went on 2026-11-05:

- **Talos first, then Cilium straight after.** The fabric connects from the
  same address and AS as Cilium's existing router session, and the router
  keeps only one of the two. On talos it took a fabric session and dropped
  Cilium's routes. The old VIP, the LoadBalancer addresses and the public
  Gateway went dark for one to two minutes, until Cilium moved onto the veth.
- **Moving Cilium withdraws its addresses for up to two minutes.** That lasts
  until the fabric sessions reconnect on their next retry. Pick a quiet
  moment.
- **The control planes take the documents together.** Here the documents
  arrive as a new control-plane template revision. With in-place updates on,
  CACPPT applies them to every control plane within seconds and with no
  canary. talos used `talosctl patch` one node at a time instead. To control
  the order, apply the documents by hand before the apply that lands them, as
  that file describes.
- **Keep the old endpoint valid while clients move.**
  - Add it to the apiserver certificate in `strategic_patches` (a
    KubeAPIServerConfig with `certExtraSANs`; Talos appends to the list).
  - Keep it served by its Cilium LoadBalancer Service, from a pool inside
    `bgp.service_lb_cidrs`.
  - Workers keep the endpoint their configuration was generated with until
    they are replaced. KubePrism keeps them working meanwhile.

## Where each object went

| cluster-bootstrap (`kubectl_manifest` unless noted) | Here |
| --- | --- |
| `TinkerbellClusterTemplate` | rendered by `capi_cluster.this` from `infrastructure` |
| `TalosControlPlaneTemplate`, hash-named in locals | rendered from `control_plane.spec` (`local.control_plane_spec`) |
| control-plane `TinkerbellMachineTemplate` | rendered from `control_plane.machine_spec` |
| worker `TinkerbellMachineTemplate` and `TalosConfigTemplate` per deployment | rendered from `class.workers[*]` (`local.worker_classes`) |
| `ClusterClass` with 5 variables and 5 patches | rendered by `capi_cluster.this` (`class`), no variables or patches |
| `Cluster` with `spec.topology` and inline `workers.machineDeployments` | `capi_cluster.this` and `capi_machine_deployment.worker[*]` |
| UniFi `Secret` | `kubernetes_secret_v1.unifi_credentials` |
| UniFi `Instance`, `IPPool` | `capi_cluster.this` `manifests.management` (`local.unifi_instance`, `local.ip_pool`) |
| `module.node`: `Hardware`, rufio `Machine`, BMC `Secret`, `kubernetes_labels.variant` | `capi_hardware.node[*]` |
| Control-plane BGP documents (data-lookup's config-patches, passed in `strategic_patches`) | `local.bgp_documents`, appended to the control-plane template only (bgp.tf) |
| Cilium `helm_release` (core module) | a `HelmChartProxy` in `capi_cluster.this` `manifests.management`, opt-in (`cilium`) |
| Cilium BGP objects and the `ip-pool` CiliumLoadBalancerIPPool (core base chart) | `capi_cluster_resource_set.cilium_bgp`, opt-in (`bgp.cilium_peering`, `bgp.load_balancer_cidrs`) |
| kube-apiserver LoadBalancer Service on the previous endpoint (core base chart) | not rendered: it serves an existing cluster's old endpoint during a move |

## What behaves differently

- **No class variables.** The original patches `talosVersion`, `imageFactory`,
  `strategicPatches`, `workerStrategicPatches` and `ipPool` into one shared
  template per kind. Here every template is already per class and
  hash-named, so the values are written into the templates directly. Changing
  one creates a new revision, moves the class's ref, and CAPI rolls the
  affected machines, as a changed variable did before. The configuration that
  reaches the machines is the same. `capi_cluster` cannot set
  `spec.topology.variables`, so a class that requires variables can't be used
  with it.
- **Revision names come from the provider.** Each revision is
  `<name>-<8 hex of the spec>`, computed at plan. Unreferenced old revisions
  are deleted beyond `revision_history`, and referenced ones never are. The
  `create_before_destroy` blocks and the hash locals are gone.
- **Node groups are their own resources.** Each topology worker entry is
  applied under its own field manager, so adding a group never re-applies the
  Cluster. `autoscaling` writes the autoscaler min/max annotations and leaves
  `replicas` out. When a rollout gets stuck, the wait reports each machine's
  failing conditions.
- **Waits.** The original applied with 1-minute timeouts and did not wait. Here
  `capi_cluster` waits up to 90 minutes for the Cluster's `Available` condition,
  and each group waits up to 60 minutes for `Available` and `MachinesUpToDate`.
- **Ordering.** Everything builds from `capi_cluster.this`, the Hardware
  included, as in the original. On destroy the Hardware goes first; CAPT
  must have released it, since `capi_hardware` refuses to delete Hardware a
  machine still owns unless `force` is set. A cluster created from nothing
  needs its control-plane boards before its first machine: put those in
  `capi_cluster`'s `inventory` (or `manifests.management`) instead.
- **Labels.** `capi_hardware` applies only the label keys it sets, under its
  own field manager. The owner labels CAPT stamps are left alone and a changed
  variant label is applied in place, so `kubernetes_labels.variant` is not
  needed.
- **`talos_version` is required and must be pinned.** This is checked on the
  variable instead of by a precondition on the Cluster. There is no `latest`
  default.

## Gaps

These are not covered by the provider yet:

- **Hardware fields.** `capi_hardware` does not render
  `metadata.instance.operating_system`, DHCP `arch`, the classless static
  route to the VIP, `iface_name`, `netboot.ipxe.binary`,
  `auto.enrollmentEnabled` or `userData`.
  - The staged workflow reads `.Hardware.Metadata.Instance.OperatingSystem`,
    so a node using it depends on the talos-image-resolver filling that block
    when the Hardware is claimed. The `talos2disk` workflow does not read it.
  - Nodes that need an `snp-*` iPXE build, such as the X550 boards, can't be
    described yet.
- **BMC options.** The rufio Machine always gets `insecureTLS = true` and
  either Redfish with basic auth or, on ports 16992/16993, Intel AMT. Custom
  `provider_options` (`rpc`, another `preferredOrder`) are not supported.
  Nothing waits for the Machine's `Contactable` condition. A BMC without
  credentials gets no rufio Machine.
- **Secrets.** The UniFi credentials Secret stays with the `kubernetes`
  provider: `manifests.management` is not sensitive.
- **`topology_objects` output.** `capi_cluster` does not export the class's
  rendered manifests, so the multi-document YAML used as input to
  `clusterctl alpha topology plan` is not produced.

## Moving a live cluster to this module

Import the live cluster instead of creating it:

```sh
KUBE_CONFIG_PATH=~/.kube/talos terraform import module.cluster.capi_cluster.this tinkerbell/talos@admin@talos
```

The import records the kubeconfig file as an absolute path, which is why
`cluster.tf` passes `pathexpand(var.management.config_path)`: the first plan
after the import must show no change. The import reads the live ClusterClass
and every template it references into
`class`, `control_plane` and `infrastructure`, and records each template's
live name, so the templates are adopted as they are. If re-rendering any of
them from the imported values would change its spec, the import fails and
names the template and the keys: adopting it would roll machines. Compare
those with this module's locals before planning.

- The class keeps cluster-bootstrap's 5 variables and 5 patches only if you
  set them on `class` and `variables`; this module bakes them into the specs.
- The Cluster's topology worker entries move from the `terraform` field
  manager to one manager per group.

Plan the move on a non-production cluster first.

## Tests

```sh
terraform init -backend=false
terraform test
```

`tests/cluster.tftest.hcl` is a port of the original's suite. It runs plan-only
against mocked providers and checks the derived values: variants, adoption,
replicas and autoscaling, template specs, pool pinning, and input validation.
It also checks the BGP documents (control planes only), the Cilium objects and
pool, the pool's containment in what the fabric re-originates, the Cilium
release and how its values merge, and each endpoint precondition.
