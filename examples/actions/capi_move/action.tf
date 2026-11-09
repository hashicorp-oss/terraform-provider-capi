# Move the CAPI objects of a cluster's namespace from its management cluster
# to another whose providers are already installed (a capi_cluster's
# management.providers against it).
action "capi_move" "to_new_management" {
  config {
    cluster       = capi_cluster.prod.ref
    to_kubeconfig = var.new_management_kubeconfig
  }
}
