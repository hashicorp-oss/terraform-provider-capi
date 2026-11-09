# Talos on Tinkerbell, topology cluster

This example module does what `modules/cluster` in cluster-bootstrap does, but
with this provider's resources in place of `kubectl_manifest`. It manages a Talos
ClusterClass on Tinkerbell, the Cluster that instantiates it, one worker group
per Image Factory variant, UniFi-backed IPAM for node addresses, the install
Task every machine runs, and the Hardware inventory with BMCs. It renders the
objects as talos runs them today, so importing the live cluster plans no change
to any live value (see "Moving a live cluster to this module").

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
  operating_systems   = local.operating_systems # data-lookup's schematic and version per variant
  unifi               = { api_url = "https://10.0.0.1" }
  unifi_api_key       = var.unifi_api_key
}
```

The node, deployment and operating-system inputs have the same shape as the
original's, so the same locals can be passed. Interface attributes the module
does not render (`ipxe_binary`, ...) are accepted for that reason (see Gaps).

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

Plan fails, with a precondition on `capi_cluster.this`, when:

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
  arrive through the `strategicPatches` topology variable, which the topology
  controller patches into the TalosControlPlane. With in-place updates on,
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
| `TalosControlPlaneTemplate` | rendered from `control_plane.spec` (`local.control_plane_spec`) |
| control-plane `TinkerbellMachineTemplate` | rendered from `control_plane.machine_spec` |
| worker `TinkerbellMachineTemplate` and `TalosConfigTemplate` per deployment | rendered from `class.workers[*]` (`local.worker_classes`) |
| `ClusterClass` with 5 variables and 5 patches, deletion and health checks | rendered by `capi_cluster.this` from `class` (class.tf) |
| `Cluster` with `spec.topology` and inline `workers.machineDeployments` | `capi_cluster.this` (`variables`) and `capi_machine_deployment.worker[*]` |
| install `Task` (`templates/task-talos-install.yaml`) | `capi_cluster.this` `manifests.management` (`local.install_task`) |
| UniFi `Secret` | `kubernetes_secret_v1.unifi_credentials` |
| UniFi `Instance`, `IPPool` | `capi_cluster.this` `manifests.management` (`local.unifi_instance`, `local.ip_pool`) |
| `module.node`: v1alpha2 `Hardware` with its BMC connection | `capi_object.hardware[*]` |
| `module.node`: BMC `<node>-auth` `Secret` | `kubernetes_secret_v1.bmc_auth[*]` |
| `module.node`: the network seed (`networkInterfaces`, written once at create) | not rendered (see Gaps) |
| Control-plane BGP documents (data-lookup's config-patches, passed in `strategic_patches`) | `local.bgp_documents`, appended to the `strategicPatches` variable (bgp.tf) |
| Cilium `helm_release` (core module) | a `HelmChartProxy` in `capi_cluster.this` `manifests.management`, opt-in (`cilium`) |
| Cilium BGP objects and the `ip-pool` CiliumLoadBalancerIPPool (core base chart) | `capi_cluster_resource_set.cilium_bgp`, opt-in (`bgp.cilium_peering`, `bgp.load_balancer_cidrs`) |
| kube-apiserver LoadBalancer Service on the previous endpoint (core base chart) | not rendered: it serves an existing cluster's old endpoint during a move |

## What behaves differently

- **Templates are hash-named by the provider.** Each is
  `<cluster>[-<role>]-<8 hex of the spec>`, computed at plan, or the live name
  an import recorded while the spec is unchanged. A spec change is a new
  template and rolls the machines that use it; the replaced one is deleted
  once nothing references it. The Talos version, schematic, strategic patches
  and IP pool are class variables, as in the original, so changing them goes
  through the topology patches and renames no template.
- **Node groups are their own resources.** Each topology worker entry is
  applied under its own field manager, so adding a group never re-applies the
  Cluster. A group's schematic and patches are overrides of the
  `imageFactory` and `workerStrategicPatches` variables. `autoscaling` writes
  the autoscaler min/max annotations and leaves `replicas` out. When a rollout
  gets stuck, the wait reports each machine's failing conditions.
- **Waits.** The original applied with 1-minute timeouts and did not wait. Here
  `capi_cluster` waits up to 90 minutes for the Cluster's `Available` condition,
  and each group waits up to 60 minutes for `Available` and `MachinesUpToDate`.
- **Hardware is deleted before the cluster.** Everything builds from
  `capi_cluster.this`, so a destroy removes the Hardware first, and
  `capi_object` deletes it whether or not a machine still owns it. Scale the
  groups down and let CAPT release the boards first, or
  `terraform state rm module.cluster.capi_object.hardware` to keep them. A
  cluster created from nothing needs its control-plane boards before its first
  machine: put those in `capi_cluster`'s `inventory` (or
  `manifests.management`) instead.
- **Only the fields set here are compared.** `capi_object` applies the
  Hardware's labels, annotations and spec under its own field manager and
  reports drift on those keys only. CAPT's owner labels, the agent attributes,
  the interfaces and the user data stay the controllers'.
- **`spec.arch` is not rendered.** Tinkerbell's controller drops it on its
  next write (on talos it was gone 25 seconds after cluster-bootstrap set
  it), so it would plan a change on every run. The install Task reads the
  architecture from the `tinkerbell.org/talos-arch` annotation.
- **`talos_version` is required and must be pinned.** This is checked on the
  variable instead of by a precondition on the Cluster. There is no `latest`
  default.

## Gaps

These are not covered yet:

- **The Hardware network seed.** cluster-bootstrap writes `networkInterfaces`
  (DHCP, the iPXE binary, the interface name) once at create and leaves it to
  CAPT and Tinkerbell afterwards. This module does not render it, so a board
  new to this module needs it from whoever enrols it. `interfaces[*].ipxe_binary`
  is accepted but unused.
- **BMC readiness.** Nothing waits for the Hardware's `Contactable` condition.
- **Secrets.** The UniFi and BMC credentials Secrets stay with the
  `kubernetes` provider: `manifests.management` and `capi_object` are not
  sensitive.
- **`topology_objects` output.** `capi_cluster` does not export the class's
  rendered manifests, so the multi-document YAML used as input to
  `clusterctl alpha topology plan` is not produced.

## Pivot mode: standing the cluster up through Kairos

Set `bootstrap` and the module stands the cluster up itself instead of
managing it on the existing management cluster `management` names. A spare
node boots a Kairos live ISO from its BMC's virtual media, the node runs k3s
from RAM as the first management cluster, and CAPI pivots into the new
cluster. Then the node is powered off and becomes an ordinary node. With
`bootstrap` set, `import.tf` turns itself off.

```hcl
cilium = { version = "1.20.2" } # a new cluster needs its CNI before any node is Ready

bootstrap = {
  machine = "talos-b8-ae-ed-76-79-61" # boots the ISO; not the first control plane
  iso     = "http://files.lab.internal/kairos-bootstrap.iso"
  address = "10.1.40.50" # reserve it for the machine's MAC in DHCP
  ssh = {
    private_key_file    = "~/.ssh/kairos-bootstrap" # or private_key = <content>
    authorized_key_file = "~/.ssh/kairos-bootstrap.pub"
  }
  # boot = { method = "virtual_media", device = "cdrom", timeout = "15m", attempts = 3 }
}
```

The sequence:

1. **The node.** Its cloud-config (the `bootstrap_cloud_config` output) starts
   k3s with Traefik off. It writes Tinkerbell on host networking as a k3s
   auto-deploy `HelmChart`, from the chart and values talos runs. Once the
   network is up, the node takes `tinkerbell_ip` as a /32 on its
   default-route interface, and Tinkerbell binds every address.

   The install Task's `talos.config` URL, the iPXE script and smee's TFTP host
   all name `tinkerbell_ip`, so a machine reaches the same address before and
   after the pivot. Requests reach the host-network pod directly, with no load
   balancer in the way, so tootles sees each machine's own address, which is
   how it finds that machine's user data.
2. **Providers.** `clusterctl init` installs the releases talos runs: CAPI
   v1.14.4, CAPT v0.10.1, CABPT v0.10.3, CACPPT v0.11.1, UniFi IPAM v0.5.2 and
   CAAPH v0.6.4. The provider then waits for the node's Tinkerbell
   (`management.bootstrap.kairos.workloads`).
3. **One machine.** The management manifests go on next:
   - the IPAM instance and pool, the install Task and Cilium;
   - the first control plane's Hardware (`control_plane_nodes[0]`, matching
     the control-plane `hardwareAffinity`);
   - the cluster's own Tinkerbell, a CAAPH `HelmChartProxy`;
   - the UniFi and seed BMC credentials, as sensitive `manifests.secrets`.

   Then the cluster objects. The node's Tinkerbell knows only that one
   Hardware, so it installs only the first control plane. The other control
   planes wait.
4. **Handover.** Once that control plane is initialized, the Cluster is paused
   and in-flight workflows finish. The node's Tinkerbell is then scaled to
   zero, so nothing on the node answers DHCP any more. CAAPH brings up Cilium
   and the cluster's Tinkerbell, which takes `tinkerbell_ip` through Cilium's
   LB-IPAM, and the provider waits for both.

   The node keeps `tinkerbell_ip` until it is powered off. Nothing boots
   against that address in between: the Cluster is paused, and the other
   Hardware only exists once the create returns.
5. **Pivot.** `clusterctl init` on the cluster, `clusterctl move`, the
   management manifests applied again on the cluster.
6. **Teardown.** The node's media is ejected and the node powered off.

The create waits for `ControlPlaneInitialized` only. Every other Hardware,
the Kairos machine's among them, builds from `capi_cluster.this.ref` once the
create returns, so the cluster's own Tinkerbell provisions the remaining
control planes and the workers. A failed run keeps what exists
(`on_failure = "resume"`), and the next apply continues from
`status.phase`.

**Building the ISO.** The ISO must exist before the apply that boots it.
1. Render the cloud-config without touching anything:

   ```sh
   terraform apply -refresh-only            # records the output
   terraform output -raw bootstrap_cloud_config > kairos-cloud-config.yaml
   ```

2. Build the ISO with AuroraBoot from a `standard` (k3s) Kairos image, with
   `kairos.ram` on the live command line. The provider's
   `examples/resources/capi_cluster/kairos-cloud-config.yaml` has the
   command, and the GRUB fix for images whose default entry is the
   installer's.
3. Serve the ISO over HTTP for the BMC, and set `bootstrap.iso` to its URL.

**Applying.** The `kubernetes` provider is configured from the cluster's
kubeconfig, which exists only once the pivot has finished. Apply the cluster
first, then everything else:

```sh
terraform apply -target=capi_cluster.this
terraform apply
```

## Moving a live cluster to this module

Import the live objects instead of creating them. Import blocks live in the
root module; these are the ones talos was planned with (`local.nodes` is the
control-plane and worker node lists, `local.worker_deployments` the groups):

```hcl
locals {
  ctx = "@admin@talos" # the kubeconfig context each capi import connects through
}

import {
  to = module.cluster.capi_cluster.this
  id = "tinkerbell/talos${local.ctx}"
}

import {
  for_each = local.worker_deployments
  to       = module.cluster.capi_machine_deployment.worker[each.key]
  id       = "tinkerbell/talos/${replace(each.key, "_", "-")}${local.ctx}"
}

import {
  for_each = { for n in local.nodes : n.name => n }
  to       = module.cluster.capi_object.hardware[each.key]
  id       = "Hardware.tinkerbell.org:tinkerbell/${each.key}${local.ctx}"
}

import {
  for_each = { for n in local.nodes : n.name => n if try(n.bmc.auth, null) != null }
  to       = module.cluster.kubernetes_secret_v1.bmc_auth[each.key]
  id       = "tinkerbell/${each.key}-auth"
}

import {
  to = module.cluster.kubernetes_secret_v1.unifi_credentials
  id = "tinkerbell/unifi-credentials"
}
```

Plan with `KUBE_CONFIG_PATH` pointing at the kubeconfig file. The capi imports
record it as an absolute path, which is why `cluster.tf` passes
`pathexpand(var.management.config_path)`.

- **The cluster.** The import reads the live ClusterClass, its variables and
  patches, and every template it references into `class`, `control_plane`,
  `infrastructure` and `variables`, and records each template's live name. If
  re-rendering any template from the imported values would change its spec,
  the import fails and names the template and the keys: adopting it would roll
  machines.
- **Hardware.** `Hardware.tinkerbell.org` names the kind by group, since no
  CAPI provider serves it. The import binds the object without copying its
  spec into state: the user data holds the node's Talos secrets.
- **What the first plan shows.** On talos (2026-11-09): 21 to import, 21 to
  change, and none of the changes alters a live value. Import cannot know the
  configuration-only attributes (`manifests`, `timeouts`, the Hardware's
  `spec`, `labels` and `annotations`, the Secrets'
  `wait_for_service_account_token`). The `strategicPatches` variable gains its
  sensitive mark, and `status` is recomputed. Each manifest and Hardware was
  compared field by field with the live object.
- **Field managers.** cluster-bootstrap's managers (`terraform`,
  `terraform-hardware`, `Terraform`, ...) applied every object first. The
  first apply after the import takes the fields this module sets away from
  them and warns once with what it took, so a later removal (a worker group,
  a class variable) takes effect. Fields this module does not set, such as
  the Hardware's network seed and user data, stay theirs. Stop applying
  cluster-bootstrap's cluster module first: its next run would take its
  share back.

Plan the move on a non-production cluster first.

## Tests

```sh
terraform init -backend=false
terraform test
```

`tests/cluster.tftest.hcl` is a port of the original's suite. It runs plan-only
against mocked providers and checks the derived values: variants, adoption,
the Hardware and its BMC Secret, replicas and autoscaling, template specs, the
class variables and their patches, the install Task, pool pinning, and input
validation.
It also checks the BGP documents (control planes only), the Cilium objects and
pool, the pool's containment in what the fabric re-originates, the Cilium
release and how its values merge, and each endpoint precondition.
