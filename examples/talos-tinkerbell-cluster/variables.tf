variable "actions" {
  description = "Registry and tag of the sidero-community actions (taloscmdline, talosmeta) the install Task runs after image2disk. The SHA is pinned so the rendered Task is reproducible; talosmeta at cc07c6e reads Tinkerbell v0.29's v1alpha2 Hardware (integer prefix, ipam.vlanID), which earlier builds cannot parse."
  type = object({
    repository = optional(string, "ghcr.io/sidero-community/actions")
    tag        = optional(string, "cc07c6e48b97d1fe4b3ae106875df4046d10d10f")
  })
  default  = {}
  nullable = false
}

variable "cluster_name" {
  description = "Name of the Cluster, its ClusterClass and the prefix of every template revision."
  type        = string
  nullable    = false
}

variable "namespace" {
  description = "Namespace of the Cluster, its templates, Hardware and IPAM objects. CAPT looks for Hardware here and the IPAM claim's poolRef carries no namespace, so everything shares it."
  type        = string
  nullable    = false
}

# Same shape as modules/cluster in cluster-bootstrap, so callers pass the same
# values. Each node becomes a machine of capi_cluster's control_plane or of a
# capi_node_pool (locals.tf); the primary interface's `ip` pins its address
# and `ipxe_binary` picks the iPXE build smee offers, where iPXE's own driver
# cannot take the NIC from the firmware (the X550: snp-x86_64.efi).
variable "control_plane_nodes" {
  description = "Control-plane machines. In pivot mode the first one is the seed the bootstrap node installs."
  type = list(object({
    name         = string
    machine_type = string
    arch         = string
    interfaces = list(object({
      mac         = string
      ip          = optional(string)
      ipxe_binary = optional(string)
    }))
    disks = list(object({
      device = string
    }))
    bmc = object({
      host         = string
      port         = number
      insecure_tls = optional(bool, false)
      boot_mode    = optional(string, "UEFI")
      # intelAMT selects the Intel AMT protocol (locals.tf); the provider
      # renders the rest.
      provider_options = optional(object({
        preferredOrder = optional(list(string))
        intelAMT = optional(object({
          port       = number
          hostScheme = optional(string, "http")
        }))
        rpc = optional(object({
          consumerURL = string
          request     = object({ staticHeaders = map(list(string)) })
        }))
      }))
      auth = optional(object({
        username = string
        password = string
      }))
    })
    operating_system_lookup_key = optional(string)
  }))
  nullable = false
}

variable "worker_nodes" {
  description = "Worker machines, same shape as control_plane_nodes. Their count per variant is a deployment's default replica count."
  type = list(object({
    name         = string
    machine_type = string
    arch         = string
    interfaces = list(object({
      mac         = string
      ip          = optional(string)
      ipxe_binary = optional(string)
    }))
    disks = list(object({
      device = string
    }))
    bmc = object({
      host         = string
      port         = number
      insecure_tls = optional(bool, false)
      boot_mode    = optional(string, "UEFI")
      # intelAMT selects the Intel AMT protocol (locals.tf); the provider
      # renders the rest.
      provider_options = optional(object({
        preferredOrder = optional(list(string))
        intelAMT = optional(object({
          port       = number
          hostScheme = optional(string, "http")
        }))
        rpc = optional(object({
          consumerURL = string
          request     = object({ staticHeaders = map(list(string)) })
        }))
      }))
      auth = optional(object({
        username = string
        password = string
      }))
    })
    operating_system_lookup_key = optional(string)
  }))
  default  = []
  nullable = false
}

variable "gateway_ip" {
  description = "Gateway of the node network."
  type        = string
  nullable    = false
}

variable "netmask" {
  description = "Netmask of the node network, dotted decimal."
  type        = string
  default     = "255.255.0.0"
  nullable    = false
}

variable "nameservers" {
  description = "DNS servers seeded into each new Hardware's IPAM block, which the install Task writes into the node's network configuration. Default: gateway_ip, then 1.1.1.1."
  type        = list(string)
  default     = null
}

variable "node_ip_range" {
  description = "Inclusive range the IPAM pool hands to nodes; every pinned node IP must fall inside it."
  type = object({
    start = string
    end   = string
  })
  nullable = false
}

variable "virtual_ip" {
  description = <<-EOT
    The cluster endpoint (Cluster.spec.controlPlaneEndpoint.host). With
    bgp.enabled it is also the API anycast address: every control plane whose
    apiserver answers /readyz binds it and originates it to the router, so the
    endpoint answers from the first control plane on, before Cilium or any
    LoadBalancer Service exists. Talos adds the endpoint to the apiserver
    certificate itself.
  EOT
  type        = string
  nullable    = false
}

variable "node_networks" {
  description = "CIDRs of the node network (cluster-bootstrap's `networks`). With bgp.enabled etcd advertises only from these, because the VIP and veth links add node addresses it must not pick. Must not contain virtual_ip."
  type        = list(string)
  default     = []
  nullable    = false
}

variable "bgp" {
  description = <<-EOT
    Talos native BGP (1.14) on the control planes, as cluster-bootstrap's
    config-patches module renders it. The Talos `fabric` instance peers with the
    router (`upstream_address`, default gateway_ip) and originates
    `virtual_ip` while talos-vip-watcher holds it. Cilium peers with a
    VRF-bound `workload` instance on its own node over a veth pair, and the
    fabric re-originates what Cilium advertises: the pod and service CIDRs plus
    `service_lb_cidrs`.

    ASNs: `upstream_asn` is the router's, `local_asn` the fabric's (what the
    router's peer group expects), `workload_asn` and `cilium_asn` the two ends
    of the veth session. All four must differ.

    `cilium_peering` also delivers Cilium's side (CiliumBGPClusterConfig,
    CiliumBGPPeerConfig, CiliumBGPAdvertisement, and with
    `load_balancer_cidrs` the CiliumLoadBalancerIPPool `ip-pool`) to the
    cluster as a helm release (bgp.tf). Leave it off where something else
    owns those objects; cluster-bootstrap's base chart renders them on talos.

    `load_balancer_cidrs` are the blocks Cilium hands to LoadBalancer
    Services. Each must lie inside one of `service_lb_cidrs`, or the fabric
    never re-originates the addresses Cilium allocates from it. A pool can be
    narrower than what the fabric carries: on talos the public /29 is
    re-originated but kept out of the general pool, and the public Gateway's
    own /32 pool holds it.

    Do not also pass the BGP documents in extra_patches: Talos appends
    lists when it merges two patches of one document, so neighbours, addresses
    and the watcher's args would be doubled.
  EOT
  type = object({
    enabled              = optional(bool, true)
    upstream_address     = optional(string)
    upstream_asn         = optional(number, 65000)
    local_asn            = optional(number, 65001)
    workload_asn         = optional(number, 4200000002)
    cilium_asn           = optional(number, 4200000003)
    hold_time            = optional(string, "90s")
    service_lb_cidrs     = optional(list(string), [])
    upstream_link        = optional(string, "eth0")
    vip_watcher_image    = optional(string, "ghcr.io/sidero-community/talos-vip-watcher:sha-ae905f0@sha256:a2a5595e68c036bdca9c9b87e9c6ad835cdec85daf578d1d0cc56e3686b75932")
    vip_watcher_interval = optional(string, "2s")
    workload_router_id   = optional(string, "169.254.0.1")
    vip_link_name        = optional(string, "vip-api")
    veth_name            = optional(string, "veth-workload")
    veth_peer_name       = optional(string, "veth-router")
    veth_prefix          = optional(string, "fda1:b2c3:d4e5:1::/127")
    vrf_name             = optional(string, "vrf-workload")
    vrf_table            = optional(number, 88)
    fabric_instance      = optional(string, "fabric")
    workload_instance    = optional(string, "workload")
    cilium_peering       = optional(bool, false)
    advertisement_labels = optional(map(string), { advertise = "bgp" })
    load_balancer_cidrs  = optional(list(string), [])
  })
  default  = {}
  nullable = false

  validation {
    condition     = length(distinct([var.bgp.upstream_asn, var.bgp.local_asn, var.bgp.workload_asn, var.bgp.cilium_asn])) == 4
    error_message = "bgp.upstream_asn, local_asn, workload_asn and cilium_asn must all differ."
  }

  # Containment by masking the block's base to each CIDR's length; try()
  # stands in for a short-circuit, since a mixed-family pair has no common
  # prefix length.
  validation {
    condition = alltrue([
      for block in var.bgp.load_balancer_cidrs : anytrue([
        for cidr in var.bgp.service_lb_cidrs : try(
          tonumber(split("/", block)[1]) >= tonumber(split("/", cidr)[1]) &&
          cidrsubnet("${cidrhost(block, 0)}/${split("/", cidr)[1]}", 0, 0) == cidrsubnet(cidr, 0, 0),
          false
        )
      ])
    ])
    error_message = "Every bgp.load_balancer_cidrs block must lie inside one of bgp.service_lb_cidrs: the fabric re-originates only those, so an address Cilium allocates outside them is never reachable."
  }
}

variable "cilium" {
  description = <<-EOT
    Installs Cilium as the stack's CNI (capi_cluster's cni) when set. A pivot
    needs it. Leave it null where something else installs Cilium;
    cluster-bootstrap's core module does on talos.

    The stack adds what Talos needs: no kube-proxy, the API through KubePrism
    (localhost:7445), cgroups already mounted, and the agent's capabilities.
    This module adds a cluster-pool IPAM over pod_cidr, the prefix the fabric
    re-originates, and the BGP control plane when bgp.enabled (cilium.tf). The
    Talos side is in the machine configuration (talos.tf): kube-proxy off and
    the generated Flannel removed.

    `values` is merged over this module's values by top-level key: a key given
    here replaces the module's whole value for it (set `ipam`, and the pod pool
    with it is yours to restate). `version` must be a published chart tag;
    quay keeps only recent patch releases. talos runs 1.20.2.
  EOT
  type = object({
    version    = string
    repository = optional(string, "oci://quay.io/cilium/charts")
    values     = optional(any, {})
  })
  default = null
}

variable "pod_cidr" {
  description = "Pod CIDR."
  type        = string
  nullable    = false
}

variable "service_cidr" {
  description = "Service CIDR."
  type        = string
  nullable    = false
}

variable "tinkerbell_ip" {
  description = "IP of the Tinkerbell stack, which the bootstrap node holds in pivot mode and the cluster's own Tinkerbell takes after it."
  type        = string
  nullable    = false
}

variable "kubernetes_version" {
  description = "Kubernetes version of the cluster, with or without the v prefix."
  type        = string
  nullable    = false
}

variable "talos_version" {
  description = "Talos version every TalosConfig is generated for (vX.Y or vX.Y.Z). CAPT only resolves Image Factory schematics when the bootstrap config carries a full vX.Y.Z."
  type        = string
  nullable    = false

  validation {
    condition     = can(regex("^v?[0-9]+\\.[0-9]+(\\.[0-9]+)?$", var.talos_version))
    error_message = "talos_version must be pinned (vX.Y or vX.Y.Z); CABPT and CACPPT would otherwise pick their own default."
  }
}

variable "image_factory" {
  description = "Image Factory customization of the control-plane machines (TalosControlPlane controlPlaneConfig.controlplane.imageFactory). CABPT registers it, records the schematic in each TalosConfig's status.imageFactory and renders machine.install.image from it; the install Task writes that installer's disk image."
  type = object({
    extensions        = optional(list(string), [])
    extra_kernel_args = optional(list(string), [])
    overlay = optional(object({
      name  = string
      image = string
    }))
    bootloader = optional(string)
  })
  nullable = false

  validation {
    condition     = var.image_factory.bootloader == null || contains(["auto", "dual-boot", "grub", "sd-boot"], var.image_factory.bootloader)
    error_message = "image_factory.bootloader must be one of auto, dual-boot, grub or sd-boot."
  }
}

variable "worker_deployments" {
  description = <<-EOT
    Worker node groups, keyed by name. Each entry is one capi_node_pool: a
    worker class of the ClusterClass, a topology entry, and the worker nodes
    of its variant as its machines. `variant` (default: the key) is the
    tinkerbell.org/variant Hardware label its machines claim; every worker
    node's variant needs an entry. `allow_discovered` also admits
    auto-discovered boards without a role.
    `image_factory` is the group's Image Factory customization (CABPT's
    imageFactory). The group's machines get the worker configuration
    (talos.tf) followed by `extra_patches`, its own YAML documents (a
    variant's kernel modules or links, say). `replicas` defaults to the worker nodes
    of the variant; with `autoscaling.enabled` the cluster autoscaler owns the
    count. Every group installs with the stack's install Task.
  EOT
  type = map(object({
    variant          = optional(string)
    allow_discovered = optional(bool, false)
    replicas         = optional(number)
    image_factory = object({
      extensions        = optional(list(string), [])
      extra_kernel_args = optional(list(string), [])
      overlay = optional(object({
        name  = string
        image = string
      }))
      bootloader = optional(string)
    })
    extra_patches = optional(list(string), [])
    autoscaling = optional(object({
      enabled  = optional(bool, false)
      min_size = optional(number, 1)
      max_size = optional(number)
    }), {})
  }))
  default  = {}
  nullable = false

  validation {
    condition = alltrue([
      for name, d in var.worker_deployments :
      contains(["amd64", "amd64_amd", "amd64_intel", "arm64", "arm64_rpi_5", "arm64_rpi_generic"], coalesce(d.variant, name))
    ])
    error_message = "worker_deployments[*].variant (or the key) must be an Image Factory schematic variant: amd64, amd64_amd, amd64_intel, arm64, arm64_rpi_5 or arm64_rpi_generic."
  }

  validation {
    condition = alltrue([
      for name, d in var.worker_deployments :
      d.image_factory.bootloader == null || contains(["auto", "dual-boot", "grub", "sd-boot"], d.image_factory.bootloader)
    ])
    error_message = "worker_deployments[*].image_factory.bootloader must be one of auto, dual-boot, grub or sd-boot."
  }
}

variable "unifi" {
  description = "UniFi controller the IPAM provider reserves node addresses on."
  type = object({
    api_url        = string
    site           = optional(string, "default")
    allow_insecure = optional(bool, false)
  })
  nullable = false
}

variable "unifi_api_key" {
  description = "API key the IPAM provider authenticates to the UniFi controller with."
  type        = string
  nullable    = false
  sensitive   = true
}

variable "management" {
  description = "The kubeconfig file and context the imports connect through (import.tf): talos's own admin context. Only the import uses it; afterwards capi_cluster reaches the cluster through the root credential the import captured, and every other resource through capi_cluster.this.ref."
  type = object({
    config_path    = string
    config_context = optional(string)
  })
  default = { config_path = "~/.kube/config" }
}

variable "rollout_strategy" {
  description = "How CAPI brings machines to changed templates, for the control plane and every node group: RollingUpdate (CABPT's in-place update extension absorbs config changes; a change it declines re-images) or OnDelete (no running machine is touched until it is deleted)."
  type        = string
  default     = "RollingUpdate"
  nullable    = false

  validation {
    condition     = contains(["RollingUpdate", "OnDelete"], var.rollout_strategy)
    error_message = "rollout_strategy must be RollingUpdate or OnDelete."
  }
}

variable "bmc_credentials_version" {
  description = "Version of the BMC credentials in control_plane_nodes and worker_nodes. The passwords are write-only: in no plan or state, sent when a machine is created and again whenever this changes. Bump it after changing a password."
  type        = number
  default     = 1
  nullable    = false
}
