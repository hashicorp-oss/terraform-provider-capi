# A cluster's kubeconfig for the run, never stored: the <cluster>-kubeconfig
# Secret Cluster API writes, read through the ref's scoped token.
ephemeral "capi_kubeconfig" "prod" {
  cluster = capi_cluster.prod.ref
}

provider "kubernetes" {
  host                   = ephemeral.capi_kubeconfig.prod.host
  cluster_ca_certificate = ephemeral.capi_kubeconfig.prod.cluster_ca_certificate
  client_certificate     = ephemeral.capi_kubeconfig.prod.client_certificate
  client_key             = ephemeral.capi_kubeconfig.prod.client_key
}
