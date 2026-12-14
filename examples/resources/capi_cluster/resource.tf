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
