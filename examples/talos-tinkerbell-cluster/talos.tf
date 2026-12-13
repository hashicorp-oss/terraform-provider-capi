# The Talos machine configuration every control plane and worker group is
# given: cluster-bootstrap's modules/data-lookup/modules/config-patches, with
# the values talos runs as defaults, so the stack's class variables render to
# the strings the live Cluster carries.
#
# The rest of data-lookup has no counterpart. CABPT registers each
# TalosConfig's imageFactory (var.image_factory, worker_deployments[*]) with
# the Image Factory and records the result in the TalosConfig's
# status.imageFactory (schematicID, installerImage, talosVersion); the install
# Task streams the disk image of the installer that configuration names. The
# Talos and Kubernetes versions are pinned inputs rather than "latest stable"
# lookups, which would change every machine's configuration on the day the
# answer changes.

variable "machine_config" {
  description = <<-EOT
    The Talos machine configuration, as cluster-bootstrap's config-patches
    module renders it (talos.tf has each setting and why).

    - `domain`: the API server certificate also names <cluster_name>.<domain>.
    - `extra_cert_sans`: further API server certificate SANs, such as a
      previous endpoint still served while clients move off it.
    - `talos_api_namespaces`: namespaces whose pods may reach the Talos API
      (kubernetesTalosAPIAccess, control planes only): the CAPI and Tinkerbell
      providers'.
    - `workload_isolation`: the container plane in Talos' sandbox namespace
      (SecurityProfileConfig). A cluster upgraded from 1.13 keeps the old
      behaviour until the document appears.
    - `filesystem_trim_interval`: FilesystemTrimConfig, a Go duration.
    - `local_path_volume`: the `directory` UserVolumeConfig local-path-provisioner
      writes into, mounted at /var/mnt/<name> (output local_path_volume).
      `secure` is Talos' nosuid, nodev and noexec.
  EOT
  type = object({
    domain          = optional(string)
    extra_cert_sans = optional(list(string), [])
    talos_api_namespaces = optional(list(string), [
      "capi-system",
      "default",
      "kube-system",
      "talos-bootstrap-system",
      "talos-control-plane-system",
      "talos-system",
      "tinkerbell",
      "tinkerbell-tinkerbell-infrastructure-system",
    ])
    workload_isolation       = optional(bool, true)
    filesystem_trim_interval = optional(string, "168h0m0s")
    local_path_volume = optional(object({
      name   = optional(string, "local-path")
      secure = optional(bool, true)
    }), {})
  })
  default  = {}
  nullable = false

  validation {
    condition     = can(regex("^[a-zA-Z0-9-]{1,34}$", var.machine_config.local_path_volume.name))
    error_message = "machine_config.local_path_volume.name must be 1-34 characters of letters, digits or dashes."
  }
}

variable "extra_patches" {
  description = "Further control-plane configuration patches, as objects (yamlencoded here), applied after the generated ones and before the BGP documents. Not the BGP documents themselves: Talos appends lists when it merges two patches of one document."
  type        = any
  default     = []
  nullable    = false
  sensitive   = true
}

# Machine configuration: what is left of the v1alpha1 document. Talos 1.14
# moved nearly everything into documents (below): a generated 1.14 config keeps
# only etcd and token under `cluster`, and setting a field here that also has
# a document fails validation rather than merging.
locals {
  kubernetes_minor          = tonumber(split(".", trimprefix(var.kubernetes_version, "v"))[1])
  kubernetes_lookup_version = join(".", slice(split(".", trimprefix(var.kubernetes_version, "v")), 0, 2))

  # admissionregistration v1beta1 from 1.25 (MutatingAdmissionPolicy), the
  # PodSecurity admission config v1 likewise.
  admission_controller_version   = "v1${local.kubernetes_minor >= 25 ? "" : (local.kubernetes_minor == 24 ? "beta1" : "alpha1")}"
  admission_registration_version = local.kubernetes_minor >= 25 ? "v1beta1" : "v1alpha1"

  # apiserver feature gates by Kubernetes version, so an upgrade drops a gate
  # before the release where it goes GA and refuses to be set.
  feature_gates = {
    "default" = ["MutatingAdmissionPolicy"]
    "1.34"    = ["ImageVolume"]
    "1.37"    = ["CBORServingAndStorage"]
  }
  # Gates switched off, likewise. DetectCacheInconsistency (beta, on since
  # 1.34) has every apiserver re-list every resource from etcd every 5 minutes
  # to compare with its watch cache: on talos's 16 GB Pis that was ~260 MB of
  # JSON per pass per apiserver, and four days of checks found nothing.
  disabled_feature_gates = {
    "1.37" = ["DetectCacheInconsistency"]
  }

  strategic_merge_patch = {
    cluster = {
      etcd = {
        extraArgs = {
          # Left on 2381 across the 1.14 upgrade, which moved etcd's HTTP
          # endpoints to 2383: this overrides etcd's flag outright.
          listen-metrics-urls = "http://0.0.0.0:2381"
          # The control planes are Raspberry Pi 5s, whose RP1 Ethernet stalls
          # for seconds under load; etcd's 100 ms heartbeat and 1 s election
          # could not ride that out. Read only when etcd starts.
          heartbeat-interval = "500"
          election-timeout   = "5000"
        }
      }
    }
    machine = {
      # The machine.features with no 1.14 document of their own.
      features = {
        rbac                 = true
        stableHostname       = false
        apidCheckExtKeyUsage = true
        diskQuotaSupport     = true
        kubernetesTalosAPIAccess = {
          enabled                     = true
          allowedRoles                = ["os:admin", "os:reader"]
          allowedKubernetesNamespaces = var.machine_config.talos_api_namespaces
        }
      }
      network = { kubespan = { enabled = false } }
      # NFS readahead: each NFS superblock gets its own backing device at the
      # kernel's 128 KiB default; 16 MiB lifted streaming reads ~16%.
      udev = {
        rules = [
          "SUBSYSTEM==\"bdi\", ACTION==\"add\", KERNEL==\"0:*\", ATTR{read_ahead_kb}=\"16384\"",
        ]
      }
    }
  }

  # A worker ignores the control plane's cluster keys, but Talos rejects
  # kubernetesTalosAPIAccess on a worker outright.
  worker_strategic_merge_patch = merge(local.strategic_merge_patch, {
    cluster = { for k, v in local.strategic_merge_patch.cluster : k => v if k != "etcd" }
    machine = merge(local.strategic_merge_patch.machine, {
      features = { for k, v in local.strategic_merge_patch.machine.features : k => v if k != "kubernetesTalosAPIAccess" }
    })
  })
}

# Machine documents every node gets, whatever its role.
locals {
  # Cilium routes pod traffic through the host stack: forwarding on, strict
  # reverse-path filtering off. Buffers and conntrack sized past desktop
  # defaults.
  sysctls = {
    "net.ipv4.ip_forward"                    = "1"
    "net.ipv4.conf.all.forwarding"           = "1"
    "net.ipv4.conf.all.rp_filter"            = "0"
    "net.ipv4.conf.default.rp_filter"        = "0"
    "net.ipv4.conf.default.forwarding"       = "1"
    "net.ipv6.conf.all.forwarding"           = "1"
    "net.ipv6.conf.default.forwarding"       = "1"
    "net.netfilter.nf_conntrack_max"         = "1000000"
    "net.core.netdev_max_backlog"            = "5000"
    "net.core.rmem_max"                      = "134217728"
    "net.core.wmem_max"                      = "134217728"
    "net.ipv4.tcp_rmem"                      = "4096 87380 67108864"
    "net.ipv4.tcp_wmem"                      = "4096 65536 67108864"
    "net.ipv4.conf.all.send_redirects"       = "0"
    "net.ipv4.conf.default.send_redirects"   = "0"
    "net.ipv4.conf.all.accept_redirects"     = "0"
    "net.ipv4.conf.default.accept_redirects" = "0"
  }

  kernel_modules = ["overlay"]

  base_documents = concat(
    [
      { apiVersion = "v1alpha1", kind = "SysctlConfig", params = local.sysctls },
      {
        apiVersion = "v1alpha1"
        kind       = "ResolverConfig"
        hostDNS    = { enabled = true, forwardKubeDNSToHost = false }
      },
      { apiVersion = "v1alpha1", kind = "ImageCacheConfig", local = { enabled = true } },
      # `provisioning` whole, selector included: Talos replaces the struct, and
      # a patch with only `wipe` fails validation on every CABPT machine. The
      # installer image stays CAPT's to resolve from the schematic.
      {
        apiVersion   = "v1alpha1"
        kind         = "UnattendedInstallConfig"
        provisioning = { wipe = true, diskSelector = { match = "system_disk" } }
      },
      { apiVersion = "v1alpha1", kind = "SecurityProfileConfig", workloadIsolation = var.machine_config.workload_isolation },
      { apiVersion = "v1alpha1", kind = "FilesystemTrimConfig", interval = var.machine_config.filesystem_trim_interval },
      # A directory on the EPHEMERAL partition, mounted at /var/mnt/<name>:
      # the local-path-provisioner's nodePathMap must name the same path.
      {
        apiVersion = "v1alpha1"
        kind       = "UserVolumeConfig"
        name       = var.machine_config.local_path_volume.name
        volumeType = "directory"
        mount      = { secure = var.machine_config.local_path_volume.secure }
      },
    ],
    [for module_name in local.kernel_modules : { apiVersion = "v1alpha1", kind = "KernelModuleConfig", name = module_name }],
  )
}

# The Kubernetes half, as 1.14 documents, each a patch onto one the generator
# already produced. A generated worker config carries only the kubelet,
# network, node and KubePrism documents, so the rest are control-plane only.
locals {
  kube_network_document = {
    apiVersion     = "v1alpha1"
    kind           = "KubeNetworkConfig"
    dnsDomain      = "cluster.local"
    podSubnets     = [var.pod_cidr]
    serviceSubnets = [var.service_cidr]
  }

  kube_prism_document = { apiVersion = "v1alpha1", kind = "KubePrismConfig", port = 7445 }

  # PROVIDER_ID is literal: it is what the live templates carry.
  kubelet_document = {
    apiVersion                          = "v1alpha1"
    kind                                = "KubeletConfig"
    defaultRuntimeSeccompProfileEnabled = false
    extraArgs = {
      "rotate-server-certificates" = "true"
      "provider-id"                = "PROVIDER_ID"
      "feature-gates"              = "ImageVolume=true,MutatingAdmissionPolicy=true"
    }
    config = { providerID = "PROVIDER_ID" }
  }

  # The kubelet registers from the node network only, never a pod, service,
  # VIP or veth address.
  kube_node_ip = length(var.node_networks) > 0 ? {
    nodeIP = { validSubnets = concat(var.node_networks, formatlist("!%s", [var.pod_cidr, var.service_cidr])) }
  } : {}

  # Control planes schedule workloads: the generated KubeNodeConfig's
  # NoSchedule taint cannot be removed by a merge, so the document is deleted
  # and re-stated without it (two patches, in order).
  kube_node_documents = [
    { apiVersion = "v1alpha1", kind = "KubeNodeConfig", "$patch" = "delete" },
    merge({
      apiVersion = "v1alpha1"
      kind       = "KubeNodeConfig"
      labels = {
        "node-role.kubernetes.io/control-plane"                   = ""
        "node.kubernetes.io/exclude-from-external-load-balancers" = ""
      }
    }, local.kube_node_ip),
  ]

  kube_node_worker_document = merge({ apiVersion = "v1alpha1", kind = "KubeNodeConfig" }, local.kube_node_ip)

  # The API certificate names the endpoint and, with machine_config.domain,
  # the cluster's DNS name.
  cert_sans = distinct(concat(
    ["127.0.0.1"],
    var.machine_config.domain != null ? ["${var.cluster_name}.${var.machine_config.domain}"] : [],
    [var.virtual_ip],
    var.machine_config.extra_cert_sans,
  ))

  # Memory requested and capped at 4Gi: a runaway apiserver restarts in its
  # own cgroup instead of the node's OOM killer taking a neighbour. No CPU
  # limit: a throttled apiserver times its clients out.
  kube_apiserver_document = {
    apiVersion    = "v1alpha1"
    kind          = "KubeAPIServerConfig"
    certExtraSANs = local.cert_sans
    extraArgs = {
      "enable-aggregator-routing" = "true"
      "feature-gates" = join(",", concat(
        [for f in lookup(local.feature_gates, local.kubernetes_lookup_version, local.feature_gates.default) : "${f}=true"],
        [for f in lookup(local.disabled_feature_gates, local.kubernetes_lookup_version, []) : "${f}=false"],
      ))
      "runtime-config" = "admissionregistration.k8s.io/${local.admission_registration_version}=true"
    }
    resources = {
      requests = { cpu = "500m", memory = "4Gi" }
      limits   = { memory = "4Gi" }
    }
  }

  kube_admission_document = {
    apiVersion = "v1alpha1"
    kind       = "KubeAdmissionControlConfig"
    name       = "PodSecurity"
    configuration = {
      apiVersion = "pod-security.admission.config.k8s.io/${local.admission_controller_version}"
      defaults   = { "enforce" = "privileged" }
    }
  }

  # Cilium instead of kube-proxy, CoreDNS from cluster-bootstrap's core
  # module, and no Flannel (1.14 has no CNI selector: the generated document
  # is deleted).
  kube_proxy_document          = { apiVersion = "v1alpha1", kind = "KubeProxyConfig", enabled = false }
  kube_coredns_document        = { apiVersion = "v1alpha1", kind = "KubeCoreDNSConfig", enabled = false }
  kube_flannel_delete_document = { apiVersion = "v1alpha1", kind = "KubeFlannelCNIConfig", "$patch" = "delete" }

  kubernetes_documents = concat(
    [local.kube_network_document, local.kube_prism_document, local.kubelet_document],
    local.kube_node_documents,
    [
      local.kube_flannel_delete_document,
      local.kube_proxy_document,
      local.kube_coredns_document,
      local.kube_apiserver_document,
      local.kube_admission_document,
    ],
  )

  kubernetes_worker_documents = [
    local.kube_network_document,
    local.kube_prism_document,
    local.kubelet_document,
    local.kube_node_worker_document,
  ]
}

# The patches as each role receives them: the v1alpha1 patch, then one patch
# per document (a single blob would be read as one v1alpha1 config), keys
# unquoted. The control planes add extra_patches and the BGP documents
# (bgp.tf, appended in cluster.tf); a worker group adds its own extra_patches.
locals {
  # yamlencode quotes every key; the Talos config bundle wants bare ones.
  control_plane_patches = [
    for patch in concat([local.strategic_merge_patch], local.base_documents, local.kubernetes_documents, var.extra_patches) :
    replace(replace(yamlencode(patch), "/\"([a-zA-Z0-9_-]+)\":/", "$1:"), "<<~EOT\n", "")
  ]

  worker_patches = [
    for patch in concat([local.worker_strategic_merge_patch], local.base_documents, local.kubernetes_worker_documents) :
    replace(replace(yamlencode(patch), "/\"([a-zA-Z0-9_-]+)\":/", "$1:"), "<<~EOT\n", "")
  ]
}
