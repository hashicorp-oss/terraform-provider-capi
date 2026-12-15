# Talos on Tinkerbell, topology cluster

This example module replaces every cluster-bootstrap module except `core` and
`addons`: `cluster`, `node`, `data-lookup`, `secrets`, `bootstrap` and
`user-data` (see "Replacing cluster-bootstrap's modules"). It is one
`capi_cluster` on the `tinkerbell_talos` stack, one `capi_node_pool` per Image
Factory variant, UniFi-backed IPAM for node addresses, and the Talos machine
configuration every node gets. From those inputs the provider renders the
ClusterClass and its templates, the install Task every machine runs, and each
machine's Hardware, BMC Secret and network seed; nothing here names a Cluster
API object. The inputs are what talos runs today, so importing the live
cluster renames no template and rolls no machine (see "Moving a live cluster
to this module").

The control planes run Talos native BGP, as cluster-bootstrap's config-patches
module renders it, so the cluster endpoint answers from the first control
plane CAPI brings up (see "The endpoint"). Cilium peers with Talos on its own
node instead of with the router. The module can install Cilium and deliver
its side of the peering, or leave both to whatever already owns them (see
"Cilium").

`capi_cluster.this` is the root, and every node pool builds from it through
`cluster = capi_cluster.this.ref`. talos manages itself, so the cluster is
self-hosted: it has no management connection. The import connects through
the kubeconfig context `var.management` names, and from then on the cluster
is reached through its own root credential, and the pools through the scoped
token in `ref`. In cluster-bootstrap the cluster was stood up by
`modules/bootstrap` with its providers installed by `modules/core` (CAPI
Operator), so `providers` is left out and the module never touches providers.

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

Nothing else of data-lookup carries over. CABPT registers each pool's and
the control plane's `imageFactory` with the Image Factory and records the result in the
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

- **`cilium`** is the stack's CNI (`capi_cluster`'s `cni`). The stack installs
  it through CAAPH ahead of the Cluster, because until a CNI runs no node is
  Ready, and merges Talos' requirements under the values: kube-proxy
  replacement, KubePrism on `localhost:7445`, Talos-mounted cgroups, the
  agent's capabilities. The module's values add a cluster-pool IPAM over
  `pod_cidr` and the BGP control plane; `values` replaces those by top-level
  key. The machine configuration (talos.tf) already turns kube-proxy off and
  removes the generated Flannel. A pivot needs it.
- **`bgp.cilium_peering`** delivers Cilium's BGP objects as a `helm_release`
  of the local chart `charts/manifests`, which renders the objects it is
  given: CiliumBGPClusterConfig, CiliumBGPPeerConfig and
  CiliumBGPAdvertisement, plus, with `bgp.load_balancer_cidrs`, the
  CiliumLoadBalancerIPPool `ip-pool`. The pool must lie inside
  `bgp.service_lb_cidrs`, and `var.bgp` rejects one that does not, because
  the fabric re-originates only those prefixes. The pool may be narrower. On
  talos, the public /29 is re-originated but kept out of the general pool: the
  public Gateway's own /32 pool holds its address. A Service labelled
  `ip-pool=none` opts out of the general pool.

  The module carries no provider block, so the caller configures helm from
  the cluster's kubeconfig. While the cluster is being created the ephemeral
  resource is deferred and helm plans the release as a create; the same
  apply installs it (proofs §5):

  ```hcl
  ephemeral "capi_kubeconfig" "talos" {
    cluster = module.talos.ref
  }

  provider "helm" {
    kubernetes = {
      host                   = ephemeral.capi_kubeconfig.talos.host
      cluster_ca_certificate = ephemeral.capi_kubeconfig.talos.cluster_ca_certificate
      client_certificate     = ephemeral.capi_kubeconfig.talos.client_certificate
      client_key             = ephemeral.capi_kubeconfig.talos.client_key
    }
  }
  ```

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
  arrive through the stack's `strategicPatches` class variable, which the
  topology controller patches into the TalosControlPlane. With in-place updates on,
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
| `ClusterClass` with 5 variables and 5 patches, deletion and health checks | rendered by `capi_cluster.this` from `stack.tinkerbell_talos`; each worker class entry by its `capi_node_pool`; the cluster adds a placeholder worker class only while the class has no other (design §5.3) |
| `TinkerbellClusterTemplate`, `TalosControlPlaneTemplate`, control-plane `TinkerbellMachineTemplate` | rendered by `capi_cluster.this` (`control_plane.rollout`, `addresses`; CACPPT's remediation defaults) |
| worker `TinkerbellMachineTemplate` and `TalosConfigTemplate` per deployment | rendered by `capi_node_pool.worker[*]` (`variant`, `allow_discovered`) |
| `Cluster` with `spec.topology` and inline `workers.machineDeployments` | `capi_cluster.this` (the topology variables) and one entry per `capi_node_pool.worker[*]` |
| install `Task` (`templates/task-talos-install.yaml`) | rendered by the stack (`stack.tinkerbell_talos.tinkerbell.actions`); the template moved into the provider (`internal/capi/templates/`) |
| UniFi `Secret` | `capi_cluster.this` `manifests.secrets` (`local.unifi_credentials`) |
| UniFi `Instance`, `IPPool` | `capi_cluster.this` `manifests.management` (`local.unifi_instance`, `local.ip_pool`) |
| `module.node`: v1alpha2 `Hardware` with its BMC connection | rendered from `machines` in Tinkerbell v0.29's v1alpha2 (`spec.bmc`, `platform.firmware`, `agent.id`): the control planes' by `capi_cluster.this`, the workers' by their pool |
| `module.node`: BMC `<node>-auth` `Secret` | rendered from each machine's `bmc` (the password write-only, re-sent when `bmc_credentials_version` changes) |
| `module.node`: the network seed (`networkInterfaces`, written once at create) | rendered from `network.nodes` and each machine's `ip` and `ipxe_binary`, once, when the provider creates the Hardware |
| `module.node`: the `talos-schematic` and `talos-version` annotations | not rendered: the Task takes both from the installer CABPT renders |
| `module.data_lookup`: config-patches (v1alpha1 patch and 1.14 documents, both roles) | `local.control_plane_patches` and `local.worker_patches` (talos.tf), passed as `talos.config_patches` |
| `module.data_lookup`: control-plane BGP documents | `local.bgp_documents`, appended to the control planes' `config_patches` (bgp.tf) |
| `module.data_lookup`: Image Factory schematics, `operating_systems`, version lookups | none: CABPT registers `imageFactory` (TalosConfig `status.imageFactory`); versions are pinned |
| `module.data_lookup`: `bgp`, `local_path_volume` outputs (core, addons) | outputs `bgp` and `local_path_volume` |
| `module.secrets`: machine secrets, talosconfig (1Password) | the cluster's own `<cluster>-talos` and `-talosconfig` Secrets, read by `modules/cluster-credentials` |
| `module.bootstrap`: the first node (Redfish media, `talos_machine_configuration_apply`, bootstrap) | `bootstrap` (pivot mode through a Fedora CoreOS live node, bootstrap.tf) for a new cluster; nothing for a running one |
| `module.bootstrap`: kubeconfig (root providers, core, 1Password) | `modules/cluster-credentials` (`kubernetes`, `kubeconfig`) |
| `module.user_data` | nothing: no module calls it |
| Cilium `helm_release` (core module) | the stack's CNI, opt-in (`cilium`) |
| Cilium BGP objects and the `ip-pool` CiliumLoadBalancerIPPool (core base chart) | `helm_release.cilium_bgp`, opt-in (`bgp.cilium_peering`, `bgp.load_balancer_cidrs`) |
| kube-apiserver LoadBalancer Service on the previous endpoint (core base chart) | not rendered: it serves an existing cluster's old endpoint during a move |

## What behaves differently

- **Templates are hash-named by the provider.** Each is
  `<cluster>[-<role>]-<8 hex of the spec>`, computed at plan, or the live name
  an import recorded while the spec is unchanged. A spec change is a new
  template and rolls the machines that use it; the replaced one is deleted
  once nothing references it. The Talos version, schematic, strategic patches
  and IP pool are class variables, as in the original, so changing them goes
  through the topology patches and renames no template. The class's worker
  patches select every worker class (`"*"`), so a pool never touches them.
- **Node pools are their own resources.** Each pool owns its worker class
  entry, its templates, its topology entry, its machines' Hardware and BMC
  Secrets and its health check, each under its own field manager, so adding
  a pool never re-applies the cluster. A pool's schematic and patches are
  overrides of the `imageFactory` and `workerStrategicPatches` variables.
  `autoscaling` writes the autoscaler min/max annotations and leaves
  `replicas` out. Every worker node must belong to a pool: a pool renders its
  machines' Hardware, and a worker outside every pool would have none.
- **State holds intent only.** No resource stores the Cluster's conditions,
  machine phases or replica counts; the `capi_cluster` data source returns
  them. A failed operation reports what it saw in its error. The create and
  update budgets are 90 minutes for the cluster (3 hours for a pivot) and 60
  for each pool.
- **The cluster is protected.** `deletion_protection = true` makes a plan
  that would destroy or replace `capi_cluster.this` an error. Destroying talos
  through it would delete its own Cluster object, and with it every Machine,
  the control planes among them. Apply `false` before a deliberate destroy, or
  stop managing the cluster with a `removed` block (`destroy = false`).
- **Control planes are never remediated automatically.** Their health check
  (`remediation = { enabled = false }`) reports an unhealthy machine but never
  re-images the board, as on talos: the control planes hold local-path
  volumes, and etcd keeps quorum with one of three down. Pools are remediated
  one machine at a time, the stack's default. A change to what the control
  plane is built from plans with a warning: the in-place extensions (CABPT,
  CACPPT) update a machine where they can, and otherwise it is replaced
  delete-first (`maxSurge: 0`).
- **A pool goes in order.** Destroying a pool deletes its topology entry,
  waits for its MachineDeployment to go, then removes its worker class, its
  templates and its machines' Hardware, so no board is pulled from under a
  running machine. Taking a node out of `worker_nodes` (or out of its pool's
  variant) lowers nothing by itself: the pool applies its replicas first and
  removes a dropped machine's Hardware and BMC Secret only once CAPT no
  longer claims it. While a Machine still runs on the board, the apply fails
  naming the claim (`machines still in use were not removed`); lower
  `replicas`, let Cluster API drain the machine, and apply again.
- **BMC passwords are write-only.** They are in no plan or state. A machine's
  password is sent when its Hardware is created and whenever
  `bmc_credentials_version` changes: bump it after changing a password. It
  goes into the BMC Secret under a field manager of its own
  (`terraform-provider-capi/credentials` for the control planes,
  `terraform-provider-capi/node-pool/<pool>/credentials` for a pool's
  machines), so an apply that does not send it leaves it in place.
- **The scoped token is recreated if it goes.** Every connection through
  `capi_cluster.this.ref` (the pools, `modules/cluster-credentials`) uses the
  token in the Secret `<namespace>/<cluster>-capi-token`. If that Secret is
  deleted or its token revoked, the next refresh drops the token from `ref`
  and the next apply of the cluster creates it again. The pools cannot
  refresh until then, so apply the cluster on its own first:
  `terraform apply -target=module.talos.capi_cluster.this`, then a full apply.
- **Tinkerbell v0.29.0 and CAPT v0.12.0, together.** Tinkerbell v0.29.0
  stores upstream's v1alpha2, and the provider renders every Hardware and the
  install Task in that shape: the BMC connection is `spec.bmc` (`host`,
  `credentialsSecretRef`, `providerSelection`, `tls`), a machine's `port` goes
  into the Redfish (and Intel AMT) provider options because upstream has no
  connection port, `boot_mode` is `platform.firmware` (`UEFI`, or `BIOS` for
  `Legacy`), and `insecure_tls = false` leaves verification to Rufio's
  `--rufio-verify-bmc-tls`, off by default. The install Task reads
  `instance.userData` and `platform.arch`, and its `talosmeta` must be a build
  that parses v0.29's Hardware (`var.actions`, cc07c6e or later). CAPT v0.12.0
  needs Tinkerbell v0.29.0, and Tinkerbell v0.28 cannot read either shape's
  objects back: upgrade a cluster in the order Tinkerbell's release notes give
  (writers to zero, Tinkerbell, then CAPT) before applying this module.
- **`talos_version` is required and must be pinned.** This is checked on the
  variable instead of by a precondition on the Cluster. There is no `latest`
  default.

## Gaps

These are not covered yet:

- **The v7 provider is not released.** It is built on the branch
  `feat/cluster-node-pools-build`; nothing has been applied to talos with it.
  The plan against talos is in
  `docs/superpowers/specs/2026-12-03-talos-example-v7-plan.md` §3.1.
- **Three control-plane values are not read back by the import:**
  `control_plane.rollout.strategy`, the health check's
  `remediation.enabled` and `stack.tinkerbell_talos.tinkerbell.address`. The
  first plan shows them going from null to what the configuration says, and
  the rollout change makes it warn that control-plane machines may be
  replaced. They render what talos already runs, so no machine rolls.
- **BMC readiness.** Nothing waits for the Hardware's `Contactable` condition.
- **`topology_objects` output.** `capi_cluster` does not export the class's
  rendered manifests, so the multi-document YAML used as input to
  `clusterctl alpha topology plan` is not produced.

## Pivot mode: standing the cluster up through a Fedora CoreOS live node

Set `bootstrap` and the module stands the cluster up itself instead of
importing the running one. A spare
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
   talos runs: CAPI v1.14.4, CAPT v0.12.0, CABPT v0.10.4, CACPPT v0.11.1,
   UniFi IPAM v0.5.2 and CAAPH v0.6.4. The provider then waits for the node's
   Tinkerbell (`bootstrap.coreos.workloads`).
3. **One machine.** The management manifests go on next: the UniFi
   credentials, the IPAM instance and pool, and the cluster's own Tinkerbell,
   a CAAPH `HelmChartProxy`. Then what the stack renders: the install Task,
   Cilium, the seed control plane's Hardware and BMC Secret (matching the
   control-plane `hardwareAffinity`, with its network interfaces, since smee
   netboots only a MAC some Hardware lists), and the cluster objects. The
   node's Tinkerbell knows only that one Hardware, so it installs only the
   seed. The other control planes wait.
4. **Handover.** Once that control plane is initialized, the Cluster is paused
   and in-flight workflows finish. The node's Tinkerbell is then scaled to
   zero, so nothing on the node answers DHCP any more. CAAPH brings up Cilium
   and the cluster's Tinkerbell, which takes `tinkerbell_ip` through Cilium's
   LB-IPAM, and the provider waits for both.

   The node keeps `tinkerbell_ip` until it is powered off. Nothing boots
   against that address in between: the Cluster is paused, the other control
   planes' Hardware is applied on the cluster after the move, and the pools'
   once the create returns.
5. **Pivot.** `clusterctl init` on the cluster, `clusterctl move`, the
   management manifests applied again on the cluster.
6. **Teardown.** The node's media is ejected and the node powered off.

The create waits for `ControlPlaneInitialized` only. The other control
planes' Hardware follows on the cluster after the move, and the pools'
Hardware (the bootstrap machine's among them) once the create returns, so the
cluster's own Tinkerbell provisions the remaining control planes and the
workers. A failed run keeps what exists (`on_failure = "resume"`), and the
next apply continues from `phase`, reaching the node with the credentials
kept in `provider_secrets`.

**Why Fedora CoreOS.** Its live ISO runs entirely from RAM and reserves areas
for an Ignition config and kernel arguments, the format `coreos-installer iso
customize` writes, so the stock image is customized in place. Kairos v4.4 has
no such mode: its live CD runs neither user stages nor its k3s provider, and
its in-RAM mode needs partitions on a local disk. Talos needs a disk too.

**Applying.** Every pool builds from `capi_cluster.this.ref`, which is known
once the pivot has finished, and helm is configured from an ephemeral
kubeconfig that is deferred until then, so one `terraform apply` plans all of
it. Applying the cluster on
its own first keeps the other resources out of a run that stops short and is
resumed:

```sh
terraform apply -target=capi_cluster.this
terraform apply
```

## Moving a live cluster to this module

Import the live cluster instead of creating it. Import blocks live in the
root module; these are the ones talos is planned with (`local.worker_deployments`
is the groups):

```hcl
locals {
  ctx = "@admin@talos" # the kubeconfig context each import connects through
}

import {
  to = module.talos.capi_cluster.this
  id = "tinkerbell/talos${local.ctx}"
}

import {
  for_each = local.worker_deployments
  to       = module.talos.capi_node_pool.worker[each.key]
  id       = "tinkerbell/talos/${replace(each.key, "_", "-")}${local.ctx}"
}
```

Plan with `KUBE_CONFIG_PATH` pointing at the kubeconfig file. The context is
only how the imports connect: talos holds its own Cluster, so the cluster
imports as self-hosted, the import captures its root credential, and later
operations reach the cluster through that.

- **The cluster.** The import reads the live ClusterClass, its variables and
  patches, the control plane's templates, the install Task and the control
  planes' Hardware into `stack`, `network`, `addresses` and `control_plane`,
  and records each template's live name. If re-rendering any of them from the
  imported values would change it, the import fails and names the object and
  the keys: adopting it would roll machines.
- **The pools.** Each import reads its topology entry, its worker class and
  templates (recording their live names), its variable overrides and the
  Hardware of the boards its class selects. Hardware and BMC Secrets need no
  import blocks of their own, and no object's content goes into state: the
  state holds what the configuration says, never a Hardware's user data.
- **The network seed is create-only.** The stack writes a machine's network
  interfaces only when it creates the Hardware, so talos's boards keep the
  ones they were enrolled with (routes to the old VIP `10.1.1.100/32`, one
  hand-added route), and the import never compares them.
- **Secrets.** The UniFi credentials are a `manifests.secrets` entry of
  `capi_cluster.this`, the BMC Secrets go with the machines, and the first
  apply writes them over the live ones by server-side apply, with the same
  values. The BMC passwords are write-only, so it sends them whatever state
  holds, under the `.../credentials` field managers; the plan warning lists
  each as `re-sends the BMC password in <namespace>/<secret>`. A state from
  an earlier revision of this module holds them as `kubernetes_secret_v1`
  resources; drop those from the state before planning, or the plan
  destroys the Secrets the cluster then owns:

  ```sh
  terraform state rm 'module.talos.kubernetes_secret_v1.bmc_auth' 'module.talos.kubernetes_secret_v1.unifi_credentials'
  ```
- **What the first plan shows.** The plan document named at the top derives
  it and checks it against live talos (2026-12-03). In short: 4 to import;
  `capi_cluster.this` changes in place, because its first apply creates the
  scoped token (the live worker classes stand in for the placeholder worker
  class, which it does not add), so `ref` is unknown;
  every pool records the new `ref`; no template is renamed and no machine
  rolls. Every value this module passes matched the live objects except one
  worker's BMC host (`talos-b8-ae-ed-7e-3f-6e`), which talos has wrong (a
  copy of `talos-b8-ae-ed-76-79-61`'s) and the first apply corrects. The
  install Task's reboot action, edited by hand on talos, is now the stack's
  own. Run against the build (2026-12-13, §3.1 of that document), the plan
  also shows:
  - each pool's warning `No connection recorded`, because the token does not
    exist until this apply;
  - the three control-plane values the import does not read back (see Gaps);
  - `config_patches` as changed, only because the value is sensitive;
  - `ip` removed on `talos-b8-ae-ed-76-79-61`, whose address CAPT claimed from
    the pool. `ip` seeds only a new Hardware, so the live one is not touched.
- **Field managers** (read 2026-12-03). This provider's v6 manager
  (`terraform-provider-capi`) owns the ClusterClass and its templates, the
  Cluster's topology fields, the install Task (whose reboot action
  `kubectl-patch` edited), the IPAM instance and pool, and the Hardware fields
  the stack renders. cluster-bootstrap's `terraform` owns the Cluster's worker
  entries and every BMC and the UniFi Secret. The first apply after the
  import moves each to the resource that owns it under v7 and warns once with
  what it took; the pools take their worker class entries from the cluster's
  manager. Fields this module does not set stay where they are: the
  Hardware's network interfaces, its user data (CAPT's), its `arch`
  (`terraform-hardware`) and the old `talos-schematic` and `talos-version`
  annotations (`terraform-operating-system`), the `disks` and
  `metadata.instance` `terraform` applied at `v1alpha1` (takeover only strips
  managers at the same API version), and `terraform`'s `spec.paused` on the
  Cluster. Stop applying cluster-bootstrap's modules for these objects first:
  their next run would take their share back.
- **Tinkerbell v0.29.0's migration** (talos upgraded 2026-12-14) rewrote
  every Hardware, Workflow and the install Task to upstream's v1alpha2 under
  `tinkerbell-storage-migration`, an update manager, and pruned the earlier
  fork paths (`spec.bmc.connection`, `agentID`, `auto`, ...) this provider's
  manager owned. The first apply sends the same values in the new shape:
  each of the 8 Hardware read back and re-rendered unchanged, and the install
  Task renders byte for byte as stored (2026-12-14), so the apply shares
  those fields with the migration's manager and changes nothing.

### From state the v6 example wrote

A configuration that applied the v6 example (`~/src/tfc/cluster`'s
`module.cluster`) holds `capi_cluster.this` at schema version 6,
`capi_machine_deployment.worker` and `capi_object.hardware`. The v7 provider
refuses v6 cluster state and names this path (design §10):

```sh
terraform state rm module.cluster.capi_cluster.this # nothing on the cluster changes
```

```hcl
import {
  to = module.cluster.capi_cluster.this
  id = "tinkerbell/talos@admin@talos"
}

# capi_node_pool takes the v6 state over (MoveState); its manager takes the
# topology entry from capi_machine_deployment's.
moved {
  from = module.cluster.capi_machine_deployment.worker
  to   = module.cluster.capi_node_pool.worker
}

# The Hardware belongs to the cluster and the pools now; forget the old
# resources without deleting the objects.
removed {
  from = module.cluster.capi_object.hardware
  lifecycle {
    destroy = false
  }
}
```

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
# cluster for the run through its scoped token. The first apply after the
# import creates the token, so run it as `terraform apply -target=module.talos`:
# until then module.talos.ref is unknown, and so would be the providers
# module.core runs with.
module "credentials" {
  source  = "./modules/talos/modules/cluster-credentials"
  cluster = module.talos.ref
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
  `bgp` input is the same as data-lookup's). The first apply,
  `-target=module.talos`, moves the objects to their v7 owners ("Moving a
  live cluster to this module") and creates the token; a full apply follows.
- **A new cluster** comes up through pivot mode instead of
  `module.bootstrap`. CACPPT generates its secrets, the pivot moves them, and
  `modules/cluster-credentials` reads them the same way, with
  `cluster = module.talos.ref`: the Cluster has to exist before core then.

## Tests

```sh
terraform init -backend=false
terraform test
```

`tests/cluster.tftest.hcl` runs plan-only against mocked providers and checks
what the module passes the provider: each machine's board, address and BMC
(Redfish, or Intel AMT), the node network inputs, the pools (their machines,
variant, schematic, worker configuration, replicas and autoscaling), the
stack's inputs, the machine configuration of each role, IPAM pinning, the
cluster's manifests, and input validation. It also checks the BGP documents
(control planes only), the Cilium objects and pool, the pool's containment in
what the fabric re-originates, the CNI values and how they merge, each
endpoint precondition, and pivot mode. What the stack renders from these
inputs is the provider's to test.

A mock provider takes its schema from the real one, so the suite runs against
the provider binary Terraform installs (a development override for a local
build). What the first plan against talos shows is recorded in
`docs/superpowers/specs/2026-12-03-talos-example-v7-plan.md` §3.1.
