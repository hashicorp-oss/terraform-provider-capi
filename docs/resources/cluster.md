---
page_title: Cluster (Resource)
subcategory: ""
description: |-
  A Cluster API cluster built from a typed stack, the way aws_eks_cluster is an EKS cluster. It renders its ClusterClass (with one placeholder worker class), its templates, its control plane's machines and the stack's own objects, and owns them; node pools are capi_node_pool. Absent management, the cluster hosts itself: create stands up a bootstrap node, pivots into the cluster and powers the node off. With management = { cluster = capi_cluster.<other>.ref } it is created on that cluster. State holds the configuration plus id, endpoint, ca_certificate, phase, ref and provider_secrets; what the cluster is doing is data.capi_cluster's. Import with namespace/name[@<context>].
---

# Cluster (Resource)

A Cluster API cluster built from a typed `stack`, the way `aws_eks_cluster` is an EKS cluster. It renders its ClusterClass (with one placeholder worker class), its templates, its control plane's machines and the stack's own objects, and owns them; node pools are `capi_node_pool`. Absent `management`, the cluster hosts itself: create stands up a `bootstrap` node, pivots into the cluster and powers the node off. With `management = { cluster = capi_cluster.<other>.ref }` it is created on that cluster. State holds the configuration plus `id`, `endpoint`, `ca_certificate`, `phase`, `ref` and `provider_secrets`; what the cluster is doing is `data.capi_cluster`'s. Import with `namespace/name[@<context>]`.

## Example Usage

```terraform
# A CAPD cluster on an existing management cluster. A docker_kubeadm
# cluster is always managed: management names the cluster its objects live
# on, here a reference passed in (another capi_cluster's `ref` in the same
# configuration works the same way). The token must be one whose Role covers
# the docker stack's kinds in that namespace.
variable "management" {
  type = object({
    name           = string
    namespace      = string
    endpoint       = string
    ca_certificate = string
    token          = string
  })
  sensitive = true
}

resource "capi_cluster" "dev" {
  name               = "dev"
  namespace          = var.management.namespace
  kubernetes_version = "v1.31.0"

  stack         = { docker_kubeadm = {} }
  management    = { cluster = var.management }
  control_plane = { replicas = 1 }
}

# Workers built from the cluster's ref.
resource "capi_node_pool" "dev_workers" {
  cluster  = capi_cluster.dev.ref
  name     = "workers"
  replicas = 2
}
```

```terraform
# Talos on Tinkerbell bare metal, managing itself. The first apply boots
# the bootstrap machine from the stock Fedora CoreOS live ISO, customized to
# run k3s from RAM, builds the cluster from it, moves management into the
# cluster and powers the bootstrap machine off.
resource "capi_cluster" "talos" {
  name               = "talos"
  namespace          = "tinkerbell"
  kubernetes_version = "v1.34.0"

  stack = {
    tinkerbell_talos = {
      talos = {
        version = "v1.11.5"
        image   = { extensions = ["siderolabs/intel-ucode"] }
      }
      tinkerbell = {
        address = "192.168.1.111" # the Tinkerbell stack's service address
        actions = { repository = "ghcr.io/sidero-community/actions", tag = "v1.0.0" }
      }
    }
  }

  network = {
    endpoint = { host = "192.168.1.100" } # the control plane's VIP
    pods     = ["10.244.0.0/16"]
    services = ["10.96.0.0/12"]
    nodes    = { prefix = 24, gateway = "192.168.1.1", nameservers = ["192.168.1.1"] }
  }
  addresses = { range = { start = "192.168.1.101", end = "192.168.1.129" } }
  cni       = { cilium = { version = "1.18.4" } }

  control_plane = {
    machines = {
      cp-1 = {
        mac  = "aa:bb:cc:dd:ee:01"
        ip   = "192.168.1.101"
        disk = "/dev/nvme0n1"
        bmc = {
          host                = "192.168.2.11"
          protocol            = "redfish"
          username            = "admin"
          password_wo         = var.bmc_password # write-only: never in a plan or state
          credentials_version = 1                # bump to send the password again
        }
      }
    }
    health_check = { remediation = { enabled = false } }
  }

  bootstrap = {
    on_failure = "resume" # a failed apply keeps the node and continues next time
    coreos = {
      machine = {
        name = "nuc"
        mac  = "aa:bb:cc:dd:ee:50"
        bmc  = { host = "192.168.2.50", protocol = "redfish", username = "admin", password_wo = var.bmc_password }
      }
      address = "192.168.1.50"
      iso = {
        url    = "https://builds.coreos.fedoraproject.org/prod/streams/stable/builds/44.20261023.3.1/x86_64/fedora-coreos-44.20261023.3.1-live-iso.x86_64.iso"
        sha256 = "c08323ea851e56bb65f5700e51a07f78a049165cea32b26642a7cea5dc2a6ac8"
      }
      serve = {
        listen = "0.0.0.0:8087"
        url    = "http://192.168.1.5:8087" # where the BMC fetches the customized ISO
      }
    }
  }

  deletion_protection = true
}

variable "bmc_password" {
  type      = string
  sensitive = true
}
```

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `control_plane` (Attributes) The control plane: its machines, size, rollout, health check and deletion bounds. (see [below for nested schema](#nestedatt--control_plane))
- `name` (String) The Cluster's name.
- `stack` (Attributes) What the cluster is built from: exactly one of `tinkerbell_talos` and `docker_kubeadm`. Switching between them replaces the cluster; their attributes change in place. (see [below for nested schema](#nestedatt--stack))

### Optional

- `addresses` (Attributes) Where machines take their addresses from: an existing pool (`pool`) or a range the stack renders an in-cluster pool for (`range`). (see [below for nested schema](#nestedatt--addresses))
- `bootstrap` (Attributes) How a self-hosted cluster starts: create-only. A change after the create is recorded and does nothing, except while a create is resuming, which uses the new values. (see [below for nested schema](#nestedatt--bootstrap))
- `cni` (Attributes) The CNI the stack installs. (see [below for nested schema](#nestedatt--cni))
- `deletion_protection` (Boolean) Refuse to destroy or replace the cluster. Unset, a cluster that hosts itself is refused once it has finished its create.
- `kubernetes_version` (String) Kubernetes version (`v1.35.0`). A change rolls the control plane, then every pool.
- `management` (Attributes) The cluster that manages this one. Absent, the cluster hosts itself. Adding or removing it, or naming another cluster, replaces the cluster; a change of the managing cluster's endpoint, CA certificate or token is applied in place. (see [below for nested schema](#nestedatt--management))
- `manifests` (Attributes) Environment objects on the management cluster, owned for the cluster's life: applied before the cluster objects, carried by the pivot, pruned when removed. (see [below for nested schema](#nestedatt--manifests))
- `namespace` (String) The Cluster's namespace on its management cluster. Default `default`.
- `network` (Attributes) The cluster's network. `endpoint`, `pods` and `services` replace the cluster; `nodes` changes in place. (see [below for nested schema](#nestedatt--network))
- `overrides` (Dynamic) RFC 7396 merge patches over what the stack renders, by template: `cluster_template`, `control_plane_template`, `machine_template`, `config_template`.
- `providers` (Attributes) Cluster API providers by role, installed with clusterctl. Absent on a created cluster, the stack's; absent on an imported one, never touched. (see [below for nested schema](#nestedatt--providers))
- `timeouts` (Attributes) (see [below for nested schema](#nestedatt--timeouts))

### Read-Only

- `ca_certificate` (String) The cluster's CA certificate, PEM.
- `endpoint` (String) The API server's URL.
- `id` (String) `namespace/name`.
- `phase` (String) How far the create got: `ready` once it finished; any other phase is resumed by the next apply.
- `provider_secrets` (Dynamic, Sensitive) The root credential of a self-hosted cluster, captured after the pivot (or by the import): what later runs connect with. Until the pivot finishes, a `coreos` bootstrap keeps its node's certificate authorities here (keys under `coreos/`).
- `ref` (Attributes) What every other resource takes as `cluster`: `cluster = capi_cluster.<name>.ref`. (see [below for nested schema](#nestedatt--ref))

<a id="nestedatt--control_plane"></a>
### Nested Schema for `control_plane`

Optional:

- `deletion` (Attributes) The control plane's machine deletion bounds. (see [below for nested schema](#nestedatt--control_plane--deletion))
- `health_check` (Attributes) The control plane's machine health check. (see [below for nested schema](#nestedatt--control_plane--health_check))
- `machines` (Attributes Map) Control-plane machines, by name: a Hardware and BMC Secret each. The first by sorted name is the seed a self-hosted create starts with. (see [below for nested schema](#nestedatt--control_plane--machines))
- `replicas` (Number) Control-plane replicas. Default the number of `machines`, else 1.
- `rollout` (Attributes) How the control plane rolls. It never surges: one VIP, no spare boards. (see [below for nested schema](#nestedatt--control_plane--rollout))

<a id="nestedatt--control_plane--deletion"></a>
### Nested Schema for `control_plane.deletion`

Optional:

- `drain_timeout` (String) How long to drain a node before deleting its machine (default `10m`).
- `volume_detach_timeout` (String) How long to wait for volumes to detach (default `5m`).


<a id="nestedatt--control_plane--health_check"></a>
### Nested Schema for `control_plane.health_check`

Optional:

- `node_startup_timeout` (String) How long a machine may take to join before it is unhealthy (default `30m`).
- `remediation` (Attributes) Whether and how unhealthy machines are replaced. (see [below for nested schema](#nestedatt--control_plane--health_check--remediation))
- `unhealthy_timeout` (String) How long a node may be NotReady or Unknown before it is unhealthy (default `30m`).

<a id="nestedatt--control_plane--health_check--remediation"></a>
### Nested Schema for `control_plane.health_check.remediation`

Optional:

- `enabled` (Boolean) Replace unhealthy machines. Off, the check still reports them.
- `max_in_flight` (Number) Machines replaced at once.
- `max_unhealthy` (Number) Replace none while more than this many are unhealthy.



<a id="nestedatt--control_plane--machines"></a>
### Nested Schema for `control_plane.machines`

Required:

- `mac` (String) MAC address of the interface the machine boots from: the Hardware's `agentID` and `instance.lookupID`, and the key of its network interface.

Optional:

- `arch` (String) CPU architecture (`amd64`, `arm64`): the install Task reads it from the Hardware.
- `bmc` (Attributes) Out-of-band management: the Hardware's `spec.bmc` (Tinkerbell v0.29's v1alpha2), with the credentials in a `<machine>-auth` Secret in its namespace. (see [below for nested schema](#nestedatt--control_plane--machines--bmc))
- `disk` (String) Install disk (`/dev/nvme0n1`).
- `ip` (String) Pinned IPv4 address, seeded with `network.nodes` when the Hardware is created. Unset, the machine takes one from the address pool.
- `ipxe_binary` (String) iPXE build smee offers this machine (`snp-x86_64.efi` where iPXE's own driver cannot take the NIC from the firmware).
- `variant` (String) Hardware variant label (`tinkerbell.org/variant`). On a pool machine it defaults to the pool's `variant`.

<a id="nestedatt--control_plane--machines--bmc"></a>
### Nested Schema for `control_plane.machines.bmc`

Required:

- `host` (String) BMC address.

Optional:

- `boot_mode` (String) Firmware boot mode: `UEFI` or `BIOS` (`Legacy` is BIOS), the Hardware's `platform.firmware`. Unset is UEFI.
- `credentials_version` (Number) Change it to send `password_wo` again.
- `insecure_tls` (Boolean) Accept the BMC's certificate without verifying it (`tls.verificationDisabled`). Unset or `false` leaves it to Rufio's `--rufio-verify-bmc-tls`, which does not verify by default.
- `password_wo` (String, Sensitive, [Write-only](https://developer.hashicorp.com/terraform/language/resources/ephemeral#write-only-arguments)) BMC password, write-only: never in a plan or a state, sent when the machine is created and again when `credentials_version` changes. Terraform 1.11 or later.
- `port` (Number) BMC port: the Redfish provider's (`providerOptions.redfish.port`), and Intel AMT's too with `intel_amt`.
- `protocol` (String) `redfish` (default: Redfish over gofish with basic auth) or `intel_amt`.
- `username` (String) BMC user. Without one no Secret is rendered.



<a id="nestedatt--control_plane--rollout"></a>
### Nested Schema for `control_plane.rollout`

Optional:

- `strategy` (String) `RollingUpdate` (default) or `OnDelete`.



<a id="nestedatt--stack"></a>
### Nested Schema for `stack`

Optional:

- `docker_kubeadm` (Attributes) Docker machines (CAPD) running kubeadm: for tests and development. (see [below for nested schema](#nestedatt--stack--docker_kubeadm))
- `tinkerbell_talos` (Attributes) Bare metal provisioned by Tinkerbell (CAPT), running Talos (CABPT, CACPPT). (see [below for nested schema](#nestedatt--stack--tinkerbell_talos))

<a id="nestedatt--stack--docker_kubeadm"></a>
### Nested Schema for `stack.docker_kubeadm`


<a id="nestedatt--stack--tinkerbell_talos"></a>
### Nested Schema for `stack.tinkerbell_talos`

Optional:

- `talos` (Attributes) The Talos every machine runs, unless its pool overrides the image or adds patches. (see [below for nested schema](#nestedatt--stack--tinkerbell_talos--talos))
- `tinkerbell` (Attributes) The Tinkerbell side of the stack. (see [below for nested schema](#nestedatt--stack--tinkerbell_talos--tinkerbell))

<a id="nestedatt--stack--tinkerbell_talos--talos"></a>
### Nested Schema for `stack.tinkerbell_talos.talos`

Optional:

- `config_patches` (List of String) Strategic merge patches of every machine's configuration, as YAML.
- `image` (Attributes) Image Factory schematic: extensions, kernel arguments, overlay, bootloader. (see [below for nested schema](#nestedatt--stack--tinkerbell_talos--talos--image))
- `version` (String) Talos version (`v1.13`).

<a id="nestedatt--stack--tinkerbell_talos--talos--image"></a>
### Nested Schema for `stack.tinkerbell_talos.talos.image`

Optional:

- `bootloader` (String) Bootloader (`sd-boot`, `grub`).
- `extensions` (List of String) System extensions (`siderolabs/iscsi-tools`).
- `extra_kernel_args` (List of String) Extra kernel arguments.
- `overlay` (Attributes) Board overlay. (see [below for nested schema](#nestedatt--stack--tinkerbell_talos--talos--image--overlay))

<a id="nestedatt--stack--tinkerbell_talos--talos--image--overlay"></a>
### Nested Schema for `stack.tinkerbell_talos.talos.image.overlay`

Required:

- `image` (String)
- `name` (String)




<a id="nestedatt--stack--tinkerbell_talos--tinkerbell"></a>
### Nested Schema for `stack.tinkerbell_talos.tinkerbell`

Optional:

- `actions` (Attributes) Where the install Task's action images come from. (see [below for nested schema](#nestedatt--stack--tinkerbell_talos--tinkerbell--actions))
- `address` (String) The address smee and the Tinkerbell services answer on.

<a id="nestedatt--stack--tinkerbell_talos--tinkerbell--actions"></a>
### Nested Schema for `stack.tinkerbell_talos.tinkerbell.actions`

Optional:

- `repository` (String) Image repository of the actions.
- `tag` (String) Tag of the actions.





<a id="nestedatt--addresses"></a>
### Nested Schema for `addresses`

Optional:

- `pool` (Attributes) An existing IPAM pool. (see [below for nested schema](#nestedatt--addresses--pool))
- `range` (Attributes) A range of node addresses, rendered as an `InClusterIPPool`. (see [below for nested schema](#nestedatt--addresses--range))

<a id="nestedatt--addresses--pool"></a>
### Nested Schema for `addresses.pool`

Required:

- `api_group` (String) The pool's API group.
- `kind` (String) The pool's kind.
- `name` (String) The pool's name.


<a id="nestedatt--addresses--range"></a>
### Nested Schema for `addresses.range`

Required:

- `end` (String) Last address.
- `start` (String) First address.



<a id="nestedatt--bootstrap"></a>
### Nested Schema for `bootstrap`

Optional:

- `coreos` (Attributes) A disposable Fedora CoreOS live node the cluster starts from: the stock live ISO, customized by the provider to run k3s from RAM, booted through `machine`'s BMC (or by hand with `boot.method = "manual"`). Nothing is written to its disk; after the pivot it is powered off. `tinkerbell_talos` only. (see [below for nested schema](#nestedatt--bootstrap--coreos))
- `on_failure` (String) What a failed create does. `resume` (default): the resource is saved at the phase reached and the next apply continues from there. `fail`: the apply fails, nothing is saved and the bootstrap is torn down. After the move a failure is always kept for the resume.

<a id="nestedatt--bootstrap--coreos"></a>
### Nested Schema for `bootstrap.coreos`

Required:

- `iso` (Attributes) The stock Fedora CoreOS live ISO (`fedora-coreos-<version>-live-iso.x86_64.iso`). (see [below for nested schema](#nestedatt--bootstrap--coreos--iso))
- `machine` (Attributes) The machine the live node boots on. It is not a control-plane machine: after the pivot, nothing provisions it. (see [below for nested schema](#nestedatt--bootstrap--coreos--machine))

Optional:

- `address` (String) Where the node's Kubernetes API answers (port 6443); also a SAN of its serving certificate. Defaults to the bootstrap machine's `network.ip_address`. The node takes its address from DHCP: reserve it for the machine's MAC address, or set it with `kernel_args` (`ip=<address>::<gateway>:<netmask>:<hostname>:<interface>:none`) or a NetworkManager keyfile in `ignition`.
- `boot` (Attributes) How the node is booted into the live image. (see [below for nested schema](#nestedatt--bootstrap--coreos--boot))
- `ignition` (String) An extra Ignition config (JSON, spec 3.x: `jsonencode(...)` or a Butane translation) merged over the provider's through `ignition.config.merge`: users and SSH keys for debugging, k3s auto-deploy manifests under `/var/lib/rancher/k3s/server/manifests` (see `workloads`), NetworkManager keyfiles, units. It is embedded in the ISO whole (the area holds 256 KiB compressed on Fedora CoreOS 44): fetch large files with `storage.files[].contents.source`.
- `k3s` (Attributes) The k3s server the node runs. (see [below for nested schema](#nestedatt--bootstrap--coreos--k3s))
- `kernel_args` (List of String) Extra kernel arguments, after `coreos.liveiso.fromram enforcing=0` (e.g. `ip=...` or `console=ttyS0,115200n8`).
- `serve` (Attributes) How a BMC fetches the customized ISO: an HTTP server (with range requests) on the machine running Terraform, up only while the node boots. A BMC that fetches virtual media over HTTP (Redfish) needs this or `upload = true`, not both; Intel AMT streams the local copy over storage redirection without either, and a manual boot uses neither. A create on another BMC with neither fails naming them. The ISO holds the cluster's CA keys: serve it on a network only the BMC reaches. (see [below for nested schema](#nestedatt--bootstrap--coreos--serve))
- `upload` (Boolean) Push the customized ISO to the BMC with Redfish `VirtualMedia.InsertMedia` (`TransferMethod = Upload`, a multipart POST to the CD virtual media) instead of serving it: the BMC never has to reach the machine running Terraform, and `serve` is not set (one of the two is, unless `boot.method = "manual"`). It uses the machine's `bmc` address and credentials (HTTP basic auth, https with the BMC's self-signed certificate accepted). An upload takes minutes on a slow BMC (about 2.7 MB/s on a NanoKVM, so 6 minutes for a live ISO); it gets 30 minutes, more for a larger image, and each attempt's `boot.timeout` starts after it; a retry boots the image the BMC still holds instead of uploading it again. The ISO holds the cluster's CA keys: it is ejected as soon as the node answers, and on BMCs that stage uploads (NanoKVM) `VirtualMedia.EjectMedia` deletes it. Intel AMT streams the local copy over storage redirection either way.
- `workloads` (Attributes List) Workloads the node starts itself: the releases its extra Ignition config installs as k3s `HelmChart` manifests (its Tinkerbell on host networking, a load balancer for its address). Each entry names a namespace and a label selector, `app.kubernetes.io/instance=<release>` for a Helm chart. The provider waits until every entry matches at least one ready Deployment, StatefulSet or DaemonSet before it applies the cluster objects, and in the handover, where it uninstalls `addons`, stops them: Deployments and StatefulSets are scaled to zero and DaemonSets given a node selector no node carries, then it waits until no pod matches. k3s runs Helm again only when a `HelmChart` changes, so nothing restarts them before the node is powered off. Use it for a stack the node brings up without the provider; `addons` for one the provider installs. (see [below for nested schema](#nestedatt--bootstrap--coreos--workloads))

<a id="nestedatt--bootstrap--coreos--iso"></a>
### Nested Schema for `bootstrap.coreos.iso`

Required:

- `url` (String) An `http(s)` URL, downloaded once into `<user cache dir>/terraform-provider-capi/iso/<sha256>.iso`, or a local path.

Optional:

- `output` (String) Also write the customized ISO to this path (mode 0600): the image to boot by hand with `boot.method = "manual"`, where it is required, or to inspect. It holds the cluster's CA keys.
- `sha256` (String) The image's SHA-256, in hex. Required for a URL; checked on download and on every cached copy, and for a local path when set.


<a id="nestedatt--bootstrap--coreos--machine"></a>
### Nested Schema for `bootstrap.coreos.machine`

Required:

- `mac` (String) MAC address of the interface the machine boots from: the Hardware's `agentID` and `instance.lookupID`, and the key of its network interface.
- `name` (String) Machine name: the Hardware's.

Optional:

- `arch` (String) CPU architecture (`amd64`, `arm64`): the install Task reads it from the Hardware.
- `bmc` (Attributes) Out-of-band management: the Hardware's `spec.bmc` (Tinkerbell v0.29's v1alpha2), with the credentials in a `<machine>-auth` Secret in its namespace. (see [below for nested schema](#nestedatt--bootstrap--coreos--machine--bmc))
- `disk` (String) Install disk (`/dev/nvme0n1`).
- `ip` (String) Pinned IPv4 address, seeded with `network.nodes` when the Hardware is created. Unset, the machine takes one from the address pool.
- `ipxe_binary` (String) iPXE build smee offers this machine (`snp-x86_64.efi` where iPXE's own driver cannot take the NIC from the firmware).
- `variant` (String) Hardware variant label (`tinkerbell.org/variant`). On a pool machine it defaults to the pool's `variant`.

<a id="nestedatt--bootstrap--coreos--machine--bmc"></a>
### Nested Schema for `bootstrap.coreos.machine.bmc`

Required:

- `host` (String) BMC address.

Optional:

- `boot_mode` (String) Firmware boot mode: `UEFI` or `BIOS` (`Legacy` is BIOS), the Hardware's `platform.firmware`. Unset is UEFI.
- `credentials_version` (Number) Change it to send `password_wo` again.
- `insecure_tls` (Boolean) Accept the BMC's certificate without verifying it (`tls.verificationDisabled`). Unset or `false` leaves it to Rufio's `--rufio-verify-bmc-tls`, which does not verify by default.
- `password_wo` (String, Sensitive, [Write-only](https://developer.hashicorp.com/terraform/language/resources/ephemeral#write-only-arguments)) BMC password, write-only: never in a plan or a state, sent when the machine is created and again when `credentials_version` changes. Terraform 1.11 or later.
- `port` (Number) BMC port: the Redfish provider's (`providerOptions.redfish.port`), and Intel AMT's too with `intel_amt`.
- `protocol` (String) `redfish` (default: Redfish over gofish with basic auth) or `intel_amt`.
- `username` (String) BMC user. Without one no Secret is rendered.



<a id="nestedatt--bootstrap--coreos--boot"></a>
### Nested Schema for `bootstrap.coreos.boot`

Optional:

- `attempts` (Number) Boot attempts before giving up, at least 1.
- `device` (String) Firmware boot target for attached virtual media: `cdrom` (default) or `usb`. Set `usb` for BMCs that expose virtual media as a USB device (many KVM-over-IP dongles such as NanoKVM), where a CD-ROM boot override never selects the media.
- `method` (String) `auto` or `virtual_media` attach the ISO through the BMC (Intel AMT storage redirection, or bmclib virtual media plus a one-shot boot override) and power the node on. `manual` drives no BMC: the node is booted by hand (a USB stick and a power button) and only waited for, and powered off by hand after the pivot.
- `timeout` (String) Per-attempt wait for the node to answer after a boot (a CoreOS node's Kubernetes API, a Kairos node's SSH), as a Go duration (e.g. `15m`).


<a id="nestedatt--bootstrap--coreos--k3s"></a>
### Nested Schema for `bootstrap.coreos.k3s`

Optional:

- `args` (List of String) Extra `k3s server` arguments, after the provider's own (`--disable=traefik --write-kubeconfig-mode=644 --snapshotter=native --tls-san=<address>`; the native snapshotter because the live root is overlayfs).
- `sha256` (String) SHA-256 of `url`, in hex; defaults to the pinned release's.
- `url` (String) The k3s binary, fetched and verified by Ignition at boot (it does not fit the ISO's embed area), so the node needs to reach it. Defaults to the pinned `v1.37.1+k3s1` amd64 release; set it together with `sha256`.


<a id="nestedatt--bootstrap--coreos--serve"></a>
### Nested Schema for `bootstrap.coreos.serve`

Required:

- `listen` (String) Address the server binds, e.g. `0.0.0.0:8087`.
- `url` (String) Base URL the BMC reaches the server at, e.g. `http://10.1.40.5:8087`; the ISO is `<url>/<name>-bootstrap.iso`.


<a id="nestedatt--bootstrap--coreos--workloads"></a>
### Nested Schema for `bootstrap.coreos.workloads`

Required:

- `namespace` (String) Namespace of the workloads.
- `selector` (String) Label selector of the workloads and their pods, e.g. `app.kubernetes.io/instance=tinkerbell`.




<a id="nestedatt--cni"></a>
### Nested Schema for `cni`

Optional:

- `cilium` (Attributes) Cilium, as a `HelmChartProxy` with the values the stack requires under `values`. (see [below for nested schema](#nestedatt--cni--cilium))

<a id="nestedatt--cni--cilium"></a>
### Nested Schema for `cni.cilium`

Required:

- `version` (String) Chart version.

Optional:

- `repository` (String) Chart repository. Default `https://helm.cilium.io/`.
- `values` (String) Values as YAML; a top-level key replaces the stack's.



<a id="nestedatt--management"></a>
### Nested Schema for `management`

Optional:

- `cluster` (Attributes) A `capi_cluster` that manages this one: `management = { cluster = capi_cluster.<management>.ref }`. Set it to `capi_cluster.<name>.ref`, or write `{ name, namespace, endpoint, ca_certificate, token }` for a cluster outside the configuration. Another cluster (its name or namespace) replaces this one; a change of its endpoint, CA certificate or token is applied in place. (see [below for nested schema](#nestedatt--management--cluster))

<a id="nestedatt--management--cluster"></a>
### Nested Schema for `management.cluster`

Required:

- `ca_certificate` (String) CA certificate (PEM) of that API endpoint.
- `endpoint` (String) API endpoint of the cluster that holds the Cluster's objects: the cluster itself when it manages itself, its management cluster otherwise.
- `name` (String) Name of the Cluster.
- `token` (String, Sensitive) Scoped ServiceAccount token on that cluster (`<namespace>/<name>-capi-token`), which `capi_cluster` creates; deleting the Secret revokes it and applying `capi_cluster` creates it again.

Optional:

- `namespace` (String) Namespace of the Cluster. Default `default`.



<a id="nestedatt--manifests"></a>
### Nested Schema for `manifests`

Optional:

- `management` (List of String) YAML or JSON documents (several per element allowed).
- `secrets` (List of String, Sensitive) Documents whose content is sensitive, applied ahead of `management`.


<a id="nestedatt--network"></a>
### Nested Schema for `network`

Optional:

- `endpoint` (Attributes) The control plane's endpoint (a VIP on bare metal). (see [below for nested schema](#nestedatt--network--endpoint))
- `nodes` (Attributes) What a new machine's Hardware is seeded with: the prefix and gateway of a pinned address, nameservers, routes. Create-only per machine: an existing Hardware is never re-seeded. (see [below for nested schema](#nestedatt--network--nodes))
- `pods` (List of String) Pod CIDR blocks.
- `services` (List of String) Service CIDR blocks.

<a id="nestedatt--network--endpoint"></a>
### Nested Schema for `network.endpoint`

Required:

- `host` (String) Host or address.

Optional:

- `port` (Number) Port. Default the stack's.


<a id="nestedatt--network--nodes"></a>
### Nested Schema for `network.nodes`

Optional:

- `gateway` (String) Default gateway.
- `nameservers` (List of String) Nameservers.
- `prefix` (Number) Prefix length of the node network.
- `routes` (Attributes List) Classless static routes. (see [below for nested schema](#nestedatt--network--nodes--routes))

<a id="nestedatt--network--nodes--routes"></a>
### Nested Schema for `network.nodes.routes`

Required:

- `destination` (String) Destination CIDR.
- `gateway` (String) Router.




<a id="nestedatt--providers"></a>
### Nested Schema for `providers`

Optional:

- `addon` (Attributes Map) Addon providers. Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`, an added entry is installed, and a removed entry is deleted from the management cluster (`clusterctl delete`, keeping its CRDs). (see [below for nested schema](#nestedatt--providers--addon))
- `bootstrap` (Attributes Map) Bootstrap providers. Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`, an added entry is installed, and a removed entry is deleted from the management cluster (`clusterctl delete`, keeping its CRDs). (see [below for nested schema](#nestedatt--providers--bootstrap))
- `control_plane` (Attributes Map) Control-plane providers. Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`, an added entry is installed, and a removed entry is deleted from the management cluster (`clusterctl delete`, keeping its CRDs). (see [below for nested schema](#nestedatt--providers--control_plane))
- `core` (Attributes Map) The core provider (`cluster-api`). Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`; removing the entry only stops pinning the version. (see [below for nested schema](#nestedatt--providers--core))
- `infrastructure` (Attributes Map) Infrastructure providers. Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`, an added entry is installed, and a removed entry is deleted from the management cluster (`clusterctl delete`, keeping its CRDs). (see [below for nested schema](#nestedatt--providers--infrastructure))
- `installer` (String) What installs, upgrades and removes the providers on a running management cluster. `clusterctl` (the default): clusterctl init, upgrade apply and delete. `operator`: each entry becomes a Cluster API Operator provider object (`CoreProvider`, `BootstrapProvider`, ...: `operator.cluster.x-k8s.io/v1alpha2`) in the entry's `namespace` (default `capi-system` for the core provider, `<name>-<type>-system` for the others, the operator chart's convention), applied with server-side apply; the operator installs it and the apply waits until it reports the entry's version installed and `Ready`. The operator must already run on the cluster. `config_variables` and `secret_config_variables` go to a `<name>-<type>-variables` Secret (`configSecret`), `additional_manifests` to a ConfigMap (`additionalManifests`); clusterctl's global variables are not passed, so set feature gates through `manager.feature_gates`. A removed `ipam` or `addon` entry deletes its object, and the operator removes the provider. An imported cluster whose providers the operator runs adopts their objects on the first apply: an entry matching its object changes nothing. A create (or the resume of one) of a cluster that hosts itself installs with clusterctl and does not take `operator` yet. Changing the installer of a cluster whose providers are already listed is refused.
- `ipam` (Attributes Map) IPAM providers. Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`, an added entry is installed, and a removed entry is deleted from the management cluster (`clusterctl delete`, keeping its CRDs). (see [below for nested schema](#nestedatt--providers--ipam))

<a id="nestedatt--providers--addon"></a>
### Nested Schema for `providers.addon`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--providers--addon--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--providers--addon--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--providers--addon--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--providers--addon--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--providers--addon--deployment"></a>
### Nested Schema for `providers.addon.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--providers--addon--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--providers--addon--deployment--containers"></a>
### Nested Schema for `providers.addon.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--providers--addon--fetch_config"></a>
### Nested Schema for `providers.addon.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--providers--addon--manager"></a>
### Nested Schema for `providers.addon.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--providers--addon--patches"></a>
### Nested Schema for `providers.addon.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--providers--addon--patches--target))

<a id="nestedatt--providers--addon--patches--target"></a>
### Nested Schema for `providers.addon.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--providers--bootstrap"></a>
### Nested Schema for `providers.bootstrap`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--providers--bootstrap--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--providers--bootstrap--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--providers--bootstrap--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--providers--bootstrap--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--providers--bootstrap--deployment"></a>
### Nested Schema for `providers.bootstrap.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--providers--bootstrap--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--providers--bootstrap--deployment--containers"></a>
### Nested Schema for `providers.bootstrap.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--providers--bootstrap--fetch_config"></a>
### Nested Schema for `providers.bootstrap.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--providers--bootstrap--manager"></a>
### Nested Schema for `providers.bootstrap.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--providers--bootstrap--patches"></a>
### Nested Schema for `providers.bootstrap.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--providers--bootstrap--patches--target))

<a id="nestedatt--providers--bootstrap--patches--target"></a>
### Nested Schema for `providers.bootstrap.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--providers--control_plane"></a>
### Nested Schema for `providers.control_plane`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--providers--control_plane--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--providers--control_plane--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--providers--control_plane--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--providers--control_plane--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--providers--control_plane--deployment"></a>
### Nested Schema for `providers.control_plane.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--providers--control_plane--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--providers--control_plane--deployment--containers"></a>
### Nested Schema for `providers.control_plane.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--providers--control_plane--fetch_config"></a>
### Nested Schema for `providers.control_plane.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--providers--control_plane--manager"></a>
### Nested Schema for `providers.control_plane.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--providers--control_plane--patches"></a>
### Nested Schema for `providers.control_plane.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--providers--control_plane--patches--target))

<a id="nestedatt--providers--control_plane--patches--target"></a>
### Nested Schema for `providers.control_plane.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--providers--core"></a>
### Nested Schema for `providers.core`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--providers--core--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--providers--core--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--providers--core--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--providers--core--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--providers--core--deployment"></a>
### Nested Schema for `providers.core.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--providers--core--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--providers--core--deployment--containers"></a>
### Nested Schema for `providers.core.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--providers--core--fetch_config"></a>
### Nested Schema for `providers.core.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--providers--core--manager"></a>
### Nested Schema for `providers.core.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--providers--core--patches"></a>
### Nested Schema for `providers.core.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--providers--core--patches--target))

<a id="nestedatt--providers--core--patches--target"></a>
### Nested Schema for `providers.core.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--providers--infrastructure"></a>
### Nested Schema for `providers.infrastructure`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--providers--infrastructure--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--providers--infrastructure--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--providers--infrastructure--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--providers--infrastructure--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--providers--infrastructure--deployment"></a>
### Nested Schema for `providers.infrastructure.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--providers--infrastructure--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--providers--infrastructure--deployment--containers"></a>
### Nested Schema for `providers.infrastructure.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--providers--infrastructure--fetch_config"></a>
### Nested Schema for `providers.infrastructure.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--providers--infrastructure--manager"></a>
### Nested Schema for `providers.infrastructure.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--providers--infrastructure--patches"></a>
### Nested Schema for `providers.infrastructure.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--providers--infrastructure--patches--target))

<a id="nestedatt--providers--infrastructure--patches--target"></a>
### Nested Schema for `providers.infrastructure.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--providers--ipam"></a>
### Nested Schema for `providers.ipam`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--providers--ipam--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--providers--ipam--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--providers--ipam--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--providers--ipam--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--providers--ipam--deployment"></a>
### Nested Schema for `providers.ipam.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--providers--ipam--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--providers--ipam--deployment--containers"></a>
### Nested Schema for `providers.ipam.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--providers--ipam--fetch_config"></a>
### Nested Schema for `providers.ipam.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--providers--ipam--manager"></a>
### Nested Schema for `providers.ipam.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--providers--ipam--patches"></a>
### Nested Schema for `providers.ipam.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--providers--ipam--patches--target))

<a id="nestedatt--providers--ipam--patches--target"></a>
### Nested Schema for `providers.ipam.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.





<a id="nestedatt--timeouts"></a>
### Nested Schema for `timeouts`

Optional:

- `create` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours).
- `delete` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours). Setting a timeout for a Delete operation is only applicable if changes are saved into state before the destroy operation occurs.
- `update` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours).


<a id="nestedatt--ref"></a>
### Nested Schema for `ref`

Read-Only:

- `ca_certificate` (String) CA certificate (PEM) of that API endpoint.
- `endpoint` (String) API endpoint of the cluster that holds the Cluster's objects: the cluster itself when it manages itself, its management cluster otherwise.
- `name` (String) Name of the Cluster.
- `namespace` (String) Namespace of the Cluster. Default `default`.
- `token` (String, Sensitive) Scoped ServiceAccount token on that cluster (`<namespace>/<name>-capi-token`), which `capi_cluster` creates; deleting the Secret revokes it and applying `capi_cluster` creates it again.

## Import

Import is supported using the following syntax:

In Terraform v1.12.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `identity` attribute, for example:

```terraform
import {
  to = capi_cluster.example
  identity = {
    namespace = "capi-system"
    name      = "my-cluster"
  }
}
```

<!-- schema generated by tfplugindocs -->
### Identity Schema

#### Required

- `name` (String) Name of the object.

#### Optional

- `namespace` (String) Namespace of the object. Default `default`.

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import) can be used, for example:

```shell
#!/bin/bash
# [namespace/]name[@<context>] on the cluster the kubeconfig context names
# (KUBE_CONFIG_PATH, else ~/.kube/config; no suffix: its current context).
# The import reads the stack's inputs, kubernetes_version, network, the
# address pool and the control plane's machines (without their BMC
# passwords) from the live objects, recording the live template names, so
# the configuration that describes the cluster plans no change to them. A
# template that would re-render differently fails the import: adopting it
# would roll machines. The first apply afterwards takes the fields this
# provider sets over from the tools that applied them, and creates the
# cluster's scoped token.
terraform import capi_cluster.example my-cluster
terraform import capi_cluster.example tinkerbell/talos@admin@talos
```
