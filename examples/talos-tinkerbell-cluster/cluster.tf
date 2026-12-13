# The cluster: the root every other resource builds from. capi_cluster v7
# (docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md) takes
# the tinkerbell_talos stack's typed inputs and renders the ClusterClass, its
# variables and patches, the control plane's templates, the install Task, the
# control planes' Hardware and BMC Secrets, and the topology Cluster. Nothing
# here names a Cluster API object.
#
# talos holds its own Cluster object, so the cluster is self-hosted: no
# management connection. It is imported (import.tf) and reached through its
# own credentials afterwards. With var.bootstrap it is stood up through a
# disposable Fedora CoreOS node instead and pivots into itself (bootstrap.tf).
resource "capi_cluster" "this" {
  name               = var.cluster_name
  namespace          = var.namespace
  kubernetes_version = local.kubernetes_version

  stack = {
    tinkerbell_talos = {
      # The Talos version, the control planes' Image Factory schematic and
      # their machine configuration (talos.tf) with the BGP documents
      # (bgp.tf): the control planes answer for the API VIP and Cilium peers
      # from them. The stack carries them as class variables, so a change goes
      # in place through CABPT and CACPPT instead of renaming a template.
      talos = {
        version        = local.talos_version
        image          = var.image_factory
        config_patches = concat(local.control_plane_patches, local.bgp_patches)
      }
      # The install Task every machine runs takes the actions from here, and
      # the bootstrap checks tinkerbell_ip against its own address.
      tinkerbell = { address = var.tinkerbell_ip, actions = var.actions }
    }
  }

  # The endpoint, pod and service ranges replace the cluster; nodes renders
  # each new machine's network seed: smee runs as a ProxyDHCP server beside
  # the router, so the install Task writes it into the node's platform network
  # configuration. The VIP route rides option 121 and the default route
  # option 3 only (a 0.0.0.0/0 entry here as well gave every node two default
  # routes, 2026-11).
  network = {
    endpoint = { host = var.virtual_ip, port = 6443 }
    pods     = [var.pod_cidr]
    services = [var.service_cidr]
    nodes = {
      prefix      = local.node_prefix
      gateway     = var.gateway_ip
      nameservers = coalesce(var.nameservers, [var.gateway_ip, "1.1.1.1"])
      routes      = [{ destination = "${var.virtual_ip}/32", gateway = var.gateway_ip }]
    }
  }

  # Every machine draws its address from the UniFi-backed pool (ipam.tf);
  # a machine with an ip keeps it through the pool's preAllocations.
  addresses = {
    pool = { api_group = "unifi.ipam.cluster.x-k8s.io", kind = "IPPool", name = local.ip_pool_name }
  }

  # Cilium through the stack when var.cilium is set (cilium.tf). On talos
  # cluster-bootstrap's core module installs it, so this stays null; a pivot
  # needs it, since no node is Ready before a CNI runs.
  cni = local.cni

  # replicas follows the machines. The control planes are checked but never
  # remediated automatically: a remediation re-images the board, the control
  # planes hold local-path volumes, and etcd keeps quorum with one of three
  # down, so a failed one waits for a human. The other health-check and
  # deletion bounds are the stack's defaults, which are talos's values.
  control_plane = {
    machines     = local.control_plane_machines
    rollout      = { strategy = var.rollout_strategy }
    health_check = { remediation = { enabled = false } }
  }

  # Pivot mode: the providers clusterctl installs, and the live node the
  # cluster pivots from (bootstrap.tf). Both null for an imported cluster:
  # talos's providers stay with Cluster API Operator, and bootstrap only
  # matters at create.
  providers = local.capi_providers
  bootstrap = local.coreos_bootstrap

  # Environment objects the cluster needs before its machines: the IPAM
  # instance and pool every machine draws from (ipam.tf), and in pivot mode
  # the cluster's own Tinkerbell. Owned for the cluster's life: an edited
  # object is re-applied, a removed one deleted. The UniFi API key is a
  # sensitive manifest, applied first and kept out of plans; the BMC
  # credentials go with the machines.
  manifests = {
    management = [for o in concat([local.unifi_instance, local.ip_pool], local.pivot_manifests) : yamlencode(o) if o != null]
    secrets    = [yamlencode(local.unifi_credentials)]
  }

  # Bare-metal provisioning: imaging and the first boot take a while.
  timeouts = { create = local.pivot ? "3h" : "90m", update = "90m" }

  # A plan that would destroy or replace the cluster is an error: talos runs
  # its own controllers, and destroying it would delete its own Machines.
  # Apply false before a deliberate destroy; a removed block with destroy =
  # false stops managing it without deleting anything.
  deletion_protection = true

  # The rules a cloud API would enforce are the provider's (ValidateConfig,
  # design §5.5): a CNI for a pivot, the bootstrap machine's BMC and ISO
  # delivery, the bootstrap address against tinkerbell_ip. These stay here:
  # the node range is the example's IPPool, which the provider does not read,
  # and BGP is the example's Talos configuration.
  lifecycle {
    precondition {
      condition     = !local.pivot || local.bootstrap_machine != null
      error_message = "bootstrap.machine must name a node of control_plane_nodes or worker_nodes: its BMC boots the live ISO."
    }
    precondition {
      condition     = length(local.unpooled_workers) == 0
      error_message = "Every worker node needs a worker_deployments entry for its variant: a node pool renders its machines' Hardware, so a worker outside every pool would have none. Unclaimed: ${join(", ", local.unpooled_workers)}."
    }
    precondition {
      condition = alltrue([
        for node in local.pinned_nodes :
        local.ipv4_int[node.interfaces[0].ip] >= local.ipv4_int[var.node_ip_range.start] &&
        local.ipv4_int[node.interfaces[0].ip] <= local.ipv4_int[var.node_ip_range.end]
      ])
      error_message = "Every pinned node IP must fall inside node_ip_range: the IPAM provider refuses a preAllocation outside the pool's subnets, and the machine would never get an address."
    }
    precondition {
      condition     = !var.bgp.enabled || !local.vip_in_node_pool
      error_message = "virtual_ip lies inside node_ip_range: the IPAM pool could hand the API VIP to a node."
    }
    precondition {
      condition     = !var.bgp.enabled || local.bgp_router_ids_unique
      error_message = "Every control-plane address, and with an unpinned control plane every pool address, must sort below virtual_ip. Talos takes the fabric instance's router-id from the lowest IPv4 across its advertised links; above the VIP every control plane would share the VIP as its id, and each bind or withdraw would reset the sessions."
    }
    precondition {
      condition     = !var.bgp.enabled || (length(var.node_networks) > 0 && !anytrue(values(local.vip_in_node_networks)))
      error_message = "With bgp.enabled, node_networks must name the node network and must not contain virtual_ip: etcd is pinned to it so it never advertises from the VIP link."
    }
    precondition {
      condition     = !var.bgp.enabled || !anytrue(values(local.vip_in_lb_pools))
      error_message = "virtual_ip lies inside one of bgp.service_lb_cidrs: a Service could claim it, and two speakers would advertise the same /32."
    }
  }
}

# One node pool per worker group, each under its own field manager: its
# worker class in the ClusterClass, its topology entry, its templates, its
# machines' Hardware and BMC Secrets, and its health check. A pool is added,
# changed or removed without touching capi_cluster.
resource "capi_node_pool" "worker" {
  for_each = local.pools

  cluster = capi_cluster.this.ref

  # The topology entry and MachineDeployment are named with hyphens; talos's
  # worker classes keep the underscores, and renaming a class would replace
  # its MachineDeployment.
  name  = replace(each.key, "_", "-")
  class = each.key

  # The boards the worker class selects: role worker and the pool's variant,
  # plus auto-discovered boards without a role when allow_discovered is set.
  variant          = each.value.variant
  allow_discovered = each.value.allow_discovered
  machines         = each.value.machines

  # The pool's schematic and worker configuration, carried as overrides of
  # the class variables on its topology entry.
  talos = { image = each.value.image, config_patches = each.value.config_patches }

  # The autoscaler owns the count when enabled: the pool writes the min/max
  # annotations and leaves replicas out.
  replicas    = each.value.autoscaling == null ? each.value.replicas : null
  autoscaling = each.value.autoscaling

  # One machine at a time: no spare boards to surge onto.
  rollout = var.rollout_strategy == "RollingUpdate" ? { strategy = "RollingUpdate", max_surge = 0, max_unavailable = 1 } : { strategy = "OnDelete", max_surge = null, max_unavailable = null }

  timeouts = { create = "60m", update = "60m", delete = "60m" }
}
