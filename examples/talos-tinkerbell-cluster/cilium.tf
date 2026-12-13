# Cilium on the cluster, as the stack's CNI, when var.cilium is set.
#
# The stack installs it through CAAPH ahead of the Cluster, so the release
# follows the cluster through a pivot and is there before any node can become
# Ready. It merges Talos' requirements under these values: kube-proxy
# replaced, the API through KubePrism (localhost:7445) because no Service
# routing exists before Cilium does, cgroup v2 already mounted by Talos, and
# capabilities instead of SYS_MODULE, which Talos does not grant. The Talos
# side is in the machine configuration (talos.tf): kube-proxy off and the
# generated Flannel removed.
#
# The endpoint does not wait for any of this: the control planes originate it
# from the host (bgp.tf). Cilium's BGP objects follow with
# bgp.cilium_peering, once Cilium's operator has registered their CRDs.
#
# Addons the cluster's readiness does not need are helm_release resources
# configured from ephemeral.capi_kubeconfig (README, "Cilium"), in this
# configuration or a later one.

locals {
  # What this cluster needs beyond Talos' requirements: node pod CIDRs from
  # pod_cidr (the PodCIDR advertisement hands each control plane's block to
  # the workload instance, and the fabric imports exactly pod_cidr), and the
  # BGP control plane, which reads the CiliumBGP* objects; without it they
  # are inert.
  cilium_values = {
    ipam = {
      mode = "cluster-pool"
      operator = {
        clusterPoolIPv4PodCIDRList = [var.pod_cidr]
        clusterPoolIPv4MaskSize    = 24
      }
    }
    bgpControlPlane = { enabled = var.bgp.enabled }
  }

  # var.cilium.values replaces this module's values by top-level key.
  cni = var.cilium == null ? null : {
    cilium = {
      version    = var.cilium.version
      repository = var.cilium.repository
      values     = yamlencode(merge(local.cilium_values, var.cilium.values))
    }
  }
}
