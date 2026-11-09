# Cilium on the cluster, through CAAPH, when var.cilium is set.
#
# The proxy names the cluster by its cluster-name label instead of referencing
# capi_cluster, so it exists before the Cluster does: capi_cluster depends on
# it, and CAAPH installs the release once the control plane is initialized.
# The order matters. Until a CNI runs no node is Ready, so the Cluster's
# Available wait and every node group would hold up a proxy created after
# them. Its own wait passes at once, since no Cluster matches it yet.
#
# The endpoint does not wait for any of this: the control planes originate it
# from the host (bgp.tf). Cilium's BGP objects follow in
# capi_cluster_resource_set.cilium_bgp, once the Cluster is up and Cilium's
# operator has registered their CRDs.

locals {
  # Talos' requirements, from the Talos Cilium guide and cluster-bootstrap's
  # core module (the values talos runs): kube-proxy replaced, the API reached
  # through KubePrism because no Service routing exists before Cilium does,
  # cgroup v2 already mounted by Talos, and capabilities instead of
  # SYS_MODULE, which Talos does not grant.
  cilium_talos_values = {
    kubeProxyReplacement = true
    k8sServiceHost       = "localhost"
    k8sServicePort       = 7445
    cgroup = {
      autoMount = { enabled = false }
      hostRoot  = "/sys/fs/cgroup"
    }
    securityContext = {
      privileged = true
      capabilities = {
        ciliumAgent      = ["BPF", "CHOWN", "DAC_OVERRIDE", "FOWNER", "IPC_LOCK", "KILL", "NET_ADMIN", "NET_RAW", "PERFMON", "SETGID", "SETUID", "SYS_ADMIN", "SYS_RESOURCE"]
        cleanCiliumState = ["NET_ADMIN", "SYS_ADMIN", "SYS_RESOURCE"]
      }
    }

    # Node pod CIDRs from pod_cidr: the PodCIDR advertisement hands each
    # control plane's block to the workload instance, and the fabric imports
    # exactly pod_cidr.
    ipam = {
      mode = "cluster-pool"
      operator = {
        clusterPoolIPv4PodCIDRList = [var.pod_cidr]
        clusterPoolIPv4MaskSize    = 24
      }
    }

    # Reads the CiliumBGP* objects; without it they are inert.
    bgpControlPlane = { enabled = var.bgp.enabled }
  }
}

resource "capi_helm_chart_proxy" "cilium" {
  count = var.cilium == null ? 0 : 1

  name      = "${var.cluster_name}-cilium"
  namespace = var.namespace
  cluster   = var.cluster_name

  chart = {
    name       = "cilium"
    repository = var.cilium.repository
    version    = var.cilium.version
  }

  release = {
    name      = "cilium"
    namespace = "kube-system"
    values    = yamlencode(merge(local.cilium_talos_values, var.cilium.values))
  }

  options = {
    wait    = true
    timeout = "10m"
  }
}
