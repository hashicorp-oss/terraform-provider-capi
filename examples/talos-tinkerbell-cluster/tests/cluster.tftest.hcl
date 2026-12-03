# Plan-only checks of what the module derives, against mocked providers.
# Computed attributes (refs, revision names) are unknown at plan; the
# provider's own tests cover how they are computed.

mock_provider "capi" {}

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
    condition     = yamldecode(capi_cluster.this.manifests.management[1]).metadata.name == "talos-nodes"
    error_message = "the IPPool must keep its <cluster>-nodes name; every machine template draws from it"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[1]).spec.prefix == 16 && yamldecode(capi_cluster.this.manifests.management[1]).spec.preAllocations["talos-10-1-40-32-talos-nodes"] == "10.1.40.32"
    error_message = "the pool carries the prefix length and pins every addressed node by its claim name"
  }

  assert {
    condition     = !contains(keys(yamldecode(capi_cluster.this.manifests.management[1]).spec.preAllocations), "talos-b8-ae-ed-76-79-61-talos-nodes")
    error_message = "an unpinned node leaves its address to the IPAM claim"
  }
}

run "hardware_carries_role_variant_and_adoption" {
  command = plan

  assert {
    condition     = output.node_variants["talos-10-1-40-32"] == "arm64" && output.node_variants["talos-b8-ae-ed-76-79-61"] == "amd64"
    error_message = "every node must resolve a variant from operating_system_lookup_key, else arch"
  }

  assert {
    condition     = capi_object.hardware["talos-10-1-40-32"].api_version == "tinkerbell.org/v1alpha2" && capi_object.hardware["talos-10-1-40-32"].kind == "Hardware"
    error_message = "the Hardware is Tinkerbell's v1alpha2, the version it stores"
  }

  assert {
    condition     = capi_object.hardware["talos-10-1-40-32"].annotations["v1alpha1.tinkerbell.org/provisioned"] == "true" && !contains(keys(capi_object.hardware["talos-10-1-40-33"].annotations), "v1alpha1.tinkerbell.org/provisioned")
    error_message = "only the node already running the cluster is marked provisioned, so CAPT adopts it instead of imaging it"
  }

  assert {
    condition     = capi_object.hardware["talos-b8-ae-ed-76-79-61"].labels["tinkerbell.org/variant"] == "amd64" && capi_object.hardware["talos-b8-ae-ed-76-79-61"].labels["tinkerbell.org/role"] == "worker"
    error_message = "worker classes select Hardware by role and variant labels"
  }

  assert {
    condition = (
      capi_object.hardware["talos-10-1-40-32"].annotations["tinkerbell.org/talos-arch"] == "arm64" &&
      !contains(keys(capi_object.hardware["talos-10-1-40-32"].annotations), "tinkerbell.org/talos-schematic") &&
      !contains(keys(capi_object.hardware["talos-10-1-40-32"].annotations), "tinkerbell.org/talos-version")
    )
    error_message = "the install Task reads the architecture from the Hardware; the schematic and version come from the installer CABPT renders"
  }

  assert {
    condition = (
      local.hardware_network["talos-10-1-40-32"]["88:a2:9e:87:76:6c"].ipam.ipv4.address == "10.1.40.32" &&
      local.hardware_network["talos-10-1-40-32"]["88:a2:9e:87:76:6c"].ipam.ipv4.prefix == "16" &&
      local.hardware_network["talos-10-1-40-32"]["88:a2:9e:87:76:6c"].ipam.ipv4.hostname == "talos-10-1-40-32" &&
      local.hardware_network["talos-10-1-40-32"]["88:a2:9e:87:76:6c"].ipam.ipv4.classlessStaticRoutes[0].destinationDescriptor == "10.1.40.100/32" &&
      local.hardware_network["talos-10-1-40-32"]["88:a2:9e:87:76:6c"].ipam.ipv4.nameservers[0] == "10.1.0.1" && local.hardware_network["talos-10-1-40-32"]["88:a2:9e:87:76:6c"].ipam.ipv4.nameservers[1] == "1.1.1.1" &&
      local.hardware_network["talos-10-1-40-32"]["88:a2:9e:87:76:6c"].netboot.disabled == true
    )
    error_message = "a pinned node's seed carries its address, and the node already running the cluster is kept off PXE"
  }

  assert {
    condition = (
      try(local.hardware_network["talos-b8-ae-ed-76-79-61"]["b8:ae:ed:76:79:61"].ipam.ipv4.address, null) == null &&
      try(local.hardware_network["talos-b8-ae-ed-76-79-61"]["b8:ae:ed:76:79:61"].netboot.disabled, null) == null &&
      local.hardware_network["talos-b8-ae-ed-76-79-61"]["b8:ae:ed:76:79:61"].netboot.ipxe.binary == "snp-x86_64.efi"
    )
    error_message = "an unpinned node's seed leaves the address to CAPT, the netboot flag to Tinkerbell, and carries its iPXE build under its MAC"
  }

  assert {
    condition = (
      capi_object.hardware["talos-10-1-40-32"].spec.bmc.connection.host == "10.0.80.1" &&
      capi_object.hardware["talos-10-1-40-32"].spec.bmc.connection.port == 443 &&
      capi_object.hardware["talos-10-1-40-32"].spec.bmc.connection.credentialsRef.name == "talos-10-1-40-32-auth" &&
      capi_object.hardware["talos-10-1-40-32"].spec.bmc.bootMode == "UEFI"
    )
    error_message = "the BMC connection is embedded in the Hardware and names its <node>-auth Secret"
  }

  assert {
    condition     = try(capi_object.hardware["talos-pi-worker"].spec.bmc.connection.credentialsRef, null) == null && !contains([for s in nonsensitive(capi_cluster.this.manifests.secrets) : yamldecode(s).metadata.name], "talos-pi-worker-auth")
    error_message = "a BMC without credentials gets no Secret and no credentialsRef"
  }

  assert {
    condition = alltrue([
      for s in [for s in nonsensitive(capi_cluster.this.manifests.secrets) : yamldecode(s) if yamldecode(s).metadata.name == "talos-10-1-40-32-auth"] :
      s.kind == "Secret" && s.type == "kubernetes.io/basic-auth" && s.metadata.namespace == "tinkerbell" && sort(keys(s.data)) == tolist(["password", "username"]) && length(base64decode(s.data.username)) > 0
    ]) && length([for s in nonsensitive(capi_cluster.this.manifests.secrets) : s if yamldecode(s).metadata.name == "talos-10-1-40-32-auth"]) == 1
    error_message = "the credentials are a basic-auth Secret named after the node, a sensitive manifest of the cluster with base64 data"
  }

  assert {
    condition     = yamldecode(nonsensitive(capi_cluster.this.manifests.secrets)[0]).metadata.name == "unifi-credentials" && contains(keys(yamldecode(nonsensitive(capi_cluster.this.manifests.secrets)[0]).data), "apiKey")
    error_message = "the UniFi credentials the IPAM instance reads are the cluster's first sensitive manifest"
  }

  assert {
    condition     = capi_object.hardware["talos-b8-ae-ed-76-79-61"].spec.agentID == "b8:ae:ed:76:79:61" && capi_object.hardware["talos-b8-ae-ed-76-79-61"].spec.instance.lookupID == "b8:ae:ed:76:79:61"
    error_message = "the agent and Tootles lookup IDs are the primary interface's MAC"
  }

  assert {
    condition     = alltrue([for name, h in capi_object.hardware : try(h.spec.arch, null) == null])
    error_message = "spec.arch is not rendered: Tinkerbell drops it on its next write, and it would plan a change on every run"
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

run "groups_default_replicas_from_matching_nodes" {
  command = plan

  assert {
    condition     = output.worker_deployments["arm64"].replicas == 1 && output.worker_deployments["amd64"].replicas == 2
    error_message = "replicas must default to the count of worker nodes whose variant matches the group"
  }

  assert {
    condition     = capi_machine_deployment.worker["amd64"].replicas == null && capi_machine_deployment.worker["amd64"].autoscaling.max == 2
    error_message = "an autoscaled group leaves replicas to the autoscaler"
  }

  assert {
    condition     = capi_machine_deployment.worker["arm64"].replicas == 1 && capi_machine_deployment.worker["arm64"].autoscaling == null
    error_message = "a fixed group sets replicas and no autoscaling"
  }

  assert {
    condition     = capi_machine_deployment.worker["amd64"].class.name == "amd64" && capi_machine_deployment.worker["amd64"].rollout.max_surge == 0
    error_message = "each group instantiates its own worker class and never surges"
  }

  assert {
    condition = (
      capi_machine_deployment.worker["amd64"].class.variables.imageFactory.extraKernelArgs[1] == "console=ttyACM0" &&
      length(capi_machine_deployment.worker["arm64"].class.variables.workerStrategicPatches) == 13 &&
      length(capi_machine_deployment.worker["amd64"].class.variables.workerStrategicPatches) == 14 &&
      strcontains(capi_machine_deployment.worker["amd64"].class.variables.workerStrategicPatches[13], "pool=amd64")
    )
    error_message = "each group carries its own schematic and the worker configuration followed by its own patches, as overrides of the class variables"
  }
}

run "templates_render_their_specs" {
  command = plan

  assert {
    condition     = capi_cluster.this.control_plane.spec.rolloutStrategy.type == "RollingUpdate" && capi_cluster.this.control_plane.spec.rolloutStrategy.rollingUpdate.maxSurge == 0
    error_message = "the control-plane template rolls one machine at a time and never surges"
  }

  assert {
    condition     = capi_cluster.this.control_plane.spec.remediation.maxRetry == 3 && capi_cluster.this.control_plane.spec.controlPlaneConfig.controlplane.generateType == "controlplane"
    error_message = "the control-plane template writes CACPPT's remediation defaults out and generates controlplane configs"
  }

  assert {
    condition     = !can(capi_cluster.this.control_plane.spec.controlPlaneConfig.controlplane.talosVersion) && capi_cluster.this.class.workers["arm64"].bootstrap_spec == { generateType = "worker" }
    error_message = "the Talos version, schematic and patches reach the templates through class patches, so a change to them does not rotate a template"
  }

  assert {
    condition     = capi_cluster.this.control_plane.machine_spec.addressFromPool.name == "talos-nodes" && capi_cluster.this.control_plane.machine_spec.bootOptions.bootMode == "netboot"
    error_message = "control-plane machines netboot and draw addresses from the cluster pool"
  }

  assert {
    condition = alltrue(concat(
      [capi_cluster.this.control_plane.machine_spec.tasks[0].taskRef.name == "talos-install"],
      [for name, w in capi_cluster.this.class.workers : w.machine_spec.tasks[0].taskRef.name == "talos-install"],
    ))
    error_message = "every machine template runs the install Task by reference"
  }

  assert {
    condition     = capi_cluster.this.class.workers["amd64"].machine_spec.hardwareAffinity.required[0].labelSelector.matchLabels["tinkerbell.org/variant"] == "amd64"
    error_message = "a worker class selects boards by its variant"
  }

  assert {
    condition     = length(capi_cluster.this.class.workers["amd64"].machine_spec.hardwareAffinity.required) == 2 && length(capi_cluster.this.class.workers["arm64"].machine_spec.hardwareAffinity.required) == 1
    error_message = "only allow_discovered classes carry the auto-discovered affinity term"
  }

  assert {
    condition     = capi_cluster.this.class.control_plane.deletion.nodeDrainTimeoutSeconds == 600 && capi_cluster.this.class.workers["amd64"].deletion.nodeVolumeDetachTimeoutSeconds == 300
    error_message = "every Machine deletion has a bounded drain and volume detach"
  }

  assert {
    condition     = capi_cluster.this.class.control_plane.health_check.remediation.triggerIf.unhealthyLessThanOrEqualTo == 0 && capi_cluster.this.class.workers["amd64"].health_check.remediation.maxInFlight == 1
    error_message = "control planes are never re-imaged automatically; workers one machine at a time"
  }

  assert {
    condition     = capi_cluster.this.deletion_protection == true
    error_message = "a plan that destroys or replaces the cluster is refused"
  }

  assert {
    condition     = capi_cluster.this.infrastructure.provider == "tinkerbell" && capi_cluster.this.infrastructure.spec == null
    error_message = "the cluster template carries no endpoint; CAPT reads it from the Cluster"
  }
}

run "class_variables_and_patches" {
  command = plan

  assert {
    condition     = capi_cluster.this.variables.talosVersion == "v1.13.10" && capi_cluster.this.variables.ipPool == "talos-nodes" && capi_cluster.this.variables.imageFactory.bootloader == "sd-boot"
    error_message = "the topology carries the pinned Talos version, the pool and the control plane's schematic"
  }

  assert {
    condition     = strcontains(nonsensitive(capi_cluster.this.variables.strategicPatches[19]), "hostname: \"cp\"")
    error_message = "the caller's patches follow the generated configuration, rendered with bare keys"
  }

  assert {
    condition     = toset([for v in capi_cluster.this.class.variables : v.name]) == toset([for p in capi_cluster.this.class.patches : p.name])
    error_message = "every class variable has the patch that writes it into a template"
  }

  assert {
    condition     = toset([for v in capi_cluster.this.class.variables : v.name]) == toset(keys(capi_cluster.this.variables))
    error_message = "every class variable is required, so the topology sets each one"
  }

  assert {
    condition = alltrue([
      for p in capi_cluster.this.class.patches : alltrue([
        for d in p.definitions : d.selector.kind != "TalosConfigTemplate" || toset(d.selector.matchResources.machineDeploymentClass.names) == toset(["amd64", "arm64"])
      ])
    ])
    error_message = "worker patches select every worker class"
  }
}

run "class_and_cluster" {
  command = plan

  assert {
    condition     = !startswith(capi_cluster.this.management.kubernetes.config_path, "~")
    error_message = "the kubeconfig path is absolute, as an import records it, so the first plan after an import changes nothing"
  }

  assert {
    condition     = toset(keys(capi_cluster.this.class.workers)) == toset(["amd64", "arm64"])
    error_message = "one worker class per group"
  }

  assert {
    condition     = capi_cluster.this.kubernetes_version == "v1.36.4" && capi_cluster.this.control_plane.replicas == 2
    error_message = "the topology version carries a v prefix and control-plane replicas follow control_plane_nodes"
  }

  assert {
    condition     = capi_cluster.this.network.control_plane_endpoint.host == "10.1.40.100" && capi_cluster.this.network.pods.cidr_blocks[0] == "10.42.0.0/16"
    error_message = "the VIP and the pod CIDR stay on the Cluster"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[2]).kind == "Task" && yamldecode(capi_cluster.this.manifests.management[2]).metadata.name == "talos-install"
    error_message = "the install Task the machine templates reference is a manifest of the cluster"
  }

  assert {
    condition = (
      strcontains(capi_cluster.this.manifests.management[2], "sidero-community/actions/taloscmdline:5d5b43055654656b0b55efa19e0df2e299bbbce9") &&
      strcontains(yamldecode(capi_cluster.this.manifests.management[2]).spec.actions[1].env.KERNEL_ARGS, "talos.config={{ .metadata_url }}/nocloud/{{ .hardware.spec.instance.lookupID }}/user-data")
    )
    error_message = "the Task runs the pinned actions and points talos.config at Tootles' per-Hardware NoCloud path"
  }
}

run "control_planes_originate_the_endpoint" {
  command = plan

  assert {
    condition     = length(nonsensitive(capi_cluster.this.variables.strategicPatches)) == 26
    error_message = "the control plane carries the generated configuration (19), the caller's patch and the six BGP documents, one patch each"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.variables.strategicPatches) :
      strcontains(p, "talos-vip-watcher") && strcontains(p, "--vip=10.1.40.100/32") && strcontains(p, "--iface=vip-api")
    ])
    error_message = "talos-vip-watcher binds the cluster endpoint to the VIP link"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.variables.strategicPatches) :
      strcontains(p, "name: \"fabric\"") && strcontains(p, "- \"vip-api\"") && strcontains(p, "10.1.1.64/26") && strcontains(p, "address: \"10.1.0.1\"") && !strcontains(p, "routerID")
    ])
    error_message = "the fabric advertises the VIP link, imports the LoadBalancer pools, peers with the gateway and derives its router-id"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.variables.strategicPatches) :
      strcontains(p, "name: \"workload\"") && strcontains(p, "passive: true") && strcontains(p, "localASN: 4200000002") && strcontains(p, "peerASN: 4200000003")
    ])
    error_message = "the workload instance waits for Cilium on the veth, with 4-byte ASNs rendered as integers"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.variables.strategicPatches) :
      strcontains(p, "advertisedSubnets") && strcontains(p, "10.1.40.0/26")
    ])
    error_message = "etcd is pinned to the node network"
  }

  assert {
    condition     = length(capi_cluster.this.variables.workerStrategicPatches) == 0 && alltrue([for name, md in capi_machine_deployment.worker : !anytrue([for p in md.class.variables.workerStrategicPatches : strcontains(p, "BGPInstanceConfig")])])
    error_message = "workers carry no BGP documents"
  }

  assert {
    condition     = output.bgp.talos_address == "fda1:b2c3:d4e5:1::1" && output.bgp.cilium_address == "fda1:b2c3:d4e5:1::" && output.bgp.api_vip == "10.1.40.100"
    error_message = "Cilium dials the VRF end of the veth and sources from its own end"
  }

  assert {
    condition     = length(capi_cluster_resource_set.cilium_bgp) == 0
    error_message = "Cilium's objects are not delivered unless asked for"
  }

  assert {
    condition     = length(capi_cluster.this.manifests.management) == 3
    error_message = "Cilium is not installed unless asked for"
  }
}

run "machine_configuration_as_config_patches_renders_it" {
  command = plan

  assert {
    condition = (
      strcontains(nonsensitive(capi_cluster.this.variables.strategicPatches[0]), "heartbeat-interval: \"500\"") &&
      strcontains(nonsensitive(capi_cluster.this.variables.strategicPatches[0]), "kubernetesTalosAPIAccess") &&
      strcontains(nonsensitive(capi_cluster.this.variables.strategicPatches[1]), "kind: \"SysctlConfig\"")
    )
    error_message = "the control planes get the v1alpha1 patch (etcd, the features) first, then one patch per document"
  }

  assert {
    condition = anytrue([
      for p in nonsensitive(capi_cluster.this.variables.strategicPatches) :
      strcontains(p, "kind: \"KubeAPIServerConfig\"") && strcontains(p, "- \"talos.example.org\"") && strcontains(p, "- \"10.1.1.100\"") && strcontains(p, "MutatingAdmissionPolicy=true")
    ])
    error_message = "the API certificate names the cluster's DNS name and the extra SANs; 1.36 takes the default feature gates"
  }

  assert {
    condition = (
      !strcontains(capi_machine_deployment.worker["arm64"].class.variables.workerStrategicPatches[0], "kubernetesTalosAPIAccess") &&
      !strcontains(capi_machine_deployment.worker["arm64"].class.variables.workerStrategicPatches[0], "etcd") &&
      !anytrue([for p in capi_machine_deployment.worker["arm64"].class.variables.workerStrategicPatches : strcontains(p, "KubeAPIServerConfig")])
    )
    error_message = "workers get neither the control plane's etcd and Talos API access nor its static-pod documents"
  }

  assert {
    condition     = output.local_path_volume.path == "/var/mnt/local-path" && anytrue([for p in nonsensitive(capi_cluster.this.variables.strategicPatches) : strcontains(p, "kind: \"UserVolumeConfig\"") && strcontains(p, "name: \"local-path\"")])
    error_message = "the user volume the configuration creates is the path local-path-provisioner is pointed at"
  }
}

run "bgp_off_renders_no_documents" {
  command = plan

  variables {
    bgp = { enabled = false }
  }

  assert {
    condition     = length(nonsensitive(capi_cluster.this.variables.strategicPatches)) == 20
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
    condition     = capi_cluster_resource_set.cilium_bgp[0].strategy == "Reconcile" && capi_cluster_resource_set.cilium_bgp[0].name == "talos-cilium-bgp"
    error_message = "the set targets the cluster and follows changes"
  }

  assert {
    condition = alltrue([
      for s in ["\"kind\": \"CiliumBGPClusterConfig\"", "\"kind\": \"CiliumBGPPeerConfig\"", "\"kind\": \"CiliumBGPAdvertisement\"", "\"peerAddress\": \"fda1:b2c3:d4e5:1::1\"", "\"localASN\": 4200000003", "\"sourceInterface\": \"veth-workload\""] :
      strcontains(capi_cluster_resource_set.cilium_bgp[0].manifests[0], s)
    ])
    error_message = "Cilium peers with the local workload instance from its veth end"
  }

  assert {
    condition     = !strcontains(capi_cluster_resource_set.cilium_bgp[0].manifests[0], "CiliumLoadBalancerIPPool")
    error_message = "no pool without load_balancer_cidrs: something else hands out the addresses"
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
      for d in split("---\n", capi_cluster_resource_set.cilium_bgp[0].manifests[0]) :
      yamldecode(d).kind == "CiliumLoadBalancerIPPool" && yamldecode(d).spec.blocks == [{ cidr = "10.1.1.100/26" }]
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

run "cilium_installs_ahead_of_the_cluster" {
  command = plan

  variables {
    cilium = { version = "1.20.2" }
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[3]).spec.clusterSelector.matchLabels["cluster.x-k8s.io/cluster-name"] == "talos" && yamldecode(capi_cluster.this.manifests.management[3]).metadata.namespace == "tinkerbell"
    error_message = "the proxy is a manifest of the cluster: it selects the cluster by name, in the Cluster's namespace"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[3]).spec.repoURL == "oci://quay.io/cilium/charts" && yamldecode(capi_cluster.this.manifests.management[3]).spec.version == "1.20.2"
    error_message = "the chart comes from quay at the pinned version"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[3]).spec.namespace == "kube-system"
    error_message = "Cilium runs in kube-system"
  }

  assert {
    condition = (
      yamldecode(yamldecode(capi_cluster.this.manifests.management[3]).spec.valuesTemplate).k8sServicePort == 7445 &&
      yamldecode(yamldecode(capi_cluster.this.manifests.management[3]).spec.valuesTemplate).kubeProxyReplacement == true &&
      yamldecode(yamldecode(capi_cluster.this.manifests.management[3]).spec.valuesTemplate).cgroup.autoMount.enabled == false
    )
    error_message = "the release carries Talos' requirements: KubePrism, no kube-proxy, Talos-mounted cgroups"
  }

  assert {
    condition = (
      yamldecode(yamldecode(capi_cluster.this.manifests.management[3]).spec.valuesTemplate).bgpControlPlane.enabled == true &&
      yamldecode(yamldecode(capi_cluster.this.manifests.management[3]).spec.valuesTemplate).ipam.operator.clusterPoolIPv4PodCIDRList == ["10.42.0.0/16"]
    )
    error_message = "the BGP control plane is on and node pod CIDRs come from the prefix the fabric imports"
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
    condition     = yamldecode(yamldecode(capi_cluster.this.manifests.management[3]).spec.valuesTemplate).routingMode == "native"
    error_message = "a new key is added"
  }

  assert {
    condition     = yamldecode(yamldecode(capi_cluster.this.manifests.management[3]).spec.valuesTemplate).ipam == { mode = "kubernetes" }
    error_message = "a key the module sets is replaced whole, not merged into"
  }

  assert {
    condition     = yamldecode(yamldecode(capi_cluster.this.manifests.management[3]).spec.valuesTemplate).k8sServicePort == 7445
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
# tinkerbell_ip. The node's Tinkerbell installs only the first control plane.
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
    condition     = capi_cluster.this.management.self_managed == true && capi_cluster.this.management.kubernetes == null && capi_cluster.this.management.bootstrap.type == "coreos"
    error_message = "a pivot makes the cluster self-managed through a CoreOS node, with no existing management cluster"
  }

  assert {
    condition = (
      capi_cluster.this.management.bootstrap.boot.method == "virtual_media" &&
      endswith(capi_cluster.this.management.bootstrap.coreos.iso.url, "fedora-coreos-44.20261023.3.1-live-iso.x86_64.iso") &&
      length(capi_cluster.this.management.bootstrap.coreos.iso.sha256) == 64 &&
      capi_cluster.this.management.bootstrap.coreos.serve.url == "http://10.1.40.5:8087" &&
      capi_cluster.this.management.bootstrap.coreos.address == "10.1.40.50"
    )
    error_message = "the BMC boots the stock live ISO, pinned by digest, from what the provider serves"
  }

  assert {
    condition     = [for w in capi_cluster.this.management.bootstrap.coreos.workloads : "${w.namespace}/${w.selector}"] == ["tinkerbell/app.kubernetes.io/instance=tinkerbell"]
    error_message = "the node's Tinkerbell is the workload waited for and scaled to zero in the handover"
  }

  assert {
    condition     = capi_cluster.this.management.providers.infrastructure["tinkerbell"].version == "v0.10.1" && capi_cluster.this.management.providers.control_plane["talos"].version == "v0.11.1" && capi_cluster.this.management.providers.ipam["unifi"].version == "v0.5.2"
    error_message = "clusterctl installs the providers talos runs"
  }

  assert {
    condition     = capi_cluster.this.inventory.manage == false && capi_cluster.this.inventory.machine[0].hostname == "talos-b8-ae-ed-76-79-61" && capi_cluster.this.inventory.machine[0].bmc.address == "10.0.197.82:443" && capi_cluster.this.inventory.machine[0].network.ip_address == "10.1.40.50"
    error_message = "the inventory only supplies the bootstrap machine's BMC and address; it renders no Hardware"
  }

  assert {
    condition     = length(capi_object.hardware) == 4 && !contains(keys(capi_object.hardware), "talos-10-1-40-32")
    error_message = "every node but the seed control plane gets its Hardware from the cluster after the pivot"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[4]).kind == "Hardware" && yamldecode(capi_cluster.this.manifests.management[4]).metadata.name == "talos-10-1-40-32" && yamldecode(capi_cluster.this.manifests.management[4]).metadata.labels["tinkerbell.org/role"] == "controlplane" && !contains(keys(yamldecode(capi_cluster.this.manifests.management[4]).metadata.annotations), "v1alpha1.tinkerbell.org/provisioned")
    error_message = "the seed is the first control plane's Hardware, matching the control-plane affinity, and not marked provisioned: the node images it"
  }

  assert {
    condition = (
      yamldecode(capi_cluster.this.manifests.management[4]).spec.networkInterfaces["88:a2:9e:87:76:6c"].ipam.ipv4.address == "10.1.40.32" &&
      !contains(keys(yamldecode(capi_cluster.this.manifests.management[4]).spec.networkInterfaces["88:a2:9e:87:76:6c"].netboot), "disabled")
    )
    error_message = "the seed lists its interface, so the node's smee netboots it, and never owns the netboot flag Tinkerbell flips"
  }

  assert {
    condition     = yamldecode(capi_cluster.this.manifests.management[5]).kind == "HelmChartProxy" && yamldecode(capi_cluster.this.manifests.management[5]).spec.chartName == "tinkerbell"
    error_message = "the cluster's own Tinkerbell comes up through CAAPH before the move"
  }

  assert {
    condition     = length(capi_cluster.this.manifests.secrets) == 5 && alltrue([for name in ["unifi-credentials", "talos-10-1-40-32-auth"] : contains([for s in nonsensitive(capi_cluster.this.manifests.secrets) : yamldecode(s).metadata.name], name)])
    error_message = "the UniFi credentials and every node's BMC credentials, the seed's included, reach the node as sensitive manifests"
  }

  assert {
    condition     = capi_cluster.this.wait.conditions == tolist(["ControlPlaneInitialized"])
    error_message = "the create waits for the first control plane only: the rest of the Hardware builds from the cluster afterwards"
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

run "pivot_rejects_the_seed_as_the_bootstrap_machine" {
  command = plan

  variables {
    cilium = { version = "1.20.2" }
    bootstrap = {
      machine = "talos-10-1-40-32"
      address = "10.1.40.50"
      serve   = { listen = "0.0.0.0:8087", url = "http://10.1.40.5:8087" }
    }
  }

  expect_failures = [capi_cluster.this]
}

run "pivot_needs_a_cni" {
  command = plan

  variables {
    bootstrap = {
      machine = "talos-b8-ae-ed-76-79-61"
      address = "10.1.40.50"
      serve   = { listen = "0.0.0.0:8087", url = "http://10.1.40.5:8087" }
    }
  }

  expect_failures = [capi_cluster.this]
}

run "pivot_needs_somewhere_to_serve_the_iso" {
  command = plan

  variables {
    cilium = { version = "1.20.2" }
    bootstrap = {
      machine = "talos-b8-ae-ed-76-79-61"
      address = "10.1.40.50"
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
    condition     = capi_cluster.this.management.bootstrap.coreos.upload == true && capi_cluster.this.management.bootstrap.coreos.serve == null
    error_message = "with upload the provider pushes the ISO to the BMC and serves nothing"
  }
}

run "pivot_takes_upload_or_serve_not_both" {
  command = plan

  variables {
    cilium = { version = "1.20.2" }
    bootstrap = {
      machine = "talos-b8-ae-ed-76-79-61"
      address = "10.1.40.50"
      upload  = true
      serve   = { listen = "0.0.0.0:8087", url = "http://10.1.40.5:8087" }
    }
  }

  expect_failures = [capi_cluster.this]
}
