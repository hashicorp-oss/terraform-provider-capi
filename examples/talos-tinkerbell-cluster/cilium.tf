# Cilium on the cluster, through CAAPH, when var.cilium is set.
#
# The HelmChartProxy is a manifest of capi_cluster.this (cluster.tf), so it
# exists before the Cluster does and CAAPH installs the release once the
# control plane is initialized. It has to: until a CNI runs no node is Ready,
# so a capi_helm_chart_proxy built from the cluster would wait on a cluster
# that waits on it. Addons the cluster's readiness does not need are
# capi_helm_chart_proxy resources with cluster = capi_cluster.this.ref.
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

locals {
  cilium_proxy = var.cilium == null ? null : {
    apiVersion = "addons.cluster.x-k8s.io/v1alpha1"
    kind       = "HelmChartProxy"
    metadata   = { name = "${var.cluster_name}-cilium", namespace = var.namespace }
    spec = {
      clusterSelector = { matchLabels = { "cluster.x-k8s.io/cluster-name" = var.cluster_name } }
      repoURL         = var.cilium.repository
      chartName       = "cilium"
      version         = var.cilium.version
      releaseName     = "cilium"
      namespace       = "kube-system"
      valuesTemplate  = yamlencode(merge(local.cilium_talos_values, var.cilium.values))
      options         = { wait = true, timeout = "10m0s" }
    }
  }
}
