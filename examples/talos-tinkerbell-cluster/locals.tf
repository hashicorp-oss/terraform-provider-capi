# Nodes
locals {
  # Every node of either role, keyed by its name, which is also the Hardware's.
  # CAPT names a machine's IPAddressClaim "<hardware>-<pool>", so the same key
  # pins the node's address in the IPPool (ipam.tf).
  nodes = { for node in concat(var.control_plane_nodes, var.worker_nodes) : node.name => node }

  # The tinkerbell.org/variant label: the Image Factory variant the node runs,
  # which the worker classes' hardwareAffinity selects on.
  node_variants = { for name, node in local.nodes : name => coalesce(node.operating_system_lookup_key, node.arch) }

  # The Talos image of each node's variant, for the Hardware's talos-*
  # annotations; a variant without its own image takes the first.
  node_operating_systems = {
    for name, node in local.nodes :
    name => lookup(var.operating_systems, coalesce(node.operating_system_lookup_key, node.arch), values(var.operating_systems)[0])
  }

  # Nodes with an address on their primary interface; the rest draw one from
  # the pool when claimed.
  pinned_nodes = { for name, node in local.nodes : name => node if node.interfaces[0].ip != null }

  # The first control-plane node already runs the cluster: its Hardware is
  # adopted (provisioned, off PXE) instead of imaged. Not in pivot mode, where
  # the Kairos node's Tinkerbell images it (bootstrap.tf).
  bootstrap_node = local.pivot ? null : try(var.control_plane_nodes[0].name, null)
}

# Versions and Talos configuration
locals {
  talos_version      = format("v%s", trimprefix(var.talos_version, "v"))
  kubernetes_version = format("v%s", trimprefix(var.kubernetes_version, "v"))

  # yamlencode quotes every key; the Talos config bundle wants bare ones.
  strategic_patches = [
    for patch in var.strategic_patches : replace(replace(yamlencode(patch), "/\"([a-zA-Z0-9_-]+)\":/", "$1:"), "<<~EOT\n", "")
  ]

  # imageFactory as CABPT's CRD spells it, unset parts left out so the
  # template matches the live object field for field.
  image_factory_specs = {
    for name, spec in merge({ controlplane = var.image_factory }, { for n, d in var.worker_deployments : n => d.image_factory }) :
    name => merge(
      length(spec.extensions) > 0 ? { extensions = spec.extensions } : {},
      length(spec.extra_kernel_args) > 0 ? { extraKernelArgs = spec.extra_kernel_args } : {},
      spec.overlay != null ? { overlay = spec.overlay } : {},
      spec.bootloader != null ? { bootloader = spec.bootloader } : {},
    )
  }
}

# The Tinkerbell v1alpha2 install Task every machine class runs by reference
# (templates/task-talos-install.yaml). Only the deploy-level values are
# rendered here; the {{ }} directives inside are Tinkerbell's, rendered per
# Workflow with the machine's Hardware. Tootles serves the Hardware's user
# data at talos_config_url, identifying the instance by the requesting IP.
locals {
  talos_config_url = "http://${var.tinkerbell_ip}:7080/2009-04-04/user-data"

  install_task_name = "${var.cluster_name}-install"
  install_task = yamldecode(templatefile("${path.module}/templates/task-talos-install.yaml", {
    name               = local.install_task_name
    namespace          = var.namespace
    talos_config_url   = local.talos_config_url
    actions_repository = var.actions.repository
    actions_tag        = var.actions.tag
  }))

  # Every machine template runs that one Task by reference, so the Task's
  # content can change without rotating a TinkerbellMachineTemplate.
  install_tasks = [{
    name    = "install"
    taskRef = { name = local.install_task_name, namespace = var.namespace }
  }]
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

# Worker groups
locals {
  # One worker class and one capi_machine_deployment per entry. replicas
  # defaults to the worker nodes of the variant; autoscaling bounds default
  # the same way and capi_machine_deployment renders the autoscaler
  # annotations and leaves replicas to the autoscaler.
  worker_deployments = {
    for name, d in var.worker_deployments : name => {
      variant          = coalesce(d.variant, name)
      allow_discovered = d.allow_discovered
      image_factory    = local.image_factory_specs[name]
      # yamlencode quotes every key; the Talos config bundle wants bare ones.
      strategic_patches = [for patch in d.strategic_patches : replace(replace(patch, "/\"([a-zA-Z0-9_-]+)\":/", "$1:"), "<<~EOT\n", "")]
      replicas = coalesce(d.replicas, length([
        for node in var.worker_nodes : node if coalesce(node.operating_system_lookup_key, node.arch) == coalesce(d.variant, name)
      ]))
      autoscaling = d.autoscaling.enabled ? {
        min = d.autoscaling.min_size
        max = coalesce(d.autoscaling.max_size, length([
          for node in var.worker_nodes : node if coalesce(node.operating_system_lookup_key, node.arch) == coalesce(d.variant, name)
        ]))
      } : null
    }
  }
}
