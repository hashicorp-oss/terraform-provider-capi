# Plan-only checks of what the module derives, against mocked providers.
# Computed attributes (refs, object names) are unknown at plan. What the
# tinkerbell_talos stack renders from these inputs (the ClusterClass, its
# templates, the install Task, Hardware) is the provider's to test; these
# runs check what the module passes it. They need the v7 provider's schema:
# a mock provider takes its schema from the real one.

mock_provider "capi" {}
mock_provider "helm" {}

variables {
  # A mock provider cannot import (import.tf): plan the cluster as a create.
  import_existing = false

  cluster_name       = "talos"
  namespace          = "tinkerbell"
  gateway_ip         = "10.1.0.1"
  kubernetes_version = "1.36.4"
  talos_version      = "v1.13.10"
  tinkerbell_ip      = "10.1.1.111"
  virtual_ip         = "10.1.40.100"
  node_networks      = ["10.1.40.0/26"]
  pod_cidr           = "10.42.0.0/16"
  service_cidr       = "10.43.0.0/16"
  node_ip_range      = { start = "10.1.40.30", end = "10.1.40.60" }
  unifi              = { api_url = "https://10.0.0.1", site = "default", allow_insecure = true }
  unifi_api_key      = "test-key"
  extra_patches      = [{ machine = { network = { hostname = "cp" } } }]
  machine_config     = { domain = "example.org", extra_cert_sans = ["10.1.1.100"] }
  bgp                = { service_lb_cidrs = ["10.1.1.64/26", "104.191.234.24/29"] }

  image_factory = {
    extensions        = ["siderolabs/iscsi-tools"]
    extra_kernel_args = ["console=tty0", "net.ifnames=0"]
    bootloader        = "sd-boot"
  }

  # The cluster-bootstrap fixtures as they are.
  control_plane_nodes = [
    {
      name       = "talos-10-1-40-32", machine_type = "controlplane", arch = "arm64"
      interfaces = [{ mac = "88:a2:9e:87:76:6c", ip = "10.1.40.32" }]
      disks      = [{ device = "/dev/nvme0n1" }]
      bmc        = { host = "10.0.80.1", insecure_tls = true, port = 443, auth = { username = "admin", password = "admin" } }
    },
    {
      name       = "talos-10-1-40-33", machine_type = "controlplane", arch = "arm64"
      interfaces = [{ mac = "88:a2:9e:a6:3f:b1", ip = "10.1.40.33" }]
      disks      = [{ device = "/dev/nvme0n1" }]
      bmc        = { host = "10.0.80.2", insecure_tls = true, port = 443, auth = { username = "admin", password = "admin" } }
    },
  ]

  worker_nodes = [
    {
      name       = "talos-b8-ae-ed-76-79-61", machine_type = "worker", arch = "amd64"
      interfaces = [{ mac = "b8:ae:ed:76:79:61", ipxe_binary = "snp-x86_64.efi" }]
      disks      = [{ device = "/dev/sda" }]
      bmc        = { host = "10.0.197.82", insecure_tls = true, port = 443, auth = { username = "admin", password = "admin" } }
    },
    {
      name       = "talos-f4-4d-30-6f-a7-93", machine_type = "worker", arch = "amd64"
      interfaces = [{ mac = "f4:4d:30:6f:a7:93" }]
      disks      = [{ device = "/dev/sda" }]
      bmc        = { host = "10.0.199.135", insecure_tls = true, port = 443, auth = { username = "admin", password = "admin" } }
    },
    {
      name       = "talos-pi-worker", machine_type = "worker", arch = "arm64"
      interfaces = [{ mac = "88:a2:9e:00:00:01" }]
      disks      = [{ device = "/dev/nvme0n1" }]
      bmc        = { host = "10.0.80.9", insecure_tls = true, port = 443 }
    },
  ]

  worker_deployments = {
    amd64 = {
      allow_discovered = true
      image_factory    = { extensions = ["siderolabs/nvme-cli"], extra_kernel_args = ["console=tty0", "console=ttyACM0", "net.ifnames=0"] }
      extra_patches    = ["machine:\n  kubelet:\n    extraArgs:\n      node-labels: pool=amd64\n"]
      autoscaling      = { enabled = true, min_size = 1, max_size = 2 }
    }
    arm64 = {
      image_factory = { extensions = ["siderolabs/iscsi-tools"], extra_kernel_args = ["console=tty0", "net.ifnames=0"], bootloader = "sd-boot" }
    }
  }
}

run "ip_pool_is_named_after_the_cluster" {
  command = plan

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[1]).metadata.name == "talos-nodes" && capi_cluster.this.addresses.pool.name == "talos-nodes"
    error_message = "the IPPool keeps its <cluster>-nodes name, and the cluster draws every machine's address from it"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[1]).spec.prefix == 16 && yamldecode(capi_cluster.this.manifests.management[1]).spec.preAllocations["talos-10-1-40-32-talos-nodes"] == "10.1.40.32"
    error_message = "the pool carries the prefix length and pins every addressed node by its claim name"
  }

  assert {
    condition     = !contains(keys(yamldecode(capi_cluster.this.manifests.management[1]).spec.preAllocations), "talos-b8-ae-ed-76-79-61-talos-nodes")
    error_message = "an unpinned node leaves its address to the IPAM claim"
  }

  assert {
    condition     = length(nonsensitive(capi_cluster.this.manifests.secrets)) == 1 && yamldecode(nonsensitive(capi_cluster.this.manifests.secrets)[0]).metadata.name == "unifi-credentials" && contains(keys(yamldecode(nonsensitive(capi_cluster.this.manifests.secrets)[0]).data), "apiKey")
    error_message = "the UniFi credentials are the cluster's only sensitive manifest: the BMC credentials go with the machines"
  }
}

run "machines_carry_their_board_and_bmc" {
  command = plan

  assert {
    condition     = output.node_variants["talos-10-1-40-32"] == "arm64" && output.node_variants["talos-b8-ae-ed-76-79-61"] == "amd64"
    error_message = "every node must resolve a variant from operating_system_lookup_key, else arch"
  }

  assert {
    condition     = toset(keys(capi_cluster.this.control_plane.machines)) == toset(["talos-10-1-40-32", "talos-10-1-40-33"])
    error_message = "the control planes are the cluster's machines; replicas follow them"
  }

  assert {
    condition = (
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].mac == "88:a2:9e:87:76:6c" &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].ip == "10.1.40.32" &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].disk == "/dev/nvme0n1" &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].arch == "arm64" &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].variant == "arm64"
    )
    error_message = "a machine carries its primary MAC and address, its install disk, its architecture and variant"
  }

  assert {
    condition = (
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].bmc.host == "10.0.80.1" &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].bmc.port == 443 &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].bmc.protocol == "redfish" &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].bmc.boot_mode == "UEFI" &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].bmc.username == "admin" &&
      capi_cluster.this.control_plane.machines["talos-10-1-40-32"].bmc.credentials_version == 1
    )
    error_message = "the BMC is Redfish by default, with its user and a credentials version; the password is write-only"
  }

  assert {
    condition     = capi_node_pool.worker["arm64"].machines["talos-pi-worker"].bmc.username == null && capi_node_pool.worker["arm64"].machines["talos-pi-worker"].bmc.credentials_version == null
    error_message = "a BMC without credentials gets no user and no credentials version"
  }

  assert {
    condition     = capi_node_pool.worker["amd64"].machines["talos-b8-ae-ed-76-79-61"].ipxe_binary == "snp-x86_64.efi" && capi_node_pool.worker["amd64"].machines["talos-b8-ae-ed-76-79-61"].ip == null
    error_message = "an unpinned machine leaves its address to the pool and carries its iPXE build"
  }

  assert {
    condition = (
      capi_cluster.this.network.nodes.prefix == 16 &&
      capi_cluster.this.network.nodes.gateway == "10.1.0.1" &&
      capi_cluster.this.network.nodes.nameservers == tolist(["10.1.0.1", "1.1.1.1"]) &&
      capi_cluster.this.network.nodes.routes[0].destination == "10.1.40.100/32" &&
      capi_cluster.this.network.nodes.routes[0].gateway == "10.1.0.1"
    )
    error_message = "every machine's network seed has the node prefix, the gateway, default nameservers and the VIP route"
  }
}

run "an_intel_amt_bmc_speaks_amt" {
  command = plan

  variables {
    worker_nodes = [
      {
        name       = "talos-88-ae-dd-75-3d-a0", machine_type = "worker", arch = "amd64", operating_system_lookup_key = "amd64_intel"
        interfaces = [{ mac = "88:ae:dd:75:3d:a0" }]
        disks      = [{ device = "/dev/nvme0n1" }]
        bmc = {
          host             = "10.1.40.38", port = 16993, insecure_tls = true
          provider_options = { intelAMT = { port = 16993, hostScheme = "https" }, preferredOrder = ["IntelAMT"] }
          auth             = { username = "admin", password = "admin" }
        }
      },
    ]
    worker_deployments = {
      amd64_intel = { image_factory = { extensions = ["siderolabs/i915"] } }
    }
  }

  assert {
    condition     = capi_node_pool.worker["amd64_intel"].machines["talos-88-ae-dd-75-3d-a0"].bmc.protocol == "intel_amt" && capi_node_pool.worker["amd64_intel"].machines["talos-88-ae-dd-75-3d-a0"].bmc.port == 16993
    error_message = "a node whose provider_options name intelAMT speaks Intel AMT on its BMC port"
  }

  assert {
    condition     = capi_node_pool.worker["amd64_intel"].name == "amd64-intel" && capi_node_pool.worker["amd64_intel"].class == "amd64_intel"
    error_message = "the topology entry is named with hyphens and the worker class keeps the underscore"
  }
}

run "rejects_an_unknown_variant" {
  command = plan

  variables {
    worker_deployments = {
      gpu = {
        variant       = "riscv"
        image_factory = { extensions = [] }
      }
    }
  }

  expect_failures = [var.worker_deployments]
}

run "rejects_a_bad_bootloader_on_a_deployment" {
  command = plan

  variables {
    worker_deployments = {
      amd64 = {
        image_factory = { bootloader = "syslinux" }
      }
    }
  }

  expect_failures = [var.worker_deployments]
}

run "rejects_an_unpinned_talos_version" {
  command = plan

  variables {
    talos_version = "latest"
  }

  expect_failures = [var.talos_version]
}

run "rejects_a_pinned_ip_outside_the_pool" {
  command = plan

  variables {
    node_ip_range = { start = "10.1.40.40", end = "10.1.40.60" }
  }

  expect_failures = [capi_cluster.this]
}

run "rejects_a_worker_no_pool_claims" {
  command = plan

  variables {
    worker_deployments = {
      amd64 = { image_factory = { extensions = [] } }
    }
  }

  expect_failures = [capi_cluster.this]
}

run "pools_default_replicas_from_matching_nodes" {
  command = plan

  assert {
    condition     = output.node_pools["arm64"].replicas == 1 && output.node_pools["amd64"].replicas == 2
    error_message = "replicas must default to the count of worker nodes whose variant matches the pool"
  }

  assert {
    condition     = toset(keys(capi_node_pool.worker["amd64"].machines)) == toset(["talos-b8-ae-ed-76-79-61", "talos-f4-4d-30-6f-a7-93"]) && toset(keys(capi_node_pool.worker["arm64"].machines)) == toset(["talos-pi-worker"])
    error_message = "a pool's machines are the worker nodes of its variant"
  }

  assert {
    condition     = capi_node_pool.worker["amd64"].replicas == null && capi_node_pool.worker["amd64"].autoscaling.max == 2
    error_message = "an autoscaled pool leaves replicas to the autoscaler"
  }

  assert {
    condition     = capi_node_pool.worker["arm64"].replicas == 1 && capi_node_pool.worker["arm64"].autoscaling == null
    error_message = "a fixed pool sets replicas and no autoscaling"
  }

  assert {
    condition = (
      capi_node_pool.worker["amd64"].class == "amd64" && capi_node_pool.worker["amd64"].variant == "amd64" &&
      capi_node_pool.worker["amd64"].allow_discovered == true && capi_node_pool.worker["arm64"].allow_discovered == false &&
      capi_node_pool.worker["amd64"].rollout.max_surge == 0
    )
    error_message = "each pool owns its worker class, selects its variant (and discovered boards where asked) and never surges"
  }

  assert {
    condition = (
      capi_node_pool.worker["amd64"].talos.image.extra_kernel_args[1] == "console=ttyACM0" &&
      length(capi_node_pool.worker["arm64"].talos.config_patches) == 13 &&
      length(capi_node_pool.worker["amd64"].talos.config_patches) == 14 &&
      strcontains(capi_node_pool.worker["amd64"].talos.config_patches[13], "pool=amd64")
    )
    error_message = "each pool carries its own schematic and the worker configuration followed by its own patches"
  }
}

run "cluster_takes_the_stack_inputs" {
  command = plan

  assert {
    condition = (
      capi_cluster.this.stack.tinkerbell_talos.talos.version == "v1.13.10" &&
      capi_cluster.this.stack.tinkerbell_talos.talos.image.bootloader == "sd-boot" &&
      capi_cluster.this.stack.tinkerbell_talos.tinkerbell.address == "10.1.1.111" &&
      capi_cluster.this.stack.tinkerbell_talos.tinkerbell.actions.tag == "cc07c6e48b97d1fe4b3ae106875df4046d10d10f"
    )
    error_message = "the stack takes the pinned Talos version, the control planes' schematic, the Tinkerbell address and the pinned actions"
  }

  assert {
    condition     = strcontains(nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches[19]), "hostname: \"cp\"")
    error_message = "the caller's patches follow the generated configuration, rendered with bare keys"
  }

  assert {
    condition     = capi_cluster.this.control_plane.rollout.strategy == "RollingUpdate" && capi_cluster.this.control_plane.health_check.remediation.enabled == false
    error_message = "the control plane rolls in place and is never re-imaged automatically"
  }

  assert {
    condition     = capi_cluster.this.kubernetes_version == "v1.36.4" && capi_cluster.this.network.endpoint.host == "10.1.40.100" && capi_cluster.this.network.pods[0] == "10.42.0.0/16"
    error_message = "the version carries a v prefix; the VIP and the pod CIDR stay on the Cluster"
  }

  assert {
    condition     = capi_cluster.this.management == null && capi_cluster.this.bootstrap == null && capi_cluster.this.providers == null
    error_message = "an imported cluster is self-hosted, has no bootstrap and leaves its providers alone"
  }

  assert {
    condition     = length(capi_cluster.this.manifests.management) == 2 && yamldecode(capi_cluster.this.manifests.management[0]).kind == "Instance"
    error_message = "the environment objects are the IPAM instance and pool; the stack renders the install Task"
  }

  assert {
    condition     = capi_cluster.this.deletion_protection == true
    error_message = "a plan that destroys or replaces the cluster is refused"
  }
}

run "control_planes_originate_the_endpoint" {
  command = plan

  assert {
    condition     = length(nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches)) == 26
    error_message = "the control plane carries the generated configuration (19), the caller's patch and the six BGP documents, one patch each"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches) :
      strcontains(p, "talos-vip-watcher") && strcontains(p, "--vip=10.1.40.100/32") && strcontains(p, "--iface=vip-api")
    ])
    error_message = "talos-vip-watcher binds the cluster endpoint to the VIP link"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches) :
      strcontains(p, "name: \"fabric\"") && strcontains(p, "- \"vip-api\"") && strcontains(p, "10.1.1.64/26") && strcontains(p, "address: \"10.1.0.1\"") && !strcontains(p, "routerID")
    ])
    error_message = "the fabric advertises the VIP link, imports the LoadBalancer pools, peers with the gateway and derives its router-id"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches) :
      strcontains(p, "name: \"workload\"") && strcontains(p, "passive: true") && strcontains(p, "localASN: 4200000002") && strcontains(p, "peerASN: 4200000003")
    ])
    error_message = "the workload instance waits for Cilium on the veth, with 4-byte ASNs rendered as integers"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches) :
      strcontains(p, "advertisedSubnets") && strcontains(p, "10.1.40.0/26")
    ])
    error_message = "etcd is pinned to the node network"
  }

  assert {
    condition     = alltrue([for name, pool in capi_node_pool.worker : !anytrue([for p in pool.talos.config_patches : strcontains(p, "BGPInstanceConfig")])])
    error_message = "workers carry no BGP documents"
  }

  assert {
    condition     = output.bgp.talos_address == "fda1:b2c3:d4e5:1::1" && output.bgp.cilium_address == "fda1:b2c3:d4e5:1::" && output.bgp.api_vip == "10.1.40.100"
    error_message = "Cilium dials the VRF end of the veth and sources from its own end"
  }

  assert {
    condition     = length(helm_release.cilium_bgp) == 0
    error_message = "Cilium's objects are not delivered unless asked for"
  }

  assert {
    condition     = capi_cluster.this.cni == null
    error_message = "Cilium is not installed unless asked for"
  }
}

run "machine_configuration_as_config_patches_renders_it" {
  command = plan

  assert {
    condition = (
      strcontains(nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches[0]), "heartbeat-interval: \"500\"") &&
      strcontains(nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches[0]), "kubernetesTalosAPIAccess") &&
      strcontains(nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches[1]), "kind: \"SysctlConfig\"")
    )
    error_message = "the control planes get the v1alpha1 patch (etcd, the features) first, then one patch per document"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches) :
      strcontains(p, "kind: \"KubeAPIServerConfig\"") && strcontains(p, "- \"talos.example.org\"") && strcontains(p, "- \"10.1.1.100\"") && strcontains(p, "MutatingAdmissionPolicy=true")
    ])
    error_message = "the API certificate names the cluster's DNS name and the extra SANs; 1.36 takes the default feature gates"
  }

  assert {
    condition = (
      !strcontains(capi_node_pool.worker["arm64"].talos.config_patches[0], "kubernetesTalosAPIAccess") &&
      !strcontains(capi_node_pool.worker["arm64"].talos.config_patches[0], "etcd") &&
      !anytrue([for p in capi_node_pool.worker["arm64"].talos.config_patches : strcontains(p, "KubeAPIServerConfig")])
    )
    error_message = "workers get neither the control plane's etcd and Talos API access nor its static-pod documents"
  }

  assert {
    condition     = output.local_path_volume.path == "/var/mnt/local-path" && anytrue([for p in nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches) : strcontains(p, "kind: \"UserVolumeConfig\"") && strcontains(p, "name: \"local-path\"")])
    error_message = "the user volume the configuration creates is the path local-path-provisioner is pointed at"
  }
}

run "bgp_off_renders_no_documents" {
  command = plan

  variables {
    bgp = { enabled = false }
  }

  assert {
    condition     = length(nonsensitive(capi_cluster.this.stack.tinkerbell_talos.talos.config_patches)) == 20
    error_message = "without BGP the control plane carries the generated configuration and the caller's patch"
  }

  assert {
    condition     = output.bgp.enabled == false && output.bgp.talos_address == "" && output.bgp.api_vip == ""
    error_message = "no BGP endpoints without BGP, in the shape cluster-bootstrap's core takes"
  }
}

run "cilium_peering_delivers_the_cilium_objects" {
  command = plan

  variables {
    bgp = { service_lb_cidrs = ["10.1.1.64/26"], cilium_peering = true }
  }

  assert {
    condition     = helm_release.cilium_bgp[0].name == "talos-cilium-bgp" && endswith(helm_release.cilium_bgp[0].chart, "/charts/manifests")
    error_message = "the objects reach the cluster as one release of the local chart"
  }

  assert {
    condition = (
      toset([for o in yamldecode(helm_release.cilium_bgp[0].values[0]).objects : o.kind]) == toset(["CiliumBGPClusterConfig", "CiliumBGPPeerConfig", "CiliumBGPAdvertisement"]) &&
      alltrue([
        for s in ["\"peerAddress\":\"fda1:b2c3:d4e5:1::1\"", "\"localASN\":4200000003", "\"sourceInterface\":\"veth-workload\""] :
        strcontains(jsonencode(yamldecode(helm_release.cilium_bgp[0].values[0]).objects), s)
      ])
    )
    error_message = "Cilium peers with the local workload instance from its veth end; no pool without load_balancer_cidrs"
  }
}

# cluster-bootstrap's pools: the general one, written verbatim as the live
# object has it (host bits and all), and the public /29, which the fabric
# re-originates but the general pool leaves to the public Gateway's own pool.
run "cilium_peering_delivers_the_pool" {
  command = plan

  variables {
    bgp = {
      service_lb_cidrs    = ["10.1.1.64/26", "104.191.234.24/29"]
      load_balancer_cidrs = ["10.1.1.100/26"]
      cilium_peering      = true
    }
  }

  assert {
    condition = anytrue([
      for o in yamldecode(helm_release.cilium_bgp[0].values[0]).objects :
      o.kind == "CiliumLoadBalancerIPPool" && o.spec.blocks == [{ cidr = "10.1.1.100/26" }]
    ])
    error_message = "the pool carries exactly load_balancer_cidrs"
  }
}

run "rejects_a_pool_the_fabric_does_not_reoriginate" {
  command = plan

  variables {
    bgp = {
      service_lb_cidrs    = ["10.1.1.64/26"]
      load_balancer_cidrs = ["10.1.1.0/24"]
      cilium_peering      = true
    }
  }

  expect_failures = [var.bgp]
}

run "cilium_is_the_stack_cni" {
  command = plan

  variables {
    cilium = { version = "1.20.2" }
  }

  assert {
    condition     = capi_cluster.this.cni.cilium.version == "1.20.2" && capi_cluster.this.cni.cilium.repository == "oci://quay.io/cilium/charts"
    error_message = "the chart comes from quay at the pinned version"
  }

  assert {
    condition = (
      yamldecode(capi_cluster.this.cni.cilium.values).bgpControlPlane.enabled == true &&
      yamldecode(capi_cluster.this.cni.cilium.values).ipam.operator.clusterPoolIPv4PodCIDRList == ["10.42.0.0/16"]
    )
    error_message = "the BGP control plane is on and node pod CIDRs come from the prefix the fabric imports"
  }

  assert {
    condition     = !can(yamldecode(capi_cluster.this.cni.cilium.values).k8sServicePort) && !can(yamldecode(capi_cluster.this.cni.cilium.values).kubeProxyReplacement)
    error_message = "Talos' requirements are the stack's, merged under these values"
  }

  assert {
    condition     = length(capi_cluster.this.manifests.management) == 2
    error_message = "Cilium is not a manifest of the cluster any more"
  }
}

run "cilium_values_replace_by_top_level_key" {
  command = plan

  variables {
    cilium = {
      version = "1.20.2"
      values  = { routingMode = "native", ipam = { mode = "kubernetes" } }
    }
  }

  assert {
    condition     = yamldecode(capi_cluster.this.cni.cilium.values).routingMode == "native"
    error_message = "a new key is added"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.cni.cilium.values).ipam == { mode = "kubernetes" }
    error_message = "a key the module sets is replaced whole, not merged into"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.cni.cilium.values).bgpControlPlane.enabled == true
    error_message = "keys not given keep the module's values"
  }
}

run "rejects_a_vip_inside_the_node_pool" {
  command = plan

  variables {
    node_ip_range = { start = "10.1.40.30", end = "10.1.40.120" }
  }

  expect_failures = [capi_cluster.this]
}

run "rejects_a_vip_below_a_control_plane" {
  command = plan

  variables {
    virtual_ip = "10.1.40.20"
  }

  expect_failures = [capi_cluster.this]
}

run "rejects_a_vip_inside_the_node_network" {
  command = plan

  variables {
    node_networks = ["10.1.40.0/24"]
  }

  expect_failures = [capi_cluster.this]
}

run "rejects_a_vip_inside_a_load_balancer_pool" {
  command = plan

  variables {
    bgp = { service_lb_cidrs = ["10.1.40.96/27"] }
  }

  expect_failures = [capi_cluster.this]
}

run "rejects_shared_asns" {
  command = plan

  variables {
    bgp = { cilium_asn = 65001 }
  }

  expect_failures = [var.bgp]
}

# Pivot mode: the cluster is stood up through a Fedora CoreOS node booted from
# virtual media, the stock live ISO customized by the provider, whose Ignition
# runs Tinkerbell as a k3s HelmChart on host networking and gives the node
# tinkerbell_ip. The rules a pivot must meet (a CNI, the bootstrap machine's
# BMC, one way to deliver the ISO, the bootstrap machine not the seed) are the
# provider's ValidateConfig (design §5.5), which a mock provider does not run.
run "pivot_stands_up_through_a_coreos_node" {
  command = plan

  variables {
    cilium = { version = "1.20.2" }
    bootstrap = {
      machine            = "talos-b8-ae-ed-76-79-61"
      address            = "10.1.40.50"
      serve              = { listen = "0.0.0.0:8087", url = "http://10.1.40.5:8087" }
      ssh_authorized_key = "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest bootstrap"
    }
  }

  assert {
    condition     = capi_cluster.this.management == null && capi_cluster.this.bootstrap.on_failure == "resume" && capi_cluster.this.cni.cilium.version == "1.20.2"
    error_message = "a pivot creates the cluster self-hosted, resumable, with a CNI"
  }

  assert {
    condition = (
      capi_cluster.this.bootstrap.coreos.machine.name == "talos-b8-ae-ed-76-79-61" &&
      capi_cluster.this.bootstrap.coreos.machine.mac == "b8:ae:ed:76:79:61" &&
      capi_cluster.this.bootstrap.coreos.machine.bmc.host == "10.0.197.82" &&
      capi_cluster.this.bootstrap.coreos.boot.method == "virtual_media" &&
      endswith(capi_cluster.this.bootstrap.coreos.iso.url, "fedora-coreos-44.20261023.3.1-live-iso.x86_64.iso") &&
      length(capi_cluster.this.bootstrap.coreos.iso.sha256) == 64 &&
      capi_cluster.this.bootstrap.coreos.serve.url == "http://10.1.40.5:8087" &&
      capi_cluster.this.bootstrap.coreos.address == "10.1.40.50"
    )
    error_message = "the bootstrap machine's BMC boots the stock live ISO, pinned by digest, from what the provider serves"
  }

  assert {
    condition     = [for w in capi_cluster.this.bootstrap.coreos.workloads : "${w.namespace}/${w.selector}"] == ["tinkerbell/app.kubernetes.io/instance=tinkerbell"]
    error_message = "the node's Tinkerbell is the workload waited for and scaled to zero in the handover"
  }

  assert {
    condition     = capi_cluster.this.providers.infrastructure["tinkerbell"].version == "v0.12.0" && capi_cluster.this.providers.control_plane["talos"].version == "v0.11.1" && capi_cluster.this.providers.ipam["unifi"].version == "v0.5.2"
    error_message = "clusterctl installs the providers talos runs"
  }

  assert {
    condition     = length(capi_cluster.this.manifests.management) == 3 && yamldecode(capi_cluster.this.manifests.management[2]).kind == "HelmChartProxy" && yamldecode(capi_cluster.this.manifests.management[2]).spec.chartName == "tinkerbell"
    error_message = "the cluster's own Tinkerbell comes up through CAAPH before the move; the seed's Hardware is the stack's"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[2]).spec.version == "v0.29.0"
    error_message = "the cluster's Tinkerbell is v0.29.0, the release whose v1alpha2 the stack renders and CAPT v0.12.0 needs"
  }

  assert {
    condition     = length(nonsensitive(capi_cluster.this.manifests.secrets)) == 1
    error_message = "the BMC credentials reach the node with the machines, not as manifests"
  }

  assert {
    condition     = jsondecode(output.bootstrap_ignition).ignition.version == "3.4.0" && jsondecode(output.bootstrap_ignition).passwd.users[0].sshAuthorizedKeys[0] == "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAItest bootstrap"
    error_message = "the debugging key reaches core; the provider itself never logs in"
  }

  assert {
    condition = (
      jsondecode(output.bootstrap_ignition).systemd.units[0].name == "tinkerbell-ip.service" &&
      strcontains(jsondecode(output.bootstrap_ignition).systemd.units[0].contents, "ip addr replace 10.1.1.111/32 dev $$(ip -4 route show default | awk '{print $$5; exit}')") &&
      strcontains(jsondecode(output.bootstrap_ignition).systemd.units[0].contents, "Before=k3s.service")
    )
    error_message = "the node holds tinkerbell_ip itself before k3s starts, with systemd's $ doubled"
  }

  assert {
    condition     = [for f in jsondecode(output.bootstrap_ignition).storage.files : f.path if startswith(f.path, "/var/lib/rancher/k3s/server/manifests/")] == ["/var/lib/rancher/k3s/server/manifests/tinkerbell.yaml"]
    error_message = "Tinkerbell is the only stack the node starts, as a k3s auto-deployed manifest"
  }

  assert {
    condition = alltrue([
      for f in jsondecode(output.bootstrap_ignition).storage.files : (
        yamldecode(yamldecode(base64decode(trimprefix(f.contents.source, "data:;base64,"))).spec.valuesContent).deployment.hostNetwork == true &&
        yamldecode(yamldecode(base64decode(trimprefix(f.contents.source, "data:;base64,"))).spec.valuesContent).service.type == "ClusterIP" &&
        yamldecode(yamldecode(base64decode(trimprefix(f.contents.source, "data:;base64,"))).spec.valuesContent).deployment.envs.globals.bindAddress == "0.0.0.0" &&
        yamldecode(yamldecode(base64decode(trimprefix(f.contents.source, "data:;base64,"))).spec.valuesContent).deployment.envs.tootles.instanceEndpoint == true
      ) if endswith(f.path, "/tinkerbell.yaml")
    ])
    error_message = "the node's Tinkerbell runs on host networking, bound to every address, behind a ClusterIP Service, serving the per-Hardware NoCloud path"
  }
}

run "pivot_rejects_an_unknown_bootstrap_machine" {
  command = plan

  variables {
    cilium = { version = "1.20.2" }
    bootstrap = {
      machine = "talos-not-a-node"
      address = "10.1.40.50"
      upload  = true
    }
  }

  expect_failures = [capi_cluster.this]
}

run "pivot_uploads_the_iso_to_the_bmc" {
  command = plan

  variables {
    cilium = { version = "1.20.2" }
    bootstrap = {
      machine = "talos-b8-ae-ed-76-79-61"
      address = "10.1.40.50"
      upload  = true
    }
  }

  assert {
    condition     = capi_cluster.this.bootstrap.coreos.upload == true && capi_cluster.this.bootstrap.coreos.serve == null
    error_message = "with upload the provider pushes the ISO to the BMC and serves nothing"
  }
}
