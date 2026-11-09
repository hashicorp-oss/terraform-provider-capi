# The Cluster: the root every other resource builds from. talos holds its own
# Cluster object, so its management cluster is itself, reached through the
# kubeconfig context var.management names.
resource "capi_cluster" "this" {
  name               = var.cluster_name
  namespace          = var.namespace
  kubernetes_version = local.kubernetes_version

  management = {
    kubernetes = {
      config_path    = pathexpand(var.management.config_path)
      config_context = var.management.config_context
    }
  }

  network = {
    control_plane_endpoint = { host = var.virtual_ip, port = 6443 }
    pods                   = { cidr_blocks = [var.pod_cidr] }
    services               = { cidr_blocks = [var.service_cidr] }
  }

  # No endpoint in the TinkerbellClusterTemplate: CAPT falls back to
  # Cluster.spec.controlPlaneEndpoint.
  infrastructure = { provider = "tinkerbell" }

  control_plane = {
    provider     = "talos"
    replicas     = length(var.control_plane_nodes)
    machine_spec = local.control_plane_machine_spec
    spec         = local.control_plane_spec
  }

  # The ClusterClass (class.tf): its variables and patches, the machine
  # lifecycle of the control plane, one worker class per group. The values go
  # in as topology variables.
  class = {
    variables     = local.class_variables
    patches       = local.class_patches
    control_plane = { deletion = local.machine_deletion, health_check = local.control_plane_health_check }
    workers       = local.worker_classes
  }
  variables = local.topology_variables

  # Management objects the cluster needs before its machines: the IPAM
  # instance and pool every machine draws an address from (ipam.tf), the
  # install Task every machine template runs (locals.tf) and, with var.cilium,
  # the CNI's HelmChartProxy (cilium.tf). Owned for the cluster's life: an
  # edited object is re-applied, a removed one deleted.
  manifests = {
    management = [for o in [local.unifi_instance, local.ip_pool, local.install_task, local.cilium_proxy] : yamlencode(o) if o != null]
  }

  # Bare-metal provisioning: imaging and the first boot take a while.
  wait     = { conditions = ["Available"] }
  timeouts = { create = "90m", update = "90m" }

  lifecycle {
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

# One topology worker entry per group, each under its own field manager, so a
# group is added, changed or removed without touching capi_cluster.
resource "capi_machine_deployment" "worker" {
  for_each = local.worker_deployments

  cluster = capi_cluster.this.ref
  name    = replace(each.key, "_", "-")

  # The group's schematic and patches, as overrides of the class variables.
  class = {
    name = each.key
    variables = {
      imageFactory           = each.value.image_factory
      workerStrategicPatches = each.value.strategic_patches
    }
  }

  # The autoscaler owns the count when enabled: capi_machine_deployment writes
  # the min/max annotations and leaves replicas out.
  replicas    = each.value.autoscaling == null ? each.value.replicas : null
  autoscaling = each.value.autoscaling

  # One machine at a time: no spare boards to surge onto.
  rollout = var.rollout_strategy == "RollingUpdate" ? { strategy = "RollingUpdate", max_surge = 0, max_unavailable = 1 } : { strategy = "OnDelete", max_surge = null, max_unavailable = null }

  timeouts = { create = "60m", update = "60m", delete = "60m" }
}
