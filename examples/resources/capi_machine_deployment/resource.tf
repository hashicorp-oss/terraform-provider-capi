# Direct mode: the group owns a MachineDeployment and renders its own
# templates, named <cluster>-<name>-<8 hex of the spec>: a spec change is a
# new template and rolls the group out.
resource "capi_machine_deployment" "workers" {
  cluster  = capi_cluster.prod.ref
  name     = "workers"
  replicas = 3
  version  = "v1.34.0"

  infrastructure = {
    provider = "tinkerbell"
    spec     = { hardwareAffinity = { required = [{ labelSelector = { matchLabels = { type = "worker" } } }] } }
  }
  bootstrap = {
    provider = "talos"
    spec     = { talosVersion = "v1.13" }
  }

  labels  = { tier = "worker" }
  rollout = { strategy = "RollingUpdate", max_surge = 1, max_unavailable = 0 }
  deletion = {
    node_drain_timeout    = "10m"
    node_deletion_timeout = "2m"
  }
}

# Topology mode: the group is one entry of the Cluster's topology workers,
# instantiating a worker class of the cluster's ClusterClass. The cluster
# autoscaler owns the count between min and max.
resource "capi_machine_deployment" "autoscaled" {
  cluster = capi_cluster.prod.ref
  name    = "workers-amd64"

  class = {
    name      = "worker-amd64"
    variables = { diskSize = "200Gi" }
  }

  autoscaling = { min = 2, max = 8 }

  scale_to_zero_on_delete = true
}
