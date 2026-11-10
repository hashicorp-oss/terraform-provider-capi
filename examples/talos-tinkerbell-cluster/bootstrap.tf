# Pivot mode: stand the cluster up through a disposable Fedora CoreOS node
# instead of managing it on an existing management cluster (var.bootstrap,
# null by default). capi_cluster.this becomes self-managed and runs the pivot:
#
#   1. The provider takes the stock Fedora CoreOS live ISO and writes into the
#      areas it reserves for them, in pure Go, an Ignition config and kernel
#      arguments: k3s and the CA files of credentials the provider generated,
#      merged with bootstrap_ignition below (Tinkerbell as a k3s HelmChart on
#      host networking, tinkerbell_ip on the node, the hostname), and
#      coreos.liveiso.fromram. It uploads the result to the BMC of
#      var.bootstrap.machine (Redfish InsertMedia, TransferMethod Upload), or
#      serves it for the BMC to fetch, and the BMC boots it from virtual media.
#      The node runs entirely from RAM and writes nothing to its disk; the
#      media is ejected, which deletes an uploaded image, once k3s answers.
#   2. The provider reaches k3s over its API with the credentials it generated
#      (no SSH), runs clusterctl init with the providers below, and waits for
#      the node's Tinkerbell.
#   3. The management manifests go on: the IPAM instance and pool, the install
#      Task, Cilium, the seed control plane's Hardware with its BMC Secret, and
#      the cluster's own Tinkerbell. Then the cluster objects.
#   4. The node's Tinkerbell installs the one machine it knows, the first
#      control plane, which matches the control-plane hardwareAffinity. The
#      other control planes wait for Hardware the node never sees.
#   5. Once that control plane is initialized the Cluster is paused, in-flight
#      workflows finish, and the node's Tinkerbell is scaled to zero
#      (coreos.workloads): nothing on the node answers DHCP any more. CAAPH
#      brings up Cilium and the cluster's own Tinkerbell, and the provider
#      waits for them. tinkerbell_ip stays on the node until it is powered
#      off, but no machine boots in between: the Cluster is paused, and the
#      other Hardware only exists once the create has returned.
#   6. clusterctl init on the cluster, clusterctl move, the management
#      manifests again on the cluster, then the node's media is ejected and the
#      node powered off.
#
# After the create, every other Hardware (the bootstrap machine among them)
# and the worker groups build from capi_cluster.this.ref on the cluster
# itself, whose Tinkerbell provisions the remaining control planes and the
# workers.

variable "bootstrap" {
  description = <<-EOT
    Stand the cluster up through a disposable Fedora CoreOS node and pivot
    into it, instead of managing it on the existing management cluster
    var.management names. Null (the default) keeps that management cluster,
    and import.tf adopts the live objects.

    `machine` is the node (from control_plane_nodes or worker_nodes) whose BMC
    boots the live ISO; it must not be the first control plane, which the node
    provisions. `address` is where the node's k3s answers: reserve it for the
    machine's MAC in DHCP. `iso` is the stock Fedora CoreOS live ISO (default:
    the stable release the example was tested with); the provider customizes
    it and, with `output`, also writes the result there (for `boot.method =
    "manual"`). `upload` pushes the customized ISO to the BMC with Redfish
    InsertMedia (TransferMethod Upload), for a BMC that takes uploads, such as
    the pi-bmc NanoKVM firmware. Otherwise `serve` is where the provider serves
    it for the BMC to fetch: `listen` on the machine running Terraform, `url`
    the base URL the BMC reaches it at. One of the two, unless the boot is
    manual. `ssh_authorized_key` (or
    `ssh_authorized_key_file`; a .tfvars file cannot call file()) lets you log
    in to the node as `core` while debugging: the provider never uses SSH.
    `boot` is passed to management.bootstrap.boot.
  EOT
  type = object({
    machine = string
    address = string
    iso = optional(object({
      url    = string
      sha256 = string
      output = optional(string)
      }), {
      url    = "https://builds.coreos.fedoraproject.org/prod/streams/stable/builds/44.20261023.3.1/x86_64/fedora-coreos-44.20261023.3.1-live-iso.x86_64.iso"
      sha256 = "c08323ea851e56bb65f5700e51a07f78a049165cea32b26642a7cea5dc2a6ac8"
    })
    upload = optional(bool, false)
    serve = optional(object({
      listen = string
      url    = string
    }))
    ssh_authorized_key      = optional(string)
    ssh_authorized_key_file = optional(string)
    boot = optional(object({
      method   = optional(string, "virtual_media")
      device   = optional(string, "cdrom")
      timeout  = optional(string, "15m")
      attempts = optional(number, 3)
    }), {})
  })
  default = null
}

locals {
  pivot = var.bootstrap != null

  # The one machine the node's Tinkerbell installs: the first control plane.
  # Its Hardware is a management manifest of the cluster, so it exists on the
  # node before the cluster objects and moves to the cluster after.
  seed_node = local.pivot ? var.control_plane_nodes[0].name : null

  bootstrap_node_spec = local.pivot ? try(local.nodes[var.bootstrap.machine], null) : null

  # A debugging login for `core`, given as content or read from a file;
  # null when neither is set.
  bootstrap_authorized_key = !local.pivot ? null : try(
    trimspace(var.bootstrap.ssh_authorized_key != null ? var.bootstrap.ssh_authorized_key : file(pathexpand(var.bootstrap.ssh_authorized_key_file))),
    null,
  )
}

# The CAPI providers, installed on the node and again on the cluster before
# the move: the releases and fetch URLs talos runs (cluster-bootstrap's
# cluster-api-operator module).
locals {
  capi_providers = {
    core = {
      "cluster-api" = {
        version = "v1.14.4"
        manager = {
          feature_gates = {
            MachinePool                                         = true
            ClusterTopology                                     = true
            RuntimeSDK                                          = true
            MachineSetPreflightChecks                           = true
            MachineWaitForVolumeDetachConsiderVolumeAttachments = true
            PriorityQueue                                       = true
            ReconcilerRateLimiting                              = true
            InPlaceUpdates                                      = true
            MachineTaintPropagation                             = false
          }
        }
      }
    }
    infrastructure = {
      tinkerbell = {
        version      = "v0.10.1"
        fetch_config = { url = "https://github.com/tinkerbell-community/cluster-api-provider-tinkerbell/releases/v0.10.1/infrastructure-components.yaml" }
        manager      = { feature_gates = { ClusterTopology = true } }
      }
    }
    bootstrap = {
      talos = {
        version      = "v0.10.4"
        fetch_config = { url = "https://github.com/sidero-community/cluster-api-bootstrap-provider-talos/releases/v0.10.4/bootstrap-components.yaml" }
        manager      = { feature_gates = { ClusterTopology = true, MachinePool = true } }
      }
    }
    control_plane = {
      talos = {
        version      = "v0.11.1"
        fetch_config = { url = "https://github.com/sidero-community/cluster-api-control-plane-provider-talos/releases/v0.11.1/control-plane-components.yaml" }
        manager      = { feature_gates = { ClusterTopology = true, InPlaceUpdates = true } }
      }
    }
    ipam = {
      unifi = {
        version      = "v0.5.2"
        fetch_config = { url = "https://github.com/ubiquiti-community/cluster-api-ipam-provider-unifi/releases/v0.5.2/ipam-components.yaml" }
        # Its components ship no Namespace object, so clusterctl cannot
        # default one; talos's CAPI Operator installs it here too.
        namespace = "unifi-ipam-system"
      }
    }
    # CAAPH, which installs Cilium and the cluster's own Tinkerbell.
    addon = { helm = { version = "v0.6.4" } }
  }

  coreos_bootstrap = local.pivot ? {
    type = "coreos"
    # Its BMC boots the ISO; the inventory entry below supplies it.
    machine = var.bootstrap.machine
    # A failed run keeps what exists and the next apply continues from
    # status.phase.
    on_failure = "resume"
    boot       = var.bootstrap.boot
    coreos = {
      iso      = var.bootstrap.iso
      address  = var.bootstrap.address
      serve    = var.bootstrap.serve
      upload   = var.bootstrap.upload ? true : null
      ignition = local.bootstrap_ignition
      # What bootstrap_ignition starts: waited for before the cluster
      # objects, scaled to zero in the handover.
      workloads = [
        { namespace = "tinkerbell", selector = "app.kubernetes.io/instance=tinkerbell" },
      ]
    }
  } : null

  # The bootstrap machine's BMC, for the provider to boot the ISO. manage = false:
  # its Hardware is a capi_object like every other node's, created once the
  # cluster manages itself.
  bootstrap_inventory = local.pivot ? {
    manage = false
    machine = [{
      hostname = var.bootstrap.machine
      network = {
        ip_address  = var.bootstrap.address
        netmask     = var.netmask
        gateway     = var.gateway_ip
        mac_address = try(local.bootstrap_node_spec.interfaces[0].mac, "")
      }
      bmc = try(local.bootstrap_node_spec.bmc.auth, null) == null ? null : {
        address  = local.bootstrap_node_spec.bmc.port == null ? local.bootstrap_node_spec.bmc.host : "${local.bootstrap_node_spec.bmc.host}:${local.bootstrap_node_spec.bmc.port}"
        username = local.bootstrap_node_spec.bmc.auth.username
        password = local.bootstrap_node_spec.bmc.auth.password
      }
    }]
  } : null
}

# Tinkerbell: the tinkerbell-community chart talos runs (cluster-bootstrap's
# core module), on host networking. Every address it hands out is
# tinkerbell_ip, so a machine finds the same stack before and after the pivot.
locals {
  tinkerbell_chart_version = "v0.28.8"
  tink_server_port         = 42113

  tinkerbell_deployment = {
    image           = "ghcr.io/tinkerbell-community/tinkerbell"
    imageTag        = local.tinkerbell_chart_version
    agentImageTag   = local.tinkerbell_chart_version
    captainImage    = "ghcr.io/tinkerbell-community/captain/artifacts"
    captainImageTag = "v0.0.0-d1fdd9d-trixie"
    # DHCP, TFTP and syslog bind the host's interfaces.
    hostNetwork = true
    resources = {
      limits   = { cpu = "500m", memory = "512Mi" }
      requests = { cpu = "250m", memory = "256Mi" }
    }
    envs = {
      tftp = { blockSize = 1468 }
      dhcp = {
        mode               = "auto-proxy"
        tftpIp             = var.tinkerbell_ip
        syslogIp           = var.tinkerbell_ip
        ipxeHttpBinaryHost = var.tinkerbell_ip
        ipxeHttpScriptHost = var.tinkerbell_ip
      }
      ipxe = {
        httpScriptExtraKernelArgs = ["console=ttyAMA0,115200", "net.ifnames=0"]
        httpScriptOsieUrl         = "http://${var.tinkerbell_ip}:7080/images"
        scriptTinkServerAddrPort  = "${var.tinkerbell_ip}:${local.tink_server_port}"
        httpScriptKernelName      = "vmlinuz"
        httpScriptInitrdName      = "initramfs"
      }
      tinkServer = {
        bindPort                           = local.tink_server_port
        autoDiscoveryAutoEnrollmentEnabled = true
        autoDiscoveryEnabled               = true
        autoEnrollmentEnabled              = true
      }
      # {{ .metadata_url }} in the install Task's talos.config URL: tootles on
      # tinkerbell_ip. Without it the binary takes the pod's address.
      tinkController = { metadataURL = "http://${var.tinkerbell_ip}:7080" }
      # Serves /nocloud/<lookupID>/, the path that URL names (locals.tf).
      tootles = { instanceEndpoint = true }
      globals = { enableCRDMigrations = true }
    }
    init = { enabled = false }
  }

  # On the bootstrap node: requests reach the host-network pod directly, on the
  # node's address or on tinkerbell_ip, which the node holds (the cloud-config
  # below). Tinkerbell binds every address. Its Service stays a ClusterIP:
  # a LoadBalancer would have k3s's service load balancer claim the same host
  # ports.
  tinkerbell_node_values = {
    trustedProxies = join(",", concat(["10.42.0.0/16", "10.43.0.0/16"], var.node_networks))
    service        = { type = "ClusterIP" }
    optional       = { kubevip = { enabled = false } }
    deployment = merge(local.tinkerbell_deployment, {
      envs = merge(local.tinkerbell_deployment.envs, {
        globals = merge(local.tinkerbell_deployment.envs.globals, {
          publicIpv4  = var.tinkerbell_ip
          bindAddress = "0.0.0.0" # TINKERBELL_BIND_ADDRESS_V4; the old bindAddr is ignored
        })
      })
    })
  }

  # On the cluster, through CAAPH: Cilium's LB-IPAM takes tinkerbell_ip, and
  # the pod sits on a control plane, which Tinkerbell never reprovisions under
  # itself.
  tinkerbell_cluster_values = {
    trustedProxies = join(",", concat([var.pod_cidr, var.service_cidr], var.node_networks))
    service = {
      annotations           = { "lbipam.cilium.io/ips" = var.tinkerbell_ip }
      externalTrafficPolicy = "Cluster"
    }
    optional = { kubevip = { enabled = false } }
    deployment = merge(local.tinkerbell_deployment, {
      nodeSelector = { "node-role.kubernetes.io/control-plane" = "" }
      tolerations  = [{ key = "node-role.kubernetes.io/control-plane", operator = "Exists", effect = "NoSchedule" }]
    })
  }

  tinkerbell_cluster_proxy = local.pivot ? {
    apiVersion = "addons.cluster.x-k8s.io/v1alpha1"
    kind       = "HelmChartProxy"
    metadata   = { name = "${var.cluster_name}-tinkerbell", namespace = var.namespace }
    spec = {
      clusterSelector   = { matchLabels = { "cluster.x-k8s.io/cluster-name" = var.cluster_name } }
      repoURL           = "oci://ghcr.io/tinkerbell-community/charts"
      chartName         = "tinkerbell"
      version           = local.tinkerbell_chart_version
      releaseName       = "tinkerbell"
      namespace         = "tinkerbell"
      reconcileStrategy = "Continuous"
      valuesTemplate    = yamlencode(local.tinkerbell_cluster_values)
    }
  } : null
}

# The seed control plane on the node, and the credentials the node needs:
# management manifests of capi_cluster.this, so they exist before the cluster
# objects and move to the cluster with it. The Secrets are sensitive
# manifests, kept out of plans.
locals {
  seed_hardware = local.pivot ? {
    apiVersion = "tinkerbell.org/v1alpha2"
    kind       = "Hardware"
    metadata = {
      name        = local.seed_node
      namespace   = var.namespace
      labels      = local.hardware[local.seed_node].labels
      annotations = local.hardware[local.seed_node].annotations
    }
    # The network interfaces too: smee netboots only a MAC some Hardware
    # lists. In the form that is safe to re-apply (hardware.tf).
    spec = merge(local.hardware[local.seed_node].spec, {
      networkInterfaces = local.hardware_network[local.seed_node]
    })
  } : null

  # Both null without a pivot; cluster.tf drops nulls.
  pivot_manifests = [local.seed_hardware, local.tinkerbell_cluster_proxy]

  pivot_secrets = [for secret in concat(
    [{
      apiVersion = "v1"
      kind       = "Secret"
      metadata   = { name = "unifi-credentials", namespace = var.namespace }
      type       = "Opaque"
      stringData = { apiKey = var.unifi_api_key }
    }],
    [for auth in [try(local.nodes[local.seed_node].bmc.auth, null)] : {
      apiVersion = "v1"
      kind       = "Secret"
      metadata   = { name = "${local.seed_node}-auth", namespace = var.namespace }
      type       = "kubernetes.io/basic-auth"
      stringData = { username = auth.username, password = auth.password }
    } if auth != null],
  ) : secret if local.pivot]
}

# What the bootstrap node runs besides k3s, as an Ignition config the provider
# merges into its own (which installs k3s and the CA files of the credentials
# it reaches it with). k3s auto-deploys every manifest in its manifests
# directory, HelmCharts included; Ignition writes them before k3s first
# starts, into RAM like the rest of the live system. Once the network is up
# the node takes tinkerbell_ip as a /32 on its default-route interface.
locals {
  bootstrap_k3s_manifests = local.pivot ? {
    "tinkerbell.yaml" = yamlencode({
      apiVersion = "helm.cattle.io/v1"
      kind       = "HelmChart"
      metadata   = { name = "tinkerbell", namespace = "kube-system" }
      spec = {
        chart           = "oci://ghcr.io/tinkerbell-community/charts/tinkerbell"
        version         = local.tinkerbell_chart_version
        targetNamespace = "tinkerbell"
        createNamespace = true
        valuesContent   = yamlencode(local.tinkerbell_node_values)
      }
    })
  } : {}

  # systemd expands $, so the shell's $(...) and awk's $5 are doubled.
  bootstrap_tinkerbell_ip_unit = local.pivot ? join("\n", [
    "[Unit]",
    "Description=tinkerbell_ip on the default-route interface",
    "Wants=network-online.target",
    "After=network-online.target",
    "Before=k3s.service",
    "[Service]",
    "Type=oneshot",
    "RemainAfterExit=yes",
    "ExecStart=/bin/sh -c \"ip addr replace ${var.tinkerbell_ip}/32 dev $$(ip -4 route show default | awk '{print $$5; exit}')\"",
    "[Install]",
    "WantedBy=multi-user.target",
    "",
  ]) : null

  bootstrap_ignition = local.pivot ? jsonencode({
    ignition = { version = "3.4.0" }
    passwd = {
      users = [for key in [local.bootstrap_authorized_key] : { name = "core", sshAuthorizedKeys = [key] } if key != null]
    }
    storage = {
      files = concat(
        [{
          path      = "/etc/hostname"
          mode      = 420 # 0644
          overwrite = true
          contents  = { source = "data:,${var.cluster_name}-bootstrap" }
        }],
        [for name, content in local.bootstrap_k3s_manifests : {
          path     = "/var/lib/rancher/k3s/server/manifests/${name}"
          mode     = 384 # 0600
          contents = { source = "data:;base64,${base64encode(content)}" }
        }],
      )
    }
    systemd = {
      units = [{ name = "tinkerbell-ip.service", enabled = true, contents = local.bootstrap_tinkerbell_ip_unit }]
    }
  }) : null
}

output "bootstrap_ignition" {
  description = "Pivot mode: what the bootstrap node runs besides k3s, as the Ignition config the provider merges into its own. Null without var.bootstrap."
  value       = local.bootstrap_ignition
}
