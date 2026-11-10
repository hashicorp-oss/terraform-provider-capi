# Pivot mode: stand the cluster up through a disposable Kairos node instead of
# managing it on an existing management cluster (var.bootstrap, null by
# default). capi_cluster.this becomes self-managed and runs the pivot:
#
#   1. The BMC of var.bootstrap.machine boots the Kairos live ISO from virtual
#      media. The ISO embeds bootstrap_cloud_config (output below): k3s, and as
#      a k3s HelmChart manifest Tinkerbell on host networking. The node also
#      holds tinkerbell_ip as a second address, so its Tinkerbell answers on
#      the address the iPXE script and the install Task's metadata URL name,
#      before and after the pivot. Tootles finds a machine's user data by its
#      Hardware's lookupID, so the address a request comes from never matters.
#   2. The provider waits for SSH and k3s, runs clusterctl init with the
#      providers below, and waits for the node's Tinkerbell.
#   3. The management manifests go on: the IPAM instance and pool, the install
#      Task, Cilium, the seed control plane's Hardware with its BMC Secret, and
#      the cluster's own Tinkerbell. Then the cluster objects.
#   4. The node's Tinkerbell installs the one machine it knows, the first
#      control plane, which matches the control-plane hardwareAffinity. The
#      other control planes wait for Hardware the node never sees.
#   5. Once that control plane is initialized the Cluster is paused, in-flight
#      workflows finish, and the node's Tinkerbell is scaled to zero
#      (kairos.workloads): nothing on the node answers DHCP any more. CAAPH
#      brings up Cilium and the cluster's own Tinkerbell, and the provider waits
#      for them. tinkerbell_ip stays on the node until it is powered off, but
#      no machine boots in between: the Cluster is paused, and the other
#      Hardware only exists once the create has returned.
#   6. clusterctl init on the cluster, clusterctl move, the management
#      manifests again on the cluster, then the node's media is ejected and the
#      node powered off.
#
# After the create, every other Hardware (the Kairos machine among them) and
# the worker groups build from capi_cluster.this.ref on the cluster itself,
# whose Tinkerbell provisions the remaining control planes and the workers.

variable "bootstrap" {
  description = <<-EOT
    Stand the cluster up through a disposable Kairos node and pivot into it,
    instead of managing it on the existing management cluster var.management
    names. Null (the default) keeps that management cluster, and import.tf
    adopts the live objects.

    `machine` is the node (from control_plane_nodes or worker_nodes) whose BMC
    boots the ISO; it must not be the first control plane, which the node
    provisions. `iso` is the AuroraBoot image built from the
    bootstrap_cloud_config output, served over http(s) for virtual media.
    `address` is the static address the live node answers on: reserve it for
    the machine's MAC in DHCP. `ssh` is the login: the public key goes into the
    cloud-config, the private key is how the provider logs in. Give each as
    content (`private_key`, `authorized_key`) or as a file path
    (`private_key_file`, `authorized_key_file`; a .tfvars file cannot call
    file()). `boot` is passed to management.bootstrap.boot (`method =
    "manual"` boots the ISO by hand).
  EOT
  type = object({
    machine = string
    iso     = string
    address = string
    ssh = object({
      user                = optional(string, "kairos")
      private_key         = optional(string)
      private_key_file    = optional(string)
      authorized_key      = optional(string)
      authorized_key_file = optional(string)
    })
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

  # The SSH keys, given as content or read from a file; null when neither
  # resolves (a precondition in cluster.tf says which).
  bootstrap_private_key = !local.pivot ? null : try(
    var.bootstrap.ssh.private_key != null ? var.bootstrap.ssh.private_key : file(pathexpand(var.bootstrap.ssh.private_key_file)),
    null,
  )
  bootstrap_authorized_key = !local.pivot ? null : try(
    trimspace(var.bootstrap.ssh.authorized_key != null ? var.bootstrap.ssh.authorized_key : file(pathexpand(var.bootstrap.ssh.authorized_key_file))),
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
        version      = "v0.10.3"
        fetch_config = { url = "https://github.com/sidero-community/cluster-api-bootstrap-provider-talos/releases/v0.10.3/bootstrap-components.yaml" }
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
      }
    }
    # CAAPH, which installs Cilium and the cluster's own Tinkerbell.
    addon = { helm = { version = "v0.6.4" } }
  }

  kairos_bootstrap = local.pivot ? {
    type = "kairos"
    # Its BMC boots the ISO; the inventory entry below supplies it.
    machine = var.bootstrap.machine
    # A failed run keeps what exists and the next apply continues from
    # status.phase.
    on_failure = "resume"
    boot       = var.bootstrap.boot
    kairos = {
      iso     = var.bootstrap.iso
      address = var.bootstrap.address
      ssh     = { user = var.bootstrap.ssh.user, private_key = local.bootstrap_private_key }
      # What the cloud-config starts: waited for before the cluster objects,
      # scaled to zero in the handover.
      workloads = [
        { namespace = "tinkerbell", selector = "app.kubernetes.io/instance=tinkerbell" },
      ]
    }
  } : null

  # The Kairos machine's BMC, for the provider to boot the ISO. manage = false:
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

  # On the Kairos node: requests reach the host-network pod directly, on the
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
          publicIpv4 = var.tinkerbell_ip
          bindAddr   = "0.0.0.0"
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

# The live node's cloud-config. k3s auto-deploys every manifest in its
# manifests directory, HelmCharts included; the files are written at boot,
# in RAM like the rest of the live system. Once the network is up the node
# takes tinkerbell_ip as a /32 on its default-route interface.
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

  bootstrap_cloud_config = local.pivot ? join("", ["#cloud-config\n", yamlencode({
    hostname = "${var.cluster_name}-bootstrap"
    users = [{
      name                = var.bootstrap.ssh.user
      groups              = ["admin"] # passwordless sudo: the provider falls back to `sudo -n cat` for the kubeconfig
      ssh_authorized_keys = [local.bootstrap_authorized_key]
    }]
    k3s = {
      enabled = true
      args = [
        "--tls-san=${var.bootstrap.address}", # the provider rewrites the kubeconfig server to it
        "--write-kubeconfig-mode=644",        # lets the SSH user read /etc/rancher/k3s/k3s.yaml
        "--disable=traefik",
      ]
    }
    stages = {
      network = [{
        name     = "tinkerbell_ip on the default-route interface"
        commands = ["ip addr replace ${var.tinkerbell_ip}/32 dev \"$(ip -4 route show default | awk '{print $5; exit}')\""]
      }]
      boot = [{
        name = "The bootstrap stack: Tinkerbell"
        files = [for name, content in local.bootstrap_k3s_manifests : {
          path        = "/var/lib/rancher/k3s/server/manifests/${name}"
          permissions = 384 # 0600
          content     = content
        }]
      }]
    }
  })]) : null
}

output "bootstrap_cloud_config" {
  description = "Pivot mode: the Kairos cloud-config to build the bootstrap ISO from (README, \"Pivot mode\"). Null without var.bootstrap."
  value       = local.bootstrap_cloud_config
}
