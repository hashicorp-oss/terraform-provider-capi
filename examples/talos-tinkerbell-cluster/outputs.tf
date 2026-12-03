output "node_variants" {
  description = "Variant label per node: the key each worker class selects boards by."
  value       = local.node_variants
}

output "worker_deployments" {
  description = "Derived worker groups: variant, replicas or autoscaling bounds, schematic and patches."
  value       = local.worker_deployments
}

# The outputs name what the configuration decides and what stays put once the
# cluster exists. The observations (the Cluster's conditions, each group's
# replica counts) are left out on purpose: an output that carries them
# changes whenever a machine reboots or is remediated, and every such plan
# then reports "Changes to Outputs" for a cluster nothing was changed on.
# Read them where they live: capi_cluster.this.status and
# capi_machine_deployment.worker[*].status in the state, or the capi_cluster
# data source.
output "cluster" {
  description = "The Cluster: id (namespace/name) and API endpoint."
  value = {
    id       = capi_cluster.this.id
    endpoint = capi_cluster.this.status.endpoint
  }
}

output "machine_deployments" {
  description = "Realised MachineDeployment per worker group."
  value = {
    for name, md in capi_machine_deployment.worker : name => {
      object_name = md.object_name
    }
  }
}

output "bgp" {
  description = "The BGP endpoints, for whoever configures the other speaker (Cilium's chart values, as cluster-bootstrap's core module takes them as `bgp`; the router's peer group): the address and interface Cilium peers over, both ASNs of that session, and the VIP the control planes originate. `enabled` false and the rest empty without bgp.enabled."
  value = {
    enabled          = var.bgp.enabled
    talos_address    = var.bgp.enabled ? local.bgp_veth_talos : ""
    cilium_address   = var.bgp.enabled ? local.bgp_veth_cilium : ""
    source_interface = var.bgp.veth_name
    talos_asn        = var.bgp.workload_asn
    cilium_asn       = var.bgp.cilium_asn
    fabric_asn       = var.bgp.local_asn
    upstream_address = local.bgp_upstream_address
    api_vip          = var.bgp.enabled ? var.virtual_ip : ""
  }
}

output "ref" {
  description = "capi_cluster.this.ref: for resources and modules that build from the cluster outside this one, such as modules/cluster-credentials (the kubeconfig and Talos secrets, ephemeral)."
  value       = capi_cluster.this.ref
  sensitive   = true
}

output "local_path_volume" {
  description = "The Talos user volume the machine configuration creates on every node and the path it is mounted at: what local-path-provisioner's nodePathMap must name."
  value = {
    name = var.machine_config.local_path_volume.name
    path = "/var/mnt/${var.machine_config.local_path_volume.name}"
  }
}

output "versions" {
  description = "The Kubernetes and Talos versions every machine runs, with the v prefix."
  value = {
    kubernetes = local.kubernetes_version
    talos      = local.talos_version
  }
}

output "talos_patches" {
  description = "The Talos configuration patches as the class variables carry them: the control planes' (BGP documents included) and the workers' before each group's extra_patches. For `talosctl validate` or a diff against a node's config."
  value = {
    control_plane = concat(local.control_plane_patches, local.bgp_patches)
    worker        = local.worker_patches
  }
  sensitive = true
}
