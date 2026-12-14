# Nodes
locals {
  # Every node of either role, keyed by its name, which is also the Hardware's.
  # CAPT names a machine's IPAddressClaim "<hardware>-<pool>", so the same key
  # pins the node's address in the IPPool (ipam.tf).
  nodes = { for node in concat(var.control_plane_nodes, var.worker_nodes) : node.name => node }

  # The tinkerbell.org/variant label: the Image Factory variant the node runs,
  # which each pool's worker class selects boards by.
  node_variants = { for name, node in local.nodes : name => coalesce(node.operating_system_lookup_key, node.arch) }

  # Nodes with an address on their primary interface; the rest draw one from
  # the pool when claimed.
  pinned_nodes = { for name, node in local.nodes : name => node if node.interfaces[0].ip != null }

  # Each node as a machine of capi_cluster's control_plane or of a
  # capi_node_pool: the provider renders its Hardware, its network seed and
  # its BMC Secret from this. The inputs keep cluster-bootstrap's node shape;
  # only the primary interface and the first disk are used, as before.
  #
  # The BMC password is write-only: it is in no plan or state, and the
  # provider re-sends it when credentials_version changes, under a field
  # manager of its own so later applies leave it in the Secret. Redfish over
  # gofish with basic auth is the default protocol (KVM-class BMCs degrade
  # under bmclib's full provider gauntlet); a node whose provider_options
  # name intelAMT speaks Intel AMT, on the port its BMC entry gives.
  machines = {
    for name, node in local.nodes : name => {
      mac         = node.interfaces[0].mac
      ip          = node.interfaces[0].ip
      ipxe_binary = node.interfaces[0].ipxe_binary
      disk        = node.disks[0].device
      arch        = node.arch
      variant     = local.node_variants[name]
      bmc = node.bmc == null ? null : {
        host                = node.bmc.host
        port                = node.bmc.port
        protocol            = try(node.bmc.provider_options.intelAMT, null) != null ? "intel_amt" : "redfish"
        insecure_tls        = node.bmc.insecure_tls
        boot_mode           = node.bmc.boot_mode
        username            = try(node.bmc.auth.username, null)
        password_wo         = try(node.bmc.auth.password, null)
        credentials_version = try(node.bmc.auth, null) == null ? null : var.bmc_credentials_version
      }
    }
  }

  control_plane_machines = { for node in var.control_plane_nodes : node.name => local.machines[node.name] }
}

# Versions
locals {
  talos_version      = format("v%s", trimprefix(var.talos_version, "v"))
  kubernetes_version = format("v%s", trimprefix(var.kubernetes_version, "v"))
}

# IPAM
locals {
  ip_pool_name = "${var.cluster_name}-nodes"

  # The IPAM contract wants a prefix length; var.netmask is dotted decimal.
  node_prefix = index([for i in range(33) : cidrnetmask("0.0.0.0/${i}")], var.netmask)

  # IPv4 addresses as integers, so the pool bounds can be checked at plan.
  ipv4_int = {
    for ip in distinct(concat([var.node_ip_range.start, var.node_ip_range.end, var.virtual_ip], [for node in local.pinned_nodes : node.interfaces[0].ip])) :
    ip => sum([for i, octet in split(".", ip) : tonumber(octet) * pow(256, 3 - i)])
  }
}

# Node pools
locals {
  # One capi_node_pool per worker_deployments entry: its worker class, its
  # topology entry and the worker nodes of its variant. replicas defaults to
  # those nodes; autoscaling bounds default the same way, and the pool then
  # writes the autoscaler annotations and leaves replicas to the autoscaler.
  pools = {
    for name, d in var.worker_deployments : name => {
      variant          = coalesce(d.variant, name)
      allow_discovered = d.allow_discovered
      image            = d.image_factory
      machines = {
        for node in var.worker_nodes : node.name => local.machines[node.name]
        if local.node_variants[node.name] == coalesce(d.variant, name)
      }
      # The worker configuration (talos.tf), then the group's own documents,
      # keys unquoted the same way.
      config_patches = concat(local.worker_patches, [
        for patch in d.extra_patches : replace(replace(patch, "/\"([a-zA-Z0-9_-]+)\":/", "$1:"), "<<~EOT\n", "")
      ])
      replicas = coalesce(d.replicas, length([
        for node in var.worker_nodes : node if local.node_variants[node.name] == coalesce(d.variant, name)
      ]))
      autoscaling = d.autoscaling.enabled ? {
        min = d.autoscaling.min_size
        max = coalesce(d.autoscaling.max_size, length([
          for node in var.worker_nodes : node if local.node_variants[node.name] == coalesce(d.variant, name)
        ]))
      } : null
    }
  }

  # Worker nodes no pool claims: each is a machine of exactly one pool, which
  # renders its Hardware, so one outside every pool would have none.
  unpooled_workers = [
    for node in var.worker_nodes : node.name
    if !contains([for name, d in var.worker_deployments : coalesce(d.variant, name)], local.node_variants[node.name])
  ]
}
