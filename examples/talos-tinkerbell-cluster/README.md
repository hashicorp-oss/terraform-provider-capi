# Talos on Tinkerbell, topology cluster

This example module replaces every cluster-bootstrap module except `core` and
`addons`: `cluster`, `node`, `data-lookup`, `secrets`, `bootstrap` and
`user-data` (see "Replacing cluster-bootstrap's modules"). It manages a Talos
ClusterClass on Tinkerbell, the Cluster that instantiates it, one worker group
per Image Factory variant, UniFi-backed IPAM for node addresses, the install
Task every machine runs, the Hardware inventory with BMCs and its network
seed, and the Talos machine configuration every node gets. It renders all of
it as talos runs it today, so importing the live cluster plans no change to
any live value (see "Moving a live cluster to this module").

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

module "talos" {
  source = "./modules/talos" # a copy of this directory without import.tf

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
  image_factory       = { extensions = ["siderolabs/iscsi-tools"] } # CABPT registers it
  machine_config      = { domain = "appkins.io", extra_cert_sans = ["10.1.1.100"] }
  bgp                 = { service_lb_cidrs = ["10.1.1.64/26", "104.191.234.24/29"] }
  control_plane_nodes = local.control_plane_nodes
  worker_nodes        = local.worker_nodes
  worker_deployments  = local.worker_deployments # extra_patches: each variant's own documents
  unifi               = { api_url = "https://10.0.0.1" }
  unifi_api_key       = var.unifi_api_key
}
```

The node inputs have the same shape as the original's, so the same locals can
be passed. A worker group's `extra_patches` are its variant's own documents
(cluster-bootstrap's `locals.variant_documents`, yamlencoded); the module puts
the worker configuration in front of them.

The module renders the whole machine configuration itself (talos.tf: what
data-lookup's config-patches module rendered) and the BGP documents (bgp.tf).
`extra_patches` adds to the control planes' configuration; leave the BGP
documents out of it: when Talos merges two patches of the same document it
appends lists, so neighbours, addresses and the watcher's arguments would be
doubled.

Nothing else of data-lookup carries over. CABPT registers each class's
`imageFactory` with the Image Factory and records the result in the
TalosConfig's `status.imageFactory` (`schematicID`, `installerImage`); the
install Task writes the disk image of that installer. The Talos and
Kubernetes versions are pinned inputs, not "latest stable" lookups.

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
  Cluster's `Available` wait and never get the chance to install. The
  machine configuration (talos.tf) already turns kube-proxy off and removes
  the generated Flannel.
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
  - Add it to the apiserver certificate (`machine_config.extra_cert_sans`).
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
| UniFi `Secret` | `capi_cluster.this` `manifests.secrets` (`local.unifi_credentials`) |
| UniFi `Instance`, `IPPool` | `capi_cluster.this` `manifests.management` (`local.unifi_instance`, `local.ip_pool`) |
| `module.node`: v1alpha2 `Hardware` with its BMC connection | `capi_object.hardware[*]` |
| `module.node`: BMC `<node>-auth` `Secret` | `capi_cluster.this` `manifests.secrets` (`local.bmc_secrets`) |
| `module.node`: the network seed (`networkInterfaces`, written once at create) | `capi_object.hardware[*]` `seed` (hardware.tf), also once, under its own field manager |
| `module.node`: the `talos-schematic` and `talos-version` annotations | not rendered: the Task takes both from the installer CABPT renders |
| `module.data_lookup`: config-patches (v1alpha1 patch and 1.14 documents, both roles) | `local.control_plane_patches` and `local.worker_patches` (talos.tf) |
| `module.data_lookup`: control-plane BGP documents | `local.bgp_documents`, appended to the `strategicPatches` variable (bgp.tf) |
| `module.data_lookup`: Image Factory schematics, `operating_systems`, version lookups | none: CABPT registers `imageFactory` (TalosConfig `status.imageFactory`); versions are pinned |
| `module.data_lookup`: `bgp`, `local_path_volume` outputs (core, addons) | outputs `bgp` and `local_path_volume` |
| `module.secrets`: machine secrets, talosconfig (1Password) | the cluster's own `<cluster>-talos` and `-talosconfig` Secrets, read by `modules/cluster-credentials` |
| `module.bootstrap`: the first node (Redfish media, `talos_machine_configuration_apply`, bootstrap) | `bootstrap` (pivot mode through a Fedora CoreOS live node, bootstrap.tf) for a new cluster; nothing for a running one |
| `module.bootstrap`: kubeconfig (root providers, core, 1Password) | `modules/cluster-credentials` (`kubernetes`, `kubeconfig`) |
| `module.user_data` | nothing: no module calls it |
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
- **The cluster is protected.** `deletion_protection = true` makes a plan
  that would destroy or replace `capi_cluster.this` an error, so a destroy
  never gets as far as the Hardware. Destroying talos through it would delete
  its own Cluster object, and with it every Machine, the control planes
  among them. Left unset, the provider would still refuse it, since the
  import records that talos manages itself; `true` refuses every cluster.
  Apply `false` before a deliberate destroy, or stop managing the cluster
  with a `removed` block (`destroy = false`).
- **Control planes are never remediated automatically.** Their health check
  reports an unhealthy machine but `unhealthyLessThanOrEqualTo = 0` keeps it
  from re-imaging the board, as on talos: the control planes hold local-path
  volumes, and etcd keeps quorum with one of three down. Worker classes are
  remediated one machine at a time. A change to what the control plane is
  built from plans with a warning: the in-place extensions (CABPT, CACPPT)
  update a machine where they can, and otherwise it is replaced delete-first
  (`maxSurge: 0`).
- **Hardware is deleted before the cluster.** Everything builds from
  `capi_cluster.this`, so a destroy removes the Hardware first, and
  `capi_object` deletes it whether or not a machine still owns it. Scale the
  groups down and let CAPT release the boards first, or
  `terraform state rm module.talos.capi_object.hardware` to keep them. A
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

- **BMC readiness.** Nothing waits for the Hardware's `Contactable` condition.
- **`topology_objects` output.** `capi_cluster` does not export the class's
  rendered manifests, so the multi-document YAML used as input to
  `clusterctl alpha topology plan` is not produced.

## Pivot mode: standing the cluster up through a Fedora CoreOS live node

Set `bootstrap` and the module stands the cluster up itself instead of
managing it on the existing management cluster `management` names. A spare
node boots the stock Fedora CoreOS live ISO from its BMC's virtual media and
runs k3s entirely from RAM as the first management cluster, and CAPI pivots
into the new cluster. Then the node is powered off and becomes an ordinary
node. Nothing is written to its disk, and nothing logs in to it: the provider
reaches k3s over its API with credentials it generated. With `bootstrap` set,
`import.tf` turns itself off.

```hcl
cilium = { version = "1.20.2" } # a new cluster needs its CNI before any node is Ready

bootstrap = {
  machine = "talos-b8-ae-ed-7e-3f-6e" # boots the ISO; not the first control plane
  address = "10.1.40.22"              # UniFi's reservation for its MAC
  # How the BMC gets the customized ISO: pushed to it (Redfish InsertMedia,
  # TransferMethod Upload; the pi-bmc NanoKVM firmware takes it), or served
  # from this machine for the BMC to fetch. One of the two, unless
  # boot.method = "manual".
  upload = true
  # serve = { listen = "0.0.0.0:8087", url = "http://10.1.40.5:8087" }
  # iso = { url = "<another FCOS live ISO>", sha256 = "...", output = "./bootstrap.iso" }
  # ssh_authorized_key_file = "~/.ssh/id_ed25519.pub" # optional: log in as core to debug
  # boot = { method = "virtual_media", device = "cdrom", timeout = "15m", attempts = 3 }
}
```

The sequence:

1. **The ISO.** The provider downloads the stock live ISO (`iso`, pinned by
   sha256 and cached), and writes into the areas the image reserves for them,
   without rebuilding it:
   - an Ignition config that fetches k3s (pinned by digest), writes the CA
     files of credentials the provider generated, and starts k3s with the
     `native` snapshotter (the live root is overlayfs). The
     `bootstrap_ignition` output is merged into it: Tinkerbell on host
     networking as a k3s auto-deploy `HelmChart`, from the chart and values
     talos runs, a unit that puts `tinkerbell_ip` on the default-route
     interface before k3s starts, and the hostname.
   - the kernel arguments `coreos.liveiso.fromram`, which copies the root
     image into RAM so the media is no longer read once booted, and
     `enforcing=0`: k3s runs without its SELinux policy on this disposable
     node.

   It uploads the result to the BMC (`upload`), or serves it from `serve`
   for the BMC to fetch, and the BMC boots it. Once k3s answers the media is
   ejected: the root image is in RAM, and ejecting deletes an uploaded image,
   which holds the CA keys, from the BMC. The iPXE script,
   smee's TFTP host and the metadata URL in the install Task's `talos.config`
   all name `tinkerbell_ip`, so a machine reaches the same address before
   and after the pivot. Tootles finds a machine's user data by its Hardware's
   lookupID (`instanceEndpoint`), whatever address the request comes from.
2. **Providers.** Once k3s answers, `clusterctl init` installs the releases
   talos runs: CAPI v1.14.4, CAPT v0.10.1, CABPT v0.10.4, CACPPT v0.11.1,
   UniFi IPAM v0.5.2 and CAAPH v0.6.4. The provider then waits for the node's
   Tinkerbell (`management.bootstrap.coreos.workloads`).
3. **One machine.** The management manifests go on next:
   - the IPAM instance and pool, the install Task and Cilium;
   - the first control plane's Hardware (`control_plane_nodes[0]`, matching
     the control-plane `hardwareAffinity`), with its network interfaces, since
     smee netboots only a MAC some Hardware lists (`netboot.disabled` is left
     out, so re-applying it never takes the flag back from Tinkerbell);
   - the cluster's own Tinkerbell, a CAAPH `HelmChartProxy`;
   - the UniFi credentials and every node's BMC credentials, as sensitive
     `manifests.secrets`.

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
the bootstrap machine's among them, builds from `capi_cluster.this.ref` once
the create returns, so the cluster's own Tinkerbell provisions the remaining
control planes and the workers. A failed run keeps what exists
(`on_failure = "resume"`), and the next apply continues from `status.phase`,
reaching the node with the credentials kept in `provider_secrets`.

**Why Fedora CoreOS.** Its live ISO runs entirely from RAM and reserves areas
for an Ignition config and kernel arguments, the format `coreos-installer iso
customize` writes, so the stock image is customized in place. Kairos v4.4 has
no such mode: its live CD runs neither user stages nor its k3s provider, and
its in-RAM mode needs partitions on a local disk. Talos needs a disk too.

**Applying.** Every other resource builds from `capi_cluster.this.ref`, which
is known once the pivot has finished, and no provider needs the cluster's
kubeconfig, so one `terraform apply` plans all of it. Applying the cluster on
its own first keeps the other resources out of a run that stops short and is
resumed:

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
  to = module.talos.capi_cluster.this
  id = "tinkerbell/talos${local.ctx}"
}

import {
  for_each = local.worker_deployments
  to       = module.talos.capi_machine_deployment.worker[each.key]
  id       = "tinkerbell/talos/${replace(each.key, "_", "-")}${local.ctx}"
}

import {
  for_each = { for n in local.nodes : n.name => n }
  to       = module.talos.capi_object.hardware[each.key]
  id       = "Hardware.tinkerbell.org:tinkerbell/${each.key}${local.ctx}"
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
  CAPI provider serves it. The import records what this provider applied to
  the object before (its field manager's share of the `spec`, labels and
  annotations), so `hardware.tf` plans no change and nothing else on the
  object (the network interfaces, CAPT's owner labels, the user data) is in
  a state or a plan. A Hardware this provider never applied records its
  whole live `spec`, labels and annotations instead: the first plan is the
  update that takes the configured fields over, it shows the rest as removed
  and names it in a warning, and the apply leaves it on the object. Until
  that apply the state and the plan hold `instance.userdata`, the node's
  machine configuration with its Talos secrets: keep that plan out of logs.
- **Secrets.** The UniFi and BMC credentials Secrets are not imported:
  they are `manifests.secrets` of `capi_cluster.this`, which its first apply
  writes over the live ones by server-side apply, with the same values. A
  state from an earlier revision of this module holds them as
  `kubernetes_secret_v1` resources; drop those from the state before
  planning, or the plan destroys the Secrets the cluster then owns:

  ```sh
  terraform state rm 'module.talos.kubernetes_secret_v1.bmc_auth' 'module.talos.kubernetes_secret_v1.unifi_credentials'
  ```
- **What the first plan shows.** On talos (2026-11-09, when the Secrets were
  still `kubernetes_secret_v1` resources and imported too): 21 to import, 21
  to change, and none of the changes alters a live value. Import cannot know
  the configuration-only attributes (`manifests`, `timeouts`, the Hardware's
  `seed`; its `spec`, `labels` and `annotations` were not imported then
  either). The `strategicPatches` variable gains its
  sensitive mark, and `status` is recomputed. Each manifest and Hardware was
  compared field by field with the live object, and the generated machine
  configuration string by string with the class variables (2026-11-09: the
  control planes' 25 patches and every group's, equal).
- **The seed is never applied to imported Hardware.** It is applied only when
  `capi_object` creates the object, so talos's boards keep the interfaces
  they were enrolled with (routes to the old VIP, one hand-added route).
- **Field managers.** cluster-bootstrap's managers (`terraform`,
  `terraform-hardware`, `Terraform`, ...) applied every object first. The
  first apply after the import takes the fields this module sets away from
  them and warns once with what it took, so a later removal (a worker group,
  a class variable) takes effect. Fields this module does not set, such as
  the Hardware's network interfaces, user data and the old `talos-schematic`
  and `talos-version` annotations, stay theirs. Stop applying
  cluster-bootstrap's cluster module first: its next run would take its
  share back.

Plan the move on a non-production cluster first.

## Replacing cluster-bootstrap's modules

In cluster-bootstrap's root this module takes the place of `module.cluster`,
and `module.data_lookup`, `module.secrets` and `module.bootstrap` go with it
(`modules/user-data` was never called). `module.core` and `module.addons` stay
and are fed from here. Copy this directory to `modules/talos` without
`import.tf` (import blocks only work in a root module; the ones below are the
root's), and call it `talos`, so the old `module.cluster` can be forgotten
whole. The module configures no provider of its own, so the call can take
`count`, `for_each` and `depends_on`.

```hcl
module "talos" {
  source = "./modules/talos"
  # the inputs above; management = { config_path = "~/.kube/config", config_context = "admin@talos" }
}

# The credentials module.bootstrap and module.secrets produced, read from the
# cluster for the run. talos holds its own Cluster, so its reference is built
# here from the admin context rather than taken from module.talos.ref: the
# providers module.core runs with must not wait for the Cluster.
module "credentials" {
  source = "./modules/talos/modules/cluster-credentials"
  cluster = {
    name      = var.cluster_name
    namespace = local.cluster_namespace
    connection = {
      kubernetes = { config_path = pathexpand("~/.kube/config"), config_context = "admin@talos" }
    }
  }
}

# kubectl and helm the same way. PEM: no base64decode, unlike the Talos
# provider's kubernetes_client_configuration.
provider "kubernetes" {
  host                   = module.credentials.kubernetes.host
  cluster_ca_certificate = module.credentials.kubernetes.cluster_ca_certificate
  client_certificate     = module.credentials.kubernetes.client_certificate
  client_key             = module.credentials.kubernetes.client_key
}

module "core" {
  source = "./modules/core"
  # ... as before, and:
  machine_secrets = module.credentials.machine_secrets
  kube_config     = module.credentials.kubeconfig
  talos_config    = module.credentials.talos_config
  bgp             = module.talos.bgp
  # depends_on module.bootstrap and time_sleep.wait_for_kubeconfig: gone
}

module "addons" {
  source = "./modules/addons"
  # ... as before, and:
  local_path_provisioner = { enabled = true, node_path = module.talos.local_path_volume.path }
  depends_on             = [module.talos]
}

# The old modules leave state; nothing they created is destroyed.
removed {
  from = module.cluster # the objects module.talos imports (the import blocks above)
  lifecycle { destroy = false }
}

removed {
  from = module.bootstrap # talos_machine_configuration_apply resets and reboots its node on destroy
  lifecycle { destroy = false }
}

removed {
  from = module.secrets # the 1Password items: the only copy of the secrets outside the cluster
  lifecycle { destroy = false }
}

removed {
  from = module.data_lookup
  lifecycle { destroy = false }
}

removed {
  from = time_sleep.wait_for_kubeconfig
  lifecycle { destroy = false }
}
```

- **What core gets.** `modules/cluster-credentials` reads the
  `<cluster>-kubeconfig`, `-talos` and `-talosconfig` Secrets through the
  `capi_cluster_secret` ephemeral resource, never into state, and hands core
  the values its base chart wrote there from 1Password. A `secrets_revision`
  bump re-renders the same Secrets. The bundle is decoded into the Talos
  provider's `machine_secrets` shape, key for key.
- **`module.bootstrap` must be `removed`, never deleted from the
  configuration alone.** Its `talos_machine_configuration_apply` has
  `on_destroy = { reset = true, reboot = true }`: a plan that destroys it
  wipes the first control plane, which runs etcd.
- **The 1Password items stay.** `module.secrets`'s items hold the machine
  secrets talos was created with. The root's `onepassword_item.kubeconfig`
  and `kubeconfig_raw` can take `module.credentials`'s values; they are
  write-only at version 1, so nothing is re-sent until the version moves.
- **What goes from the root.** The `redfish` and `talos` providers and the
  `redfish_*` variables (only module.bootstrap used them),
  `local.config_patches` and `local.bootstrap_machine`, the
  `check "bgp_router_id"` (a precondition of `capi_cluster.this` here), and
  the older `removed` blocks for `module.cluster.kubectl_manifest.*`, which
  the one for the whole module covers. In `outputs.tf`, `kubernetes_version`
  is `module.talos.versions.kubernetes`, `strategic_merge_patch` is in
  `module.talos.talos_patches`, and `operating_systems` has no counterpart:
  the resolved schematics are in each TalosConfig's `status.imageFactory`.
  `topology_objects` has none yet (see Gaps).
- **Order.** One plan carries the imports and the `removed` blocks. It must
  show 0 to destroy and no change to `module.core`'s release values (its
  `bgp` input is the same as data-lookup's). The first apply then takes the
  fields over from cluster-bootstrap's field managers ("Moving a live cluster
  to this module").
- **A new cluster** comes up through pivot mode instead of
  `module.bootstrap`. CACPPT generates its secrets, the pivot moves them, and
  `modules/cluster-credentials` reads them the same way, with
  `cluster = module.talos.ref`: the Cluster has to exist before core then.

## Tests

```sh
terraform init -backend=false
terraform test
```

`tests/cluster.tftest.hcl` is a port of the original's suite. It runs plan-only
against mocked providers and checks the derived values: variants, adoption,
the Hardware, its network seed and its BMC Secret, the machine configuration
of each role, replicas and autoscaling, template specs, the
class variables and their patches, the install Task, pool pinning, and input
validation.
It also checks the BGP documents (control planes only), the Cilium objects and
pool, the pool's containment in what the fabric re-originates, the Cilium
release and how its values merge, and each endpoint precondition.
