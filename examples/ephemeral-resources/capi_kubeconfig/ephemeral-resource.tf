# A cluster's kubeconfig for the run, never stored: read from the
# <cluster>-kubeconfig Secret on its management cluster, or, for a
# self-managed cluster whose ref carries its endpoint and root secrets,
# derived as a short-lived admin credential.
ephemeral "capi_kubeconfig" "prod" {
  cluster = capi_cluster.prod.ref
  ttl     = "8h"
}

provider "kubernetes" {
  host                   = ephemeral.capi_kubeconfig.prod.host
  cluster_ca_certificate = ephemeral.capi_kubeconfig.prod.cluster_ca_certificate
  client_certificate     = ephemeral.capi_kubeconfig.prod.client_certificate
  client_key             = ephemeral.capi_kubeconfig.prod.client_key
}
