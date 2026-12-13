# Cluster API IPAM for node addresses, backed by the UniFi controller.
#
# CAPT claims each machine's address from the IPPool capi_cluster.this names
# in addresses.pool (the stack writes it into every machine template's
# addressFromPool) and writes it into the Hardware's DHCP reservation; the
# IPAM provider reserves the same address as a fixed-IP client on the UniFi
# network containing the pool. All three objects live in the machines'
# namespace: the claim's poolRef carries no namespace, and the provider reads
# the credentials Secret from the pool's.
#
# The UniFi Instance, its credentials and the IPPool are environment objects
# the cluster needs before its first machine claims an address: they are
# manifests of capi_cluster.this (cluster.tf), applied ahead of the cluster
# objects and owned with it, the credentials as a sensitive one. The provider
# does not read the pool, so the checks against node_ip_range stay in this
# module (cluster.tf).
locals {
  # The provider rejects a Secret without "apiKey".
  unifi_credentials = {
    apiVersion = "v1"
    kind       = "Secret"
    metadata   = { name = "unifi-credentials", namespace = var.namespace }
    type       = "Opaque"
    data       = { apiKey = base64encode(var.unifi_api_key) }
  }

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
