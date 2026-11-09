# Cluster API IPAM for node addresses, backed by the UniFi controller.
#
# CAPT claims each machine's address from the IPPool named in the machine
# templates' addressFromPool and writes it into the Hardware's DHCP
# reservation; the IPAM provider reserves the same address as a fixed-IP
# client on the UniFi network containing the pool. All three objects live in
# the machines' namespace: the claim's poolRef carries no namespace, and the
# provider reads the credentials Secret from the pool's.

resource "kubernetes_secret_v1" "unifi_credentials" {
  # On the existing management cluster only: in pivot mode the Secret is a
  # sensitive manifest of capi_cluster.this (bootstrap.tf).
  count = local.pivot ? 0 : 1

  # Before the cluster: its IPAM Instance reads this Secret (providers.tf).
  provider = kubernetes.management

  metadata {
    name      = "unifi-credentials"
    namespace = var.namespace
  }

  # The provider rejects a Secret without "apiKey".
  data = { apiKey = var.unifi_api_key }
  type = "Opaque"
}

# The UniFi Instance and the IPPool are management objects the cluster needs
# before its first machine claims an address: they are manifests of
# capi_cluster.this (cluster.tf), applied ahead of the cluster objects and
# owned with it.
locals {
  unifi_instance = {
    apiVersion = "unifi.ipam.cluster.x-k8s.io/v1beta2"
    kind       = "Instance"
    metadata   = { name = "unifi", namespace = var.namespace }
    spec = {
      host           = var.unifi.api_url
      credentialsRef = { name = "unifi-credentials" }
      site           = var.unifi.site
      insecure       = var.unifi.allow_insecure
    }
  }

  ip_pool = {
    apiVersion = "unifi.ipam.cluster.x-k8s.io/v1beta2"
    kind       = "IPPool"
    metadata = {
      name      = local.ip_pool_name
      namespace = var.namespace
      labels    = { "cluster.x-k8s.io/cluster-name" = var.cluster_name }
    }
    spec = {
      instanceRef = { name = "unifi", namespace = var.namespace }
      gateway     = var.gateway_ip
      prefix      = local.node_prefix
      # networkId is left unset: the provider finds the UniFi network whose
      # range contains start/prefix.
      subnets = [{
        start = var.node_ip_range.start
        end   = var.node_ip_range.end
      }]
      # Pins each node that carries an address to it: the claim is named after
      # the Hardware, not the machine, so a replaced machine on the same board
      # keeps its address. Nodes without one draw from the range.
      preAllocations = { for name, node in local.pinned_nodes : "${name}-${local.ip_pool_name}" => node.interfaces[0].ip }
    }
  }
}

moved {
  from = kubernetes_secret_v1.unifi_credentials
  to   = kubernetes_secret_v1.unifi_credentials[0]
}
