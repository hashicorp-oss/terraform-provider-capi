# A CAPD management cluster that manages itself: it stands up on a kind
# bootstrap cluster on the machine running Terraform and pivots into itself.
resource "capi_cluster" "mgmt" {
  name               = "mgmt"
  kubernetes_version = "v1.31.0"

  stack         = { docker_kubeadm = {} }
  control_plane = { replicas = 1 }

  timeouts = { create = "30m" }
}

# A cluster managed by it: its objects live on mgmt and are written with
# mgmt's scoped token. Its own ref carries the same endpoint and token.
resource "capi_cluster" "dev" {
  name               = "dev"
  kubernetes_version = "v1.31.0"

  stack         = { docker_kubeadm = {} }
  management    = { cluster = capi_cluster.mgmt.ref }
  control_plane = { replicas = 1 }
}

resource "capi_node_pool" "dev_workers" {
  cluster  = capi_cluster.dev.ref
  name     = "workers"
  replicas = 2
}
