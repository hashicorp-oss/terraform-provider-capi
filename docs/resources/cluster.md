---
page_title: Cluster (Resource)
subcategory: ""
description: |-
  A Cluster API cluster, the way aws_eks_cluster is an EKS cluster: identity, version, network, the control plane, and, for a cluster that manages itself, the create-only bootstrap that stands it up. On the management cluster management names (kubeconfig, kubernetes, or another capi_cluster's ref), create applies the Cluster, the <Infra>Cluster and the <CP>ControlPlane (or a Cluster with a topology on class) and waits. With management.self_managed, create runs the pivot: a bootstrap cluster (kind on the runner, or a disposable Fedora CoreOS or Kairos live node), management.providers, the seed inventory and manifests.management, the first control plane, the Tinkerbell handover, clusterctl move, and the bootstrap's teardown; progress is recorded in status.phase (and, in finer detail, in private state) and a failed run resumes from it, skipping what must not run twice. Node groups are capi_machine_deployment, addons capi_helm_chart_proxy and capi_cluster_resource_set, machines capi_hardware. Every other resource builds from the cluster through its ref. Import with [namespace/]name[@<context>] (kubeconfig from KUBE_CONFIG_PATH, else ~/.kube/config).
---

# Cluster (Resource)

A Cluster API cluster, the way `aws_eks_cluster` is an EKS cluster: identity, version, network, the control plane, and, for a cluster that manages itself, the create-only bootstrap that stands it up. On the management cluster `management` names (`kubeconfig`, `kubernetes`, or another `capi_cluster`'s `ref`), create applies the `Cluster`, the `<Infra>Cluster` and the `<CP>ControlPlane` (or a `Cluster` with a topology on `class`) and waits. With `management.self_managed`, create runs the pivot: a bootstrap cluster (kind on the runner, or a disposable Fedora CoreOS or Kairos live node), `management.providers`, the seed `inventory` and `manifests.management`, the first control plane, the Tinkerbell handover, `clusterctl move`, and the bootstrap's teardown; progress is recorded in `status.phase` (and, in finer detail, in private state) and a failed run resumes from it, skipping what must not run twice. Node groups are `capi_machine_deployment`, addons `capi_helm_chart_proxy` and `capi_cluster_resource_set`, machines `capi_hardware`. Every other resource builds from the cluster through its `ref`. Import with `[namespace/]name[@<context>]` (kubeconfig from `KUBE_CONFIG_PATH`, else `~/.kube/config`).

## Example Usage

```terraform
# A docker cluster on an existing management cluster, rendering its own
# control-plane machine template. Node groups build from its ref.
resource "capi_cluster" "example" {
  name               = "my-cluster"
  kubernetes_version = "v1.31.0"

  management = {
    kubernetes = { config_path = "~/.kube/config", config_context = "kind-mgmt" }
  }

  infrastructure = { provider = "docker" }

  control_plane = {
    provider     = "kubeadm"
    replicas     = 1
    machine_spec = {}
  }

  timeouts = { create = "30m" }
}

resource "capi_machine_deployment" "md_0" {
  cluster  = capi_cluster.example.ref
  name     = "md-0"
  replicas = 2
  version  = "v1.31.0"

  infrastructure = { provider = "docker", spec = {} }
  bootstrap      = { provider = "kubeadm", spec = {} }
}

# Topology mode: the cluster generates its own ClusterClass from the same
# specs, plus a worker class per class.workers entry, and installs the
# providers it lists on the management cluster (never removing them).
resource "capi_cluster" "classy" {
  name               = "classy"
  kubernetes_version = "v1.31.0"

  management = {
    kubernetes = { config_path = "~/.kube/config", config_context = "kind-mgmt" }
    providers = {
      addon = { helm = {} }
    }
  }

  infrastructure = { provider = "docker" }
  control_plane  = { provider = "kubeadm", replicas = 3, machine_spec = {} }

  class = {
    variables = [{
      name     = "imageRepository"
      required = false
      schema   = { openAPIV3Schema = { type = "string", default = "registry.k8s.io" } }
    }]
    workers = {
      default = { machine_spec = {}, bootstrap_spec = {} }
    }
  }
  variables = { imageRepository = "registry.k8s.io" }

  # Objects the cluster needs on its management cluster before its machines
  # (here the CNI's HelmChartProxy), owned for its life.
  manifests = {
    management = [file("${path.module}/cni-proxy.yaml")]
  }
}

resource "capi_machine_deployment" "classy_default" {
  cluster  = capi_cluster.classy.ref
  name     = "md-0"
  class    = { name = "default" }
  replicas = 2
}

# A workload cluster managed by a self-managed cluster of this configuration
# (capi_cluster.kairos of resource_kairos_bootstrap.tf, below).
resource "capi_cluster" "edge" {
  name               = "edge"
  kubernetes_version = "v1.34.0"

  management = { cluster = capi_cluster.kairos.ref }

  infrastructure = { provider = "tinkerbell" }
  control_plane  = { provider = "talos", replicas = 1, machine_spec = {} }
}
```

```terraform
# A Tinkerbell cluster bootstrapped from a disposable node booted from the
# stock Fedora CoreOS live ISO. The provider downloads the ISO once (cached by
# its SHA-256), embeds an Ignition config that runs k3s entirely from RAM with
# certificate authorities it generated, and boots a spare machine from it
# through its BMC: a Redfish BMC fetches the customized ISO from the HTTP server
# in serve while the node boots (or, with upload = true, receives it in a
# Redfish upload), Intel AMT streams it over storage redirection. The media is
# ejected as soon as the node answers: the image holds the CA keys.
# The node is reached over the Kubernetes API only (no SSH). It is the
# management cluster until Cluster API has pivoted to the new control plane,
# then it is powered off; nothing is written to its disk, and afterwards it
# netboots as an ordinary inventory machine.
#
# The node takes its address from DHCP: reserve coreos_bootstrap_ip for its MAC
# address (or pass ip=... in kernel_args). Its own Tinkerbell is a k3s
# auto-deploy HelmChart from the extra Ignition config, on host networking; the
# handover scales it to zero (workloads) before the cluster's own instance
# takes over, so one DHCP responder answers at any step. resource_kairos_bootstrap.tf
# has a complete Talos cluster with its workload addons.
locals {
  coreos_namespace    = "tinkerbell"
  coreos_bootstrap_ip = "192.168.1.50"

  # The live node's Tinkerbell, written to k3s's auto-deploy directory.
  coreos_tinkerbell_chart = yamlencode({
    apiVersion = "helm.cattle.io/v1"
    kind       = "HelmChart"
    metadata   = { name = "tinkerbell", namespace = "kube-system" }
    spec = {
      chart           = "oci://ghcr.io/tinkerbell-community/charts/tinkerbell"
      version         = "0.23.4"
      targetNamespace = local.coreos_namespace
      createNamespace = true
      # Use the keys of your chart version's values.yaml.
      valuesContent = yamlencode({
        publicIP   = local.coreos_bootstrap_ip
        deployment = { hostNetwork = true }
        service    = { type = "ClusterIP" }
      })
    }
  })
}

resource "capi_cluster" "coreos" {
  name               = "bm-cluster"
  namespace          = local.coreos_namespace
  kubernetes_version = "v1.34.0"

  network = {
    control_plane_endpoint = { host = "192.168.1.100" }
  }

  infrastructure = { provider = "tinkerbell", spec = {} }
  control_plane = {
    provider     = "kubeadm"
    replicas     = 1
    machine_spec = { hardwareAffinity = { required = [{ labelSelector = { matchLabels = { type = "cp" } } }] } }
  }

  management = {
    self_managed = true # required: the live node is disposable, CAPI must move off it

    providers = {
      infrastructure = {
        tinkerbell = { version = "v0.7.9", fetch_config = { owner = "tinkerbell-community" } }
      }
      bootstrap     = { kubeadm = {} }
      control_plane = { kubeadm = {} }
      addon         = { helm = {} }
    }

    bootstrap = {
      type       = "coreos"
      machine    = "nuc"    # inventory.machine[].hostname: its bmc boots the ISO; no disk is needed
      on_failure = "resume" # a failed apply keeps the node (and its PKI) and continues next time

      boot = {
        method   = "virtual_media" # or "manual": boot coreos.iso.output yourself; no BMC is driven
        timeout  = "15m"           # per attempt, until the node's Kubernetes API answers
        attempts = 3
      }

      coreos = {
        iso = {
          url    = "https://builds.coreos.fedoraproject.org/prod/streams/stable/builds/44.20261023.3.1/x86_64/fedora-coreos-44.20261023.3.1-live-iso.x86_64.iso"
          sha256 = "c08323ea851e56bb65f5700e51a07f78a049165cea32b26642a7cea5dc2a6ac8"
          # output = "${path.module}/bootstrap.iso" # required with boot.method = "manual"
        }
        address = local.coreos_bootstrap_ip

        # Where the BMC fetches the customized ISO while the node boots: this
        # machine, on a network only the BMC reaches (the image holds the CA
        # keys). Leave it out for Intel AMT.
        serve = {
          listen = "0.0.0.0:8087"
          url    = "http://192.168.1.5:8087"
        }
        # Or push the ISO to the BMC instead (Redfish VirtualMedia.InsertMedia
        # with TransferMethod=Upload, e.g. a NanoKVM), when the BMC cannot
        # reach this machine; set it in place of serve, not with it.
        # upload = true

        # k3s defaults to a pinned v1.37.1+k3s1 release, fetched and verified
        # at boot; k3s = { url, sha256, args } overrides it.
        kernel_args = ["console=tty0", "console=ttyS0,115200n8"]

        # Merged over the provider's config: here the Tinkerbell chart above.
        # SSH keys for debugging (passwd.users), NetworkManager keyfiles and
        # units go here too.
        ignition = jsonencode({
          ignition = { version = "3.4.0" }
          storage = {
            files = [{
              path     = "/var/lib/rancher/k3s/server/manifests/tinkerbell.yaml"
              mode     = 420 # 0644
              contents = { source = "data:;base64,${base64encode(local.coreos_tinkerbell_chart)}" }
            }]
          }
        })
        workloads = [
          { namespace = local.coreos_namespace, selector = "app.kubernetes.io/instance=tinkerbell" },
        ]
      }
    }
  }

  inventory = {
    machine = [
      {
        hostname = "nuc"
        network = {
          ip_address  = local.coreos_bootstrap_ip
          netmask     = "255.255.255.0"
          gateway     = "192.168.1.1"
          mac_address = "aa:bb:cc:dd:ee:50"
        }
        bmc    = { address = "192.168.2.50", username = "admin", password = var.coreos_bmc_passwords["nuc"] }
        labels = { type = "worker" }
      },
      {
        hostname = "cp-1"
        network  = { ip_address = "192.168.1.10", netmask = "255.255.255.0", gateway = "192.168.1.1", mac_address = "aa:bb:cc:dd:ee:01" }
        disk     = { device = "/dev/nvme0n1" }
        bmc      = { address = "192.168.2.10", username = "admin", password = var.coreos_bmc_passwords["cp-1"] }
        labels   = { type = "cp" }
      },
    ]
  }

  timeouts = {
    create = "3h"
    delete = "2h"
  }
}

variable "coreos_bmc_passwords" {
  type      = map(string)
  sensitive = true
}
```

```terraform
# A Tinkerbell cluster bootstrapped from a disposable node: a spare machine (a
# NUC, say) is booted from a Kairos live ISO that runs k3s from RAM, either
# through its BMC or by hand. The provider uses that node as the management
# cluster only until Cluster API has pivoted to the new control plane, then
# powers it off and ejects the media. Nothing is written to its disk, and
# afterwards it is an ordinary netboot target like every other inventory
# machine.
#
# Build the ISO once from kairos-cloud-config.yaml (its header has the AuroraBoot
# command): management.bootstrap.kairos.iso is the ISO it produces, served over
# HTTP for BMC virtual media (an Intel AMT machine can also take a local path,
# streamed over storage redirection). The media stays attached until the node is
# powered off.
#
# Sequence (docs/superpowers/specs/2026-11-04-provider-design.md §4.3): boot the
# live node -> clusterctl init + bootstrap.addons there (a Tinkerbell on host
# networking) -> inventory, manifests.management and the cluster objects -> the
# first control-plane machine netboots from the live node -> the Cluster is
# paused, in-flight Workflows finish, the live node's Tinkerbell is uninstalled
# -> CAAPH brings up the HelmChartProxies below on the new cluster (Cilium, the
# load-balancer pool, the cluster's own Tinkerbell) -> clusterctl move -> the
# live node is powered off and netboots as a member. At most one Tinkerbell
# answers DHCP at any step.
locals {
  talos_version = "v1.13"
  cluster_name  = "bm-cluster"
  namespace     = "tinkerbell"

  # Where the Tinkerbell stack answers. On the live node it binds the node's
  # own address (host networking); on the cluster its Service takes a Cilium
  # L2 VIP. A machine reads talos.config once, on its first boot, from whichever
  # stack provisions it, so the install image names the stack by a DNS name:
  # point it at the live node while the cluster bootstraps and at the VIP after
  # the pivot. The provider does not manage DNS.
  bootstrap_ip    = "192.168.1.50"
  tinkerbell_ip   = "192.168.1.111"
  tinkerbell_host = "tinkerbell.lab.internal"

  # Talos metal raw image the Tinkerbell workflow streams to disk, from an Image
  # Factory schematic whose extraKernelArgs include
  # talos.config=http://${local.tinkerbell_host}:7080/2009-04-04/user-data.
  talos_image_url = "https://factory.talos.dev/image/376567988ad370138ad8b2698212367b8edcb69b5fd68c80be1f2ec7d603b4ba/v1.13.10/metal-amd64.raw.xz"

  # Shared Talos machine-config patch; CAPT substitutes PROVIDER_ID.
  talos_common_patch = yamlencode({
    machine = {
      install = { disk = "/dev/nvme0n1" }
      kubelet = { extraArgs = { provider-id = "PROVIDER_ID" } }
    }
  })

  # Talos ships flannel and kube-proxy; Cilium replaces both, so every machine
  # config CAPI renders carries this patch (cni-none.yaml) and Cilium is
  # installed with the Talos-required values in cilium-values.yaml.
  talos_cni_patch = file("${path.module}/cni-none.yaml")

  cluster_selector = { matchLabels = { "cluster.x-k8s.io/cluster-name" = local.cluster_name } }

  # The cluster's own addons, as CAAPH objects on the management cluster. They
  # are declared on the live node, installed on the new cluster as soon as its
  # control plane is initialized, waited for before the move, and moved with
  # the cluster. The helm addon provider below installs CAAPH.
  cilium_proxy = yamlencode({
    apiVersion = "addons.cluster.x-k8s.io/v1alpha1"
    kind       = "HelmChartProxy"
    metadata   = { name = "cilium", namespace = local.namespace }
    spec = {
      clusterSelector   = local.cluster_selector
      repoURL           = "oci://quay.io/cilium/charts"
      chartName         = "cilium"
      version           = "1.20.1" # a tag that exists on the registry; quay keeps only recent patch releases
      releaseName       = "cilium"
      namespace         = "kube-system"
      reconcileStrategy = "Continuous"
      valuesTemplate    = file("${path.module}/cilium-values.yaml")
    }
  })

  # Objects the cluster's Tinkerbell depends on that need Cilium's CRDs: its
  # load-balancer pool and the L2 announcement of the VIP.
  tinkerbell_network_crs = yamlencode({
    apiVersion = "v1"
    kind       = "ConfigMap"
    metadata   = { name = "tinkerbell-network", namespace = local.namespace }
    data = {
      "pool.yaml" = yamlencode({
        apiVersion = "cilium.io/v2"
        kind       = "CiliumLoadBalancerIPPool"
        metadata   = { name = "tinkerbell" }
        spec       = { blocks = [{ cidr = "${local.tinkerbell_ip}/32" }] }
      })
      "l2.yaml" = yamlencode({
        apiVersion = "cilium.io/v2alpha1"
        kind       = "CiliumL2AnnouncementPolicy"
        metadata   = { name = "tinkerbell" }
        spec       = { loadBalancerIPs = true, interfaces = ["^eth[0-9]+"] }
      })
    }
  })
  tinkerbell_network_set = yamlencode({
    apiVersion = "addons.cluster.x-k8s.io/v1beta2"
    kind       = "ClusterResourceSet"
    metadata   = { name = "tinkerbell-network", namespace = local.namespace }
    spec = {
      clusterSelector = local.cluster_selector
      strategy        = "Reconcile"
      resources       = [{ kind = "ConfigMap", name = "tinkerbell-network" }]
    }
  })

  tinkerbell_proxy = yamlencode({
    apiVersion = "addons.cluster.x-k8s.io/v1alpha1"
    kind       = "HelmChartProxy"
    metadata   = { name = "tinkerbell", namespace = local.namespace }
    spec = {
      clusterSelector   = local.cluster_selector
      repoURL           = "oci://ghcr.io/tinkerbell-community/charts"
      chartName         = "tinkerbell"
      version           = "0.23.4"
      releaseName       = "tinkerbell"
      namespace         = local.namespace
      reconcileStrategy = "Continuous"
      # The cluster's instance, customized for the cluster: a LoadBalancer
      # Service on the VIP, smee as a proxy DHCP server. Use the keys of your
      # chart version's values.yaml.
      valuesTemplate = yamlencode({
        publicIP = local.tinkerbell_ip
        service  = { type = "LoadBalancer", loadBalancerIP = local.tinkerbell_ip }
        deployment = {
          envs = {
            dhcp = { mode = "auto-proxy", tftpIp = local.tinkerbell_host, syslogIp = local.tinkerbell_host, ipxeHttpBinaryHost = local.tinkerbell_host, ipxeHttpScriptHost = local.tinkerbell_host }
            ipxe = { httpScriptOsieUrl = "http://${local.tinkerbell_host}:7080/images", scriptTinkServerAddrPort = "${local.tinkerbell_host}:42113" }
          }
        }
      })
    }
  })
}

resource "capi_cluster" "kairos" {
  name               = local.cluster_name
  namespace          = local.namespace
  kubernetes_version = "v1.34.0"

  network = {
    control_plane_endpoint = { host = "192.168.1.100" }
    pods                   = { cidr_blocks = ["10.244.0.0/16"] }
    services               = { cidr_blocks = ["10.96.0.0/12"] }
  }

  # TinkerbellCluster.spec: stream the Talos image to disk and reboot.
  infrastructure = {
    provider = "tinkerbell"
    spec = {
      templateInline = <<-EOT
        version: "0.1"
        name: talos
        global_timeout: 6000
        tasks:
          - name: talos
            worker: "{{.device_1}}"
            volumes:
              - /dev:/dev
              - /dev/console:/dev/console
              - /lib/firmware:/lib/firmware:ro
            actions:
              - name: stream-talos-image
                image: quay.io/tinkerbell/actions/image2disk
                timeout: 1200
                environment:
                  IMG_URL: ${local.talos_image_url}
                  DEST_DISK: {{ index .Hardware.Disks 0 }}
                  COMPRESSED: true
              - name: reboot
                image: ghcr.io/jacobweinstock/waitdaemon:latest
                timeout: 90
                pid: host
                environment:
                  IMAGE: quay.io/tinkerbell/actions/reboot
                  WAIT_SECONDS: 5
                volumes:
                  - /var/run/docker.sock:/var/run/docker.sock
      EOT
    }
  }

  # TalosControlPlane.spec.
  control_plane = {
    provider = "talos"
    replicas = 3
    # The cluster renders its own control-plane machine template. A change
    # is a new hash-named template and a rollout.
    machine_spec = { hardwareAffinity = { required = [{ labelSelector = { matchLabels = { type = "cp" } } }] } }
    spec = {
      controlPlaneConfig = {
        controlplane = {
          talosVersion = local.talos_version
          strategicPatches = [
            local.talos_cni_patch,
            local.talos_common_patch,
            yamlencode({
              machine = {
                network = {
                  interfaces = [{
                    deviceSelector = { physical = true }
                    dhcp           = true
                    vip            = { ip = "192.168.1.100" }
                  }]
                }
              }
            }),
          ]
        }
      }
    }
  }

  management = {
    self_managed = true # required: the live node is disposable, CAPI must move off it

    # The providers of a self-managed cluster: installed on the live node and
    # again on the cluster before the move.
    providers = {
      infrastructure = {
        tinkerbell = {
          version      = "v0.7.9"
          fetch_config = { owner = "tinkerbell-community" }
        }
      }
      bootstrap = {
        talos = {
          version      = "v0.8.2"
          fetch_config = { owner = "sidero-community" }
          # Default worker TalosConfigTemplate.spec, under every node group's
          # own bootstrap spec.
          resource_config = yamlencode({
            talosVersion     = local.talos_version
            strategicPatches = [local.talos_cni_patch, local.talos_common_patch]
          })
        }
      }
      control_plane = {
        talos = {
          version      = "v0.8.0"
          fetch_config = { owner = "sidero-community" }
        }
      }
      # CAAPH, which installs the HelmChartProxies in manifests.management.
      addon = { helm = {} }
    }

    bootstrap = {
      type       = "kairos"
      machine    = "nuc"    # inventory.machine[].hostname: its bmc boots the ISO; no disk is needed
      on_failure = "resume" # keep what exists on a failure and continue from status.phase next apply

      boot = {
        method   = "virtual_media" # or "manual": boot the node from a USB stick yourself; no BMC is driven
        device   = "usb"           # BMCs that present virtual media as a USB device (NanoKVM, Intel AMT USB-R)
        timeout  = "10m"           # per attempt, until the node answers over SSH
        attempts = 3
      }

      kairos = {
        iso     = "http://files.lab.internal/kairos/kairos-bootstrap.iso"
        address = local.bootstrap_ip # the static address the cloud-config gives the node
        ssh = {
          user        = "kairos"
          private_key = file("~/.ssh/kairos-bootstrap")
          # host_key = file("${path.module}/kairos_host_key.pub") # only if the ISO embeds a host key
        }
      }

      # The live node's own Tinkerbell, on host networking so it answers on the
      # node's address with no load balancer. It netboots the first
      # control-plane machine and is uninstalled before the move; from then on
      # the cluster's own instance (tinkerbell_proxy above) is the only one.
      addons = {
        helm = [
          {
            name      = "tinkerbell"
            namespace = local.namespace
            chart     = "oci://ghcr.io/tinkerbell-community/charts/tinkerbell"
            version   = "0.23.4"
            timeout   = "15m"
            # Use the keys of your chart version's values.yaml.
            values = yamlencode({
              publicIP   = local.bootstrap_ip
              deployment = { hostNetwork = true }
              service    = { type = "ClusterIP" }
            })
          },
        ]
      }
    }
  }

  # Applied to the live node before the cluster objects and again to the
  # cluster after the move: the cluster's addon declarations (CAAPH brings
  # them up on the cluster once its control plane is initialized), IPAM pools,
  # anything the cluster objects reference. After the pivot, more addons are
  # capi_helm_chart_proxy and capi_cluster_resource_set resources built from
  # cluster = capi_cluster.kairos.ref.
  manifests = {
    management = [
      local.cilium_proxy,
      local.tinkerbell_network_crs,
      local.tinkerbell_network_set,
      local.tinkerbell_proxy,
    ]
  }

  # The seed inventory: every machine becomes a Tinkerbell Hardware, a rufio
  # Machine and a BMC Secret on whichever cluster manages. The bootstrap
  # machine is left out while it hosts the management cluster and added after
  # the pivot. Machines added later are capi_hardware resources.
  inventory = {
    machine = [
      {
        hostname = "nuc"
        network = {
          ip_address  = local.bootstrap_ip
          netmask     = "255.255.255.0"
          gateway     = "192.168.1.1"
          mac_address = "aa:bb:cc:dd:ee:50"
        }
        bmc    = { address = "192.168.2.50", username = "admin", password = var.bmc_passwords["nuc"] }
        labels = { type = "worker" }
      },
      {
        hostname = "cp-1"
        network  = { ip_address = "192.168.1.10", netmask = "255.255.255.0", gateway = "192.168.1.1", mac_address = "aa:bb:cc:dd:ee:01" }
        disk     = { device = "/dev/nvme0n1" }
        bmc      = { address = "192.168.2.10", username = "admin", password = var.bmc_passwords["cp-1"] }
        labels   = { type = "cp" }
      },
      {
        hostname = "cp-2"
        network  = { ip_address = "192.168.1.11", netmask = "255.255.255.0", gateway = "192.168.1.1", mac_address = "aa:bb:cc:dd:ee:02" }
        disk     = { device = "/dev/nvme0n1" }
        bmc      = { address = "192.168.2.11", username = "admin", password = var.bmc_passwords["cp-2"] }
        labels   = { type = "cp" }
      },
      {
        hostname = "cp-3"
        network  = { ip_address = "192.168.1.12", netmask = "255.255.255.0", gateway = "192.168.1.1", mac_address = "aa:bb:cc:dd:ee:03" }
        disk     = { device = "/dev/nvme0n1" }
        bmc      = { address = "192.168.2.12", username = "admin", password = var.bmc_passwords["cp-3"] }
        labels   = { type = "cp" }
      },
    ]
  }

  wait = {
    conditions = ["Available"]
  }

  # The whole pivot: bootstrap node, providers, first control plane,
  # handover, move and readiness.
  timeouts = {
    create = "3h"
    delete = "2h"
  }
}

# Workers join after the pivot as node groups built from the cluster, which
# now manages itself: its ref carries the endpoint and root secrets every
# operation derives a short-lived credential from.
resource "capi_machine_deployment" "md_0" {
  cluster  = capi_cluster.kairos.ref
  name     = "md-0"
  replicas = 1
  version  = "v1.34.0"

  infrastructure = {
    provider = "tinkerbell"
    spec     = { hardwareAffinity = { required = [{ labelSelector = { matchLabels = { type = "worker" } } }] } }
  }
  bootstrap = {
    provider = "talos"
    spec = {
      talosVersion     = local.talos_version
      strategicPatches = [local.talos_cni_patch, local.talos_common_patch]
    }
  }
}

variable "bmc_passwords" {
  type      = map(string)
  sensitive = true
}
```

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `name` (String) The name of the cluster. Must be a valid DNS-1123 subdomain.

### Optional

- `class` (Attributes) Topology mode: the cluster generates its own ClusterClass and is a topology of it. The class's templates come from the same inputs as direct mode (`infrastructure.spec` is the infrastructure ClusterTemplate, `control_plane.spec` the ControlPlaneTemplate, `control_plane.machine_spec` its machine template) plus one worker class per `workers` entry. Templates are named `<cluster>[-<role>]-<8 hex of the spec>` (or keep the name an import recorded), so a spec change is a new template and a rollout, and old ones are deleted once nothing uses them. `kubernetes_version` is required. Switching between a class and direct mode, or renaming the class, replaces the cluster. (see [below for nested schema](#nestedatt--class))
- `control_plane` (Attributes) The control plane. With a `class` only `replicas` applies; otherwise `provider` and `infrastructure` are required and the `<CP>ControlPlane` is rendered from them. (see [below for nested schema](#nestedatt--control_plane))
- `deletion_protection` (Boolean) Refuse to destroy or replace the cluster: a plan that would is an error, and so is a delete. `true` refuses every destroy and replacement, `false` none. Unset, a cluster that manages itself is refused: one whose management connection reaches the cluster it describes, as a self-hosting cluster imported with `management` naming its own kubeconfig does. Deleting its Cluster object would make Cluster API delete every Machine, the nodes running its controllers among them. The import and every refresh record whether a cluster manages itself. A `self_managed` cluster is not refused when unset: its destroy is the reverse pivot. Only the value in state counts, so apply `false` before a destroy or replacement it would refuse. A `removed` block with `destroy = false` stops managing a cluster without deleting anything.
- `infrastructure` (Attributes) The cluster's `<Infra>Cluster` (direct mode; exclusive with `class`). The kind comes from the provider's CRDs. (see [below for nested schema](#nestedatt--infrastructure))
- `inventory` (Attributes) The seed hardware inventory of a self-managed Tinkerbell cluster: each machine becomes a Tinkerbell Hardware, a rufio Machine and a BMC credentials Secret in the cluster namespace, applied to the bootstrap cluster before the cluster objects and again to the cluster after the pivot. The `management.bootstrap.machine` entry is left out while it hosts the bootstrap cluster and registered as a netboot target after the pivot. Machines added later are `capi_hardware` resources. (see [below for nested schema](#nestedatt--inventory))
- `kubernetes_version` (String) Kubernetes version of the cluster (`v1.34.0`): the control plane's `version`, or `spec.topology.version` with a class, where it is required. Changed in place.
- `management` (Attributes) How the cluster is managed: on an existing management cluster named by exactly one of `kubeconfig`, `kubernetes` or `cluster`, or `self_managed`, standing up its own through a bootstrap cluster. `providers` are the CAPI providers this cluster needs on its management cluster. (see [below for nested schema](#nestedatt--management))
- `manifests` (Attributes) Raw Kubernetes manifests the provider applies for you. (see [below for nested schema](#nestedatt--manifests))
- `namespace` (String) Namespace on the management cluster where the cluster's objects live. Default `default`.
- `network` (Attributes) Cluster networking, as in `Cluster.spec.clusterNetwork` and `Cluster.spec.controlPlaneEndpoint`. Omit for providers that fill the endpoint themselves (e.g. Docker). (see [below for nested schema](#nestedatt--network))
- `timeouts` (Attributes) (see [below for nested schema](#nestedatt--timeouts))
- `variables` (Dynamic) `Cluster.spec.topology.variables`, an object keyed by variable name. Requires `class`.
- `wait` (Attributes) What to wait for after an apply, within the operation's `timeouts` (create `2h`, update `60m`, delete `2h` by default). Unset, `{ conditions = ["Available"] }`. (see [below for nested schema](#nestedatt--wait))

### Read-Only

- `id` (String) Cluster identifier.
- `last_operation` (Attributes) What the last create or update did: the `action`, how it ended (`outcome`), when, every wait it ran, what kept it from finishing (`failures`) and what it did along the way (`events`). Unknown in a plan that creates or updates the resource, unchanged by refresh, null after an import. A failed update records it, alone, into the prior state: every other attribute keeps its value and the next plan still shows the pending change. Lists keep the latest entries: up to 20 waits, 20 failures and 25 events, the first event saying how many were dropped. (see [below for nested schema](#nestedatt--last_operation))
- `provider_secrets` (Dynamic, Sensitive) The root credential of a self-managed cluster, captured after the pivot (the Talos machine-secrets bundle, or the kubeadm CA): what later runs derive their connection from, and what `ephemeral.capi_kubeconfig` takes as `secrets`. A cluster imported through its own kubeconfig that manages itself has it captured by the first refresh, once a certificate derived from it reached the cluster; `ref.connection` is then its endpoint and these secrets, and the kubeconfig is no longer needed. Until the pivot finishes, a `coreos` bootstrap keeps here the certificate authorities its node was started with (keys under `coreos/`), so a resumed apply reaches the same node; they are dropped once the node is gone. Computed and sensitive; never set by practitioners.
- `ref` (Attributes) The cluster as other resources take it: `cluster = capi_cluster.<name>.ref`. Its `connection` reaches the cluster that manages this one: the configured management cluster, or, once a self-managed cluster has pivoted, the cluster itself through `endpoint` and its root `secrets`. Null while a self-managed create has not finished. (see [below for nested schema](#nestedatt--ref))
- `status` (Attributes) Computed cluster status: refreshed by every read, carried over unchanged by a plan, except one whose apply moves it itself (a create that stopped at a phase and resumes, or a status that still names a bootstrap cluster or an error), where it is unknown. (see [below for nested schema](#nestedatt--status))

<a id="nestedatt--class"></a>
### Nested Schema for `class`

Optional:

- `bootstrap` (Attributes) The worker classes' bootstrap provider. (see [below for nested schema](#nestedatt--class--bootstrap))
- `control_plane` (Attributes) The class's control-plane machine lifecycle. (see [below for nested schema](#nestedatt--class--control_plane))
- `name` (String) ClusterClass name. Default the cluster's name; set it to adopt a live class of another name.
- `patches` (Dynamic) `ClusterClass.spec.patches`, a list as CAPI defines it.
- `variables` (Dynamic) `ClusterClass.spec.variables`, a list as CAPI defines it.
- `workers` (Dynamic) Worker classes, an object keyed by class name: `{ <class> = { machine_spec = {...}, bootstrap_spec = {...}, failure_domain, labels, annotations, deletion, health_check } }` (`deletion` and `health_check` as CAPI defines the worker class's). `machine_spec` is the infrastructure MachineTemplate spec, `bootstrap_spec` the bootstrap ConfigTemplate spec (a `null` member of either is left out). Node groups are `capi_machine_deployment` with `class = { name = "<class>" }`.

<a id="nestedatt--class--bootstrap"></a>
### Nested Schema for `class.bootstrap`

Optional:

- `kind` (String) The bootstrap provider's ConfigTemplate kind, when the kind the provider's CRDs resolve to by name is not the one wanted. Changed in place: the worker classes' ConfigTemplates are re-rendered.
- `provider` (String) Bootstrap provider name. Default `control_plane.provider` (talos, kubeadm).


<a id="nestedatt--class--control_plane"></a>
### Nested Schema for `class.control_plane`

Optional:

- `deletion` (Dynamic) `ClusterClass.spec.controlPlane.deletion` (`nodeDrainTimeoutSeconds`, `nodeVolumeDetachTimeoutSeconds`, `nodeDeletionTimeoutSeconds`), as CAPI defines it.
- `health_check` (Dynamic) `ClusterClass.spec.controlPlane.healthCheck` (`checks`, `remediation`), as CAPI defines it.



<a id="nestedatt--control_plane"></a>
### Nested Schema for `control_plane`

Optional:

- `infrastructure` (Attributes) The control-plane machines' `<Infra>MachineTemplate`, as a template ref (an existing template, e.g. one an import found). A new revision rolls the control plane. Exclusive with `machine_spec`. (see [below for nested schema](#nestedatt--control_plane--infrastructure))
- `kind` (String) The provider's control-plane kind, when the kind the provider's CRDs resolve to by name is not the one wanted. Recorded at every apply like `infrastructure.kind`. Changing it replaces the cluster.
- `machine_spec` (Dynamic) The control-plane `<Infra>MachineTemplate` spec (Tinkerbell `hardwareAffinity`) as an object with the CRD's camelCase keys, for a cluster that renders its own template: a self-managed cluster, whose CRDs exist only once it is bootstrapped, so no template can precede it. The template is named `<name>-control-plane-<hash of the spec>`; a change is a new template and a control-plane rollout. Nothing is merged under it, so a `null` member is left out. Exclusive with `infrastructure`.
- `provider` (String) Control-plane provider name (`talos`, `kubeadm`). Changing it replaces the cluster.
- `replicas` (Number) Number of control plane machines. Use an odd number for HA (1, 3, 5). Scaled in place.
- `spec` (Dynamic) The `<CP>ControlPlane` spec as an object with the CRD's camelCase keys (Talos `controlPlaneConfig`, kubeadm `kubeadmConfigSpec`), merged over the provider's defaults and `management.providers.control_plane.<name>.resource_config` (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes). `version`, `replicas` and the machine template ref are set by the provider. Applied in place.

<a id="nestedatt--control_plane--infrastructure"></a>
### Nested Schema for `control_plane.infrastructure`

Required:

- `api_group` (String) API group.
- `api_version` (String) `group/version`.
- `kind` (String) Kind.
- `name` (String) Object name.

Optional:

- `namespace` (String) Namespace.



<a id="nestedatt--infrastructure"></a>
### Nested Schema for `infrastructure`

Required:

- `provider` (String) Infrastructure provider name as clusterctl knows it (`tinkerbell`, `docker`). Changing it replaces the cluster.

Optional:

- `kind` (String) The provider's cluster kind (`DevCluster` for CAPD's in-memory backend), when the kind the provider's CRDs resolve to by name is not the one wanted; the provider's other kinds follow its family (`DevMachineTemplate`). The kind in use is recorded at every apply, and a change of what the CRDs resolve to is refused until it is set. Changing it replaces the cluster.
- `spec` (Dynamic) The `<Infra>Cluster` spec as an object with the CRD's camelCase keys (Tinkerbell `templateInline`), merged over the provider's defaults and, for a self-managed cluster, over `management.providers.infrastructure.<name>.resource_config` (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes). Applied in place.


<a id="nestedatt--inventory"></a>
### Nested Schema for `inventory`

Optional:

- `machine` (Attributes List) Inline machine definitions. (see [below for nested schema](#nestedatt--inventory--machine))
- `manage` (Boolean) Create the Tinkerbell Hardware, rufio Machine and Secret objects for the inventory. Set `false` when those objects are managed elsewhere.
- `source` (String) Path to a hardware inventory file (CSV or YAML).

<a id="nestedatt--inventory--machine"></a>
### Nested Schema for `inventory.machine`

Required:

- `hostname` (String) Machine hostname. Must be unique.
- `network` (Attributes) Network configuration. (see [below for nested schema](#nestedatt--inventory--machine--network))

Optional:

- `bmc` (Attributes) BMC configuration. (see [below for nested schema](#nestedatt--inventory--machine--bmc))
- `disk` (Attributes) Boot disk configuration. (see [below for nested schema](#nestedatt--inventory--machine--disk))
- `labels` (Map of String) Labels. Use `type=cp` for control plane, `type=worker` for workers.

<a id="nestedatt--inventory--machine--network"></a>
### Nested Schema for `inventory.machine.network`

Required:

- `gateway` (String) Default gateway.
- `ip_address` (String) Primary IP address.
- `mac_address` (String) Primary NIC MAC address.
- `netmask` (String) Network mask.

Optional:

- `nameservers` (List of String) DNS nameservers.
- `vlan_id` (String) VLAN ID.


<a id="nestedatt--inventory--machine--bmc"></a>
### Nested Schema for `inventory.machine.bmc`

Required:

- `address` (String) BMC endpoint: `host`, `host:port`, or `scheme://host:port`. A port applies to Redfish and Intel AMT; a scheme applies to Intel AMT (e.g. `https://10.0.0.160:16993` for TLS-only AMT).
- `password` (String, Sensitive) BMC password.
- `username` (String) BMC username.


<a id="nestedatt--inventory--machine--disk"></a>
### Nested Schema for `inventory.machine.disk`

Required:

- `device` (String) Disk device path.




<a id="nestedatt--management"></a>
### Nested Schema for `management`

Optional:

- `bootstrap` (Attributes) Transient bootstrap cluster configuration, used once at create. `type = "kind"` (default) creates a kind cluster on the machine running Terraform, named `<name>-bootstrap` (`<namespace>-<name>-bootstrap` outside the default namespace). `type = "coreos"` boots one `inventory.machine` entry from the stock Fedora CoreOS live ISO, customized by the provider to run k3s from RAM (see `coreos`); `type = "kairos"` boots it from a user-built Kairos live ISO (see `kairos`). Nothing is written to a live node's disk, and after the self-managed pivot it is powered off and provisioned by CAPT as an ordinary cluster member. Beyond `status.bootstrap_cluster` while it is in use, only the progress record in private state remembers the bootstrap cluster (its type, name and, for kind, the machine it runs on), and for `coreos` `provider_secrets` the certificate authorities its node was started with. Create-only, changed in place: while a create is resuming, the resume uses the new values (a longer `boot.timeout`, another `boot.device`, a fixed `coreos.serve.url`); once the create has finished, the new values are recorded and nothing happens. Only `type` and `machine` changed while the bootstrap cluster is still in use replace the cluster: the resume finds the bootstrap by what was recorded. (see [below for nested schema](#nestedatt--management--bootstrap))
- `cluster` (Attributes) A `capi_cluster` that manages this one: `management = { cluster = capi_cluster.<management>.ref }`. Set it to `capi_cluster.<name>.ref`, or write `{ name, namespace, connection }` for a cluster outside the configuration. A change is applied in place. (see [below for nested schema](#nestedatt--management--cluster))
- `kubeconfig` (String, Sensitive) Kubeconfig content of an existing management cluster.
- `kubernetes` (Attributes) Kubernetes connection to an existing management cluster, with the attributes of the `kubernetes` provider: `config_path`/`config_paths` with `config_context*`, or `host` with a token, a client certificate or basic auth. (see [below for nested schema](#nestedatt--management--kubernetes))
- `providers` (Attributes) The CAPI providers this cluster needs, keyed by provider name per type (`clusterctl init`; changed entries are `clusterctl upgrade apply`). Self-managed: installed on the bootstrap cluster and again on the cluster before the move; a removed `ipam` or `addon` entry is deleted. On an existing management cluster: leave it out to keep hands off providers someone else manages (no clusterctl call at all); providers already installed are adopted; nothing is ever deleted except, with `uninstall`, what this cluster installed when it is destroyed. (see [below for nested schema](#nestedatt--management--providers))
- `self_managed` (Boolean) Stand the cluster up through a bootstrap cluster and pivot CAPI management into it (`clusterctl move`). Required for Tinkerbell. Immutable.
- `uninstall` (Boolean) On destroy, remove the providers this cluster installed on an existing management cluster once the cluster is gone (`clusterctl delete`, keeping CRDs). Providers that were already installed are left. Default `false`: leave it so when the management cluster is shared.

<a id="nestedatt--management--bootstrap"></a>
### Nested Schema for `management.bootstrap`

Optional:

- `addons` (Attributes) The bootstrap cluster's own stack, installed right after its CAPI providers are initialized (`prerequisites`, `helm`, `manifests`, in that order) and uninstalled before management moves to the workload cluster: a Tinkerbell on host networking bound to the node's address, so the first control-plane machine can netboot. The workload cluster's own addons (its CNI, its Tinkerbell) are `HelmChartProxy` and `ClusterResourceSet` objects declared in `manifests.management`; CAAPH installs them once the control plane is initialized and they move with the cluster. (see [below for nested schema](#nestedatt--management--bootstrap--addons))
- `boot` (Attributes) How the node is booted into the live image. (see [below for nested schema](#nestedatt--management--bootstrap--boot))
- `coreos` (Attributes) Disposable live node for `type = "coreos"`: the stock Fedora CoreOS live ISO, customized by the provider in place (no external tools) with an Ignition config that runs k3s entirely from RAM and the kernel arguments `coreos.liveiso.fromram` (the root image is copied to RAM, so the media is not read after boot) and `enforcing=0` (SELinux permissive: k3s runs without its SELinux policy on a node that is thrown away after the pivot), booted from virtual media through the machine's BMC or by hand with `boot.method = "manual"`. Nothing is written to its disk. The provider generates the k3s certificate authorities and reaches the node over the Kubernetes API with its own admin certificate; there is no SSH. Until the pivot the authorities are kept in `provider_secrets` (keys under `coreos/`), so a resumed apply reaches the same node. The media is ejected as soon as the node answers (the customized ISO holds the authorities' keys, and nothing reads it once the root image is in RAM). The provider uses the node as the management cluster until the pivot, then powers it off. Requires `management.self_managed = true`. (see [below for nested schema](#nestedatt--management--bootstrap--coreos))
- `kairos` (Attributes) Disposable live node for `type = "kairos"`: a user-built Kairos ISO (AuroraBoot's `kairos.iso.custom.iso` with the cloud-config embedded: `k3s.enabled`, the SSH key, the node's static address, `kairos.ram` on the live command line) booted from virtual media through the machine's BMC, or by hand with `boot.method = "manual"`. The provider reads the k3s kubeconfig over SSH, uses the node as the management cluster until the pivot, then ejects the media and powers it off. Requires `management.self_managed = true`. (see [below for nested schema](#nestedatt--management--bootstrap--kairos))
- `kind` (Attributes) The kind bootstrap cluster (`type = "kind"`). Create-only like the rest of the block: used when the bootstrap cluster is created. (see [below for nested schema](#nestedatt--management--bootstrap--kind))
- `machine` (String) Hostname of the `inventory.machine` entry to boot the live image on. Its `bmc` and `network.ip_address` are used; a live node writes nothing to disk and needs no `disk`. Required when `type` is `coreos` or `kairos`.
- `on_failure` (String) What a failed create does. `resume` (default): the resource is saved with the phase reached in `status.phase` and the error in `status.error`, nothing is torn down, and the next apply continues from there; `destroy` tears everything down at any phase. `fail`: the apply fails and nothing is saved (no taint, no destroy): the bootstrap cluster is removed and, if the cluster objects were already applied, the Cluster is deleted from it first so Cluster API powers off what it provisioned; a bootstrap that cannot be removed is reported in a warning. The next apply creates from scratch. `resume` is for an operator at the keyboard with hardware that takes long to come up; `fail` is for CI. Once CAPI management has moved to the cluster, a failure is always kept for the resume whatever this says: replacing the cluster then would provision its machines a second time. A resume or destroy that needs a kind bootstrap cluster stops at plan time when run on another machine than the one it lives on.
- `type` (String) Bootstrap cluster type: `kind`, `coreos` or `kairos`.

<a id="nestedatt--management--bootstrap--addons"></a>
### Nested Schema for `management.bootstrap.addons`

Optional:

- `helm` (Attributes List) Helm releases installed in order. (see [below for nested schema](#nestedatt--management--bootstrap--addons--helm))
- `manifests` (List of String) Raw YAML manifests applied after the Helm releases.
- `prerequisites` (List of String) Raw YAML manifests applied before the Helm releases, for objects the releases depend on.

<a id="nestedatt--management--bootstrap--addons--helm"></a>
### Nested Schema for `management.bootstrap.addons.helm`

Required:

- `chart` (String) `oci://` chart reference, or a chart name used with `repository`.
- `name` (String) Release name.
- `namespace` (String) Release namespace (created if missing).

Optional:

- `repository` (String) HTTP chart repository URL. Ignored for `oci://` charts.
- `timeout` (String) Install timeout as a Go duration.
- `values` (String) Chart values as a YAML string.
- `version` (String) Chart version. Latest when empty.



<a id="nestedatt--management--bootstrap--boot"></a>
### Nested Schema for `management.bootstrap.boot`

Optional:

- `attempts` (Number) Boot attempts before giving up, at least 1.
- `device` (String) Firmware boot target for attached virtual media: `cdrom` (default) or `usb`. Set `usb` for BMCs that expose virtual media as a USB device (many KVM-over-IP dongles such as NanoKVM), where a CD-ROM boot override never selects the media.
- `method` (String) `auto` or `virtual_media` attach the ISO through the BMC (Intel AMT storage redirection, or bmclib virtual media plus a one-shot boot override) and power the node on. `manual` drives no BMC: the node is booted by hand (a USB stick and a power button) and only waited for, and powered off by hand after the pivot.
- `timeout` (String) Per-attempt wait for the node to answer after a boot (a CoreOS node's Kubernetes API, a Kairos node's SSH), as a Go duration (e.g. `15m`).


<a id="nestedatt--management--bootstrap--coreos"></a>
### Nested Schema for `management.bootstrap.coreos`

Required:

- `iso` (Attributes) The stock Fedora CoreOS live ISO (`fedora-coreos-<version>-live-iso.x86_64.iso`). (see [below for nested schema](#nestedatt--management--bootstrap--coreos--iso))

Optional:

- `address` (String) Where the node's Kubernetes API answers (port 6443); also a SAN of its serving certificate. Defaults to the bootstrap machine's `network.ip_address`. The node takes its address from DHCP: reserve it for the machine's MAC address, or set it with `kernel_args` (`ip=<address>::<gateway>:<netmask>:<hostname>:<interface>:none`) or a NetworkManager keyfile in `ignition`.
- `ignition` (String) An extra Ignition config (JSON, spec 3.x: `jsonencode(...)` or a Butane translation) merged over the provider's through `ignition.config.merge`: users and SSH keys for debugging, k3s auto-deploy manifests under `/var/lib/rancher/k3s/server/manifests` (see `workloads`), NetworkManager keyfiles, units. It is embedded in the ISO whole (the area holds 256 KiB compressed on Fedora CoreOS 44): fetch large files with `storage.files[].contents.source`.
- `k3s` (Attributes) The k3s server the node runs. (see [below for nested schema](#nestedatt--management--bootstrap--coreos--k3s))
- `kernel_args` (List of String) Extra kernel arguments, after `coreos.liveiso.fromram enforcing=0` (e.g. `ip=...` or `console=ttyS0,115200n8`).
- `serve` (Attributes) How a BMC fetches the customized ISO: an HTTP server (with range requests) on the machine running Terraform, up only while the node boots. A BMC that fetches virtual media over HTTP (Redfish) needs this or `upload = true`, not both; Intel AMT streams the local copy over storage redirection without either, and a manual boot uses neither. A create on another BMC with neither fails naming them. The ISO holds the cluster's CA keys: serve it on a network only the BMC reaches. (see [below for nested schema](#nestedatt--management--bootstrap--coreos--serve))
- `upload` (Boolean) Push the customized ISO to the BMC with Redfish `VirtualMedia.InsertMedia` (`TransferMethod = Upload`, a multipart POST to the CD virtual media) instead of serving it: the BMC never has to reach the machine running Terraform, and `serve` is not set (one of the two is, unless `boot.method = "manual"`). It uses the machine's `bmc` address and credentials (HTTP basic auth, https with the BMC's self-signed certificate accepted). An upload takes minutes on a slow BMC (about 2.7 MB/s on a NanoKVM, so 6 minutes for a live ISO); it gets 30 minutes, more for a larger image, and each attempt's `boot.timeout` starts after it; a retry boots the image the BMC still holds instead of uploading it again. The ISO holds the cluster's CA keys: it is ejected as soon as the node answers, and on BMCs that stage uploads (NanoKVM) `VirtualMedia.EjectMedia` deletes it. Intel AMT streams the local copy over storage redirection either way.
- `workloads` (Attributes List) Workloads the node starts itself: the releases its extra Ignition config installs as k3s `HelmChart` manifests (its Tinkerbell on host networking, a load balancer for its address). Each entry names a namespace and a label selector, `app.kubernetes.io/instance=<release>` for a Helm chart. The provider waits until every entry matches at least one ready Deployment, StatefulSet or DaemonSet before it applies the cluster objects, and in the handover, where it uninstalls `addons`, stops them: Deployments and StatefulSets are scaled to zero and DaemonSets given a node selector no node carries, then it waits until no pod matches. k3s runs Helm again only when a `HelmChart` changes, so nothing restarts them before the node is powered off. Use it for a stack the node brings up without the provider; `addons` for one the provider installs. (see [below for nested schema](#nestedatt--management--bootstrap--coreos--workloads))

<a id="nestedatt--management--bootstrap--coreos--iso"></a>
### Nested Schema for `management.bootstrap.coreos.iso`

Required:

- `url` (String) An `http(s)` URL, downloaded once into `<user cache dir>/terraform-provider-capi/iso/<sha256>.iso`, or a local path.

Optional:

- `output` (String) Also write the customized ISO to this path (mode 0600): the image to boot by hand with `boot.method = "manual"`, where it is required, or to inspect. It holds the cluster's CA keys.
- `sha256` (String) The image's SHA-256, in hex. Required for a URL; checked on download and on every cached copy, and for a local path when set.


<a id="nestedatt--management--bootstrap--coreos--k3s"></a>
### Nested Schema for `management.bootstrap.coreos.k3s`

Optional:

- `args` (List of String) Extra `k3s server` arguments, after the provider's own (`--disable=traefik --write-kubeconfig-mode=644 --snapshotter=native --tls-san=<address>`; the native snapshotter because the live root is overlayfs).
- `sha256` (String) SHA-256 of `url`, in hex; defaults to the pinned release's.
- `url` (String) The k3s binary, fetched and verified by Ignition at boot (it does not fit the ISO's embed area), so the node needs to reach it. Defaults to the pinned `v1.37.1+k3s1` amd64 release; set it together with `sha256`.


<a id="nestedatt--management--bootstrap--coreos--serve"></a>
### Nested Schema for `management.bootstrap.coreos.serve`

Required:

- `listen` (String) Address the server binds, e.g. `0.0.0.0:8087`.
- `url` (String) Base URL the BMC reaches the server at, e.g. `http://10.1.40.5:8087`; the ISO is `<url>/<name>-bootstrap.iso`.


<a id="nestedatt--management--bootstrap--coreos--workloads"></a>
### Nested Schema for `management.bootstrap.coreos.workloads`

Required:

- `namespace` (String) Namespace of the workloads.
- `selector` (String) Label selector of the workloads and their pods, e.g. `app.kubernetes.io/instance=tinkerbell`.



<a id="nestedatt--management--bootstrap--kairos"></a>
### Nested Schema for `management.bootstrap.kairos`

Required:

- `iso` (String) The live image: an `http(s)` URL the BMC fetches as virtual media, or with Intel AMT storage redirection also a local path. Informational with `boot.method = "manual"`.
- `ssh` (Attributes) How the live node is reached. (see [below for nested schema](#nestedatt--management--bootstrap--kairos--ssh))

Optional:

- `address` (String) Address the live node takes (SSH and the Kubernetes API). Defaults to the bootstrap machine's `network.ip_address`.
- `workloads` (Attributes List) Workloads the node starts itself: the releases its cloud-config installs as k3s `HelmChart` manifests (its Tinkerbell on host networking, a load balancer for its address). Each entry names a namespace and a label selector, `app.kubernetes.io/instance=<release>` for a Helm chart. The provider waits until every entry matches at least one ready Deployment, StatefulSet or DaemonSet before it applies the cluster objects, and in the handover, where it uninstalls `addons`, stops them: Deployments and StatefulSets are scaled to zero and DaemonSets given a node selector no node carries, then it waits until no pod matches. k3s runs Helm again only when a `HelmChart` changes, so nothing restarts them before the node is powered off. Use it for a stack the node brings up without the provider; `addons` for one the provider installs. (see [below for nested schema](#nestedatt--management--bootstrap--kairos--workloads))

<a id="nestedatt--management--bootstrap--kairos--ssh"></a>
### Nested Schema for `management.bootstrap.kairos.ssh`

Required:

- `private_key` (String, Sensitive) PEM-encoded private key whose public half is in the cloud-config's `ssh_authorized_keys`.

Optional:

- `host_key` (String) The node's SSH host public key in `authorized_keys` format, when the ISO embeds one; any other host key is then refused. A live image that runs from RAM generates a new host key at every boot, so by default none is checked.
- `port` (Number) SSH port.
- `user` (String) Login the cloud-config authorizes.


<a id="nestedatt--management--bootstrap--kairos--workloads"></a>
### Nested Schema for `management.bootstrap.kairos.workloads`

Required:

- `namespace` (String) Namespace of the workloads.
- `selector` (String) Label selector of the workloads and their pods, e.g. `app.kubernetes.io/instance=tinkerbell`.



<a id="nestedatt--management--bootstrap--kind"></a>
### Nested Schema for `management.bootstrap.kind`

Optional:

- `node_image` (String) The node image kind runs (`kindest/node:v1.31.0`, or the same image in an air-gapped registry). Default: kind's own image for its release.



<a id="nestedatt--management--cluster"></a>
### Nested Schema for `management.cluster`

Required:

- `connection` (Attributes, Sensitive) How to reach the cluster that manages it. Exactly one of `kubeconfig`, `kubernetes`, or `endpoint` with `secrets`. (see [below for nested schema](#nestedatt--management--cluster--connection))
- `name` (String) Name of the Cluster.

Optional:

- `namespace` (String) Namespace of the Cluster. Default `default`.

<a id="nestedatt--management--cluster--connection"></a>
### Nested Schema for `management.cluster.connection`

Optional:

- `endpoint` (String) API endpoint of a cluster that manages itself; with `secrets`, each operation derives a short-lived admin credential.
- `kubeconfig` (String, Sensitive) Kubeconfig content of the managing cluster.
- `kubernetes` (Attributes) Kubernetes connection to the managing cluster, with the attributes of the `kubernetes` provider: `config_path`/`config_paths` with `config_context*`, or `host` with a token, a client certificate or basic auth. (see [below for nested schema](#nestedatt--management--cluster--connection--kubernetes))
- `secrets` (Map of String, Sensitive) Root secrets of a cluster that manages itself (`capi_cluster.provider_secrets`), keyed `<secret>/<key>`.
- `secrets_cluster` (String) The self-managed cluster `endpoint` and `secrets` belong to. Default the referenced cluster.

<a id="nestedatt--management--cluster--connection--kubernetes"></a>
### Nested Schema for `management.cluster.connection.kubernetes`

Optional:

- `client_certificate` (String) PEM-encoded client certificate for TLS authentication.
- `client_key` (String, Sensitive) PEM-encoded client certificate key for TLS authentication.
- `cluster_ca_certificate` (String) PEM-encoded root certificates bundle for TLS authentication.
- `config_context` (String) Context to choose from the kubeconfig.
- `config_context_auth_info` (String) Kubeconfig user to use with the context.
- `config_context_cluster` (String) Kubeconfig cluster to use with the context.
- `config_path` (String) Path to a kubeconfig file (`~` is expanded).
- `config_paths` (List of String) Paths to kubeconfig files, merged in order.
- `host` (String) The hostname (in form of URI) of the Kubernetes API server.
- `insecure` (Boolean) Whether the server is accessed without verifying its TLS certificate.
- `password` (String, Sensitive) The password for HTTP basic authentication.
- `proxy_url` (String) URL of the proxy to reach the API server through.
- `tls_server_name` (String) Server name sent for SNI and checked against the server certificate.
- `token` (String, Sensitive) Bearer token.
- `username` (String) The username for HTTP basic authentication.




<a id="nestedatt--management--kubernetes"></a>
### Nested Schema for `management.kubernetes`

Optional:

- `client_certificate` (String) PEM-encoded client certificate for TLS authentication.
- `client_key` (String, Sensitive) PEM-encoded client certificate key for TLS authentication.
- `cluster_ca_certificate` (String) PEM-encoded root certificates bundle for TLS authentication.
- `config_context` (String) Context to choose from the kubeconfig.
- `config_context_auth_info` (String) Kubeconfig user to use with the context.
- `config_context_cluster` (String) Kubeconfig cluster to use with the context.
- `config_path` (String) Path to a kubeconfig file (`~` is expanded).
- `config_paths` (List of String) Paths to kubeconfig files, merged in order.
- `host` (String) The hostname (in form of URI) of the Kubernetes API server.
- `insecure` (Boolean) Whether the server is accessed without verifying its TLS certificate.
- `password` (String, Sensitive) The password for HTTP basic authentication.
- `proxy_url` (String) URL of the proxy to reach the API server through.
- `tls_server_name` (String) Server name sent for SNI and checked against the server certificate.
- `token` (String, Sensitive) Bearer token.
- `username` (String) The username for HTTP basic authentication.


<a id="nestedatt--management--providers"></a>
### Nested Schema for `management.providers`

Optional:

- `addon` (Attributes Map) Addon providers, keyed by name (`helm`). An empty object installs the default release. Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`, an added entry is installed, and a removed entry is deleted from the management cluster (`clusterctl delete`, keeping its CRDs). (see [below for nested schema](#nestedatt--management--providers--addon))
- `bootstrap` (Attributes Map) Bootstrap providers, keyed by name (`kubeadm`, `talos`). Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`. Adding or removing an entry changes the kinds of the generated cluster objects and recreates the cluster. (see [below for nested schema](#nestedatt--management--providers--bootstrap))
- `control_plane` (Attributes Map) Control plane providers, keyed by name (`kubeadm`, `talos`). Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`. Adding or removing an entry changes the kinds of the generated cluster objects and recreates the cluster. (see [below for nested schema](#nestedatt--management--providers--control_plane))
- `core` (Attributes Map) Core CAPI provider, keyed by name (`cluster-api`). Omit to let clusterctl install the default. Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`; removing the entry only stops pinning the version. (see [below for nested schema](#nestedatt--management--providers--core))
- `infrastructure` (Attributes Map) Infrastructure provider, keyed by name (`docker`, `tinkerbell`). Exactly one entry; it is the cluster's `infrastructure.provider` by default. Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`. Adding or removing an entry changes the kinds of the generated cluster objects and recreates the cluster. (see [below for nested schema](#nestedatt--management--providers--infrastructure))
- `ipam` (Attributes Map) IPAM providers, keyed by name (`in-cluster`, `unifi`). Each value is a provider object modeled after the cluster-api-operator provider CRDs (`operator.cluster.x-k8s.io/v1alpha2`); customizations are applied natively by wrapping the clusterctl repository factory, so the operator itself is not required. Entries are owned by this resource: a changed entry (version, fetch config, customizations) is upgraded in place with `clusterctl upgrade apply`, an added entry is installed, and a removed entry is deleted from the management cluster (`clusterctl delete`, keeping its CRDs). (see [below for nested schema](#nestedatt--management--providers--ipam))

<a id="nestedatt--management--providers--addon"></a>
### Nested Schema for `management.providers.addon`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--management--providers--addon--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--management--providers--addon--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--management--providers--addon--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--management--providers--addon--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--management--providers--addon--deployment"></a>
### Nested Schema for `management.providers.addon.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--management--providers--addon--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--management--providers--addon--deployment--containers"></a>
### Nested Schema for `management.providers.addon.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--management--providers--addon--fetch_config"></a>
### Nested Schema for `management.providers.addon.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--management--providers--addon--manager"></a>
### Nested Schema for `management.providers.addon.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--management--providers--addon--patches"></a>
### Nested Schema for `management.providers.addon.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--management--providers--addon--patches--target))

<a id="nestedatt--management--providers--addon--patches--target"></a>
### Nested Schema for `management.providers.addon.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--management--providers--bootstrap"></a>
### Nested Schema for `management.providers.bootstrap`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--management--providers--bootstrap--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--management--providers--bootstrap--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--management--providers--bootstrap--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--management--providers--bootstrap--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--management--providers--bootstrap--deployment"></a>
### Nested Schema for `management.providers.bootstrap.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--management--providers--bootstrap--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--management--providers--bootstrap--deployment--containers"></a>
### Nested Schema for `management.providers.bootstrap.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--management--providers--bootstrap--fetch_config"></a>
### Nested Schema for `management.providers.bootstrap.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--management--providers--bootstrap--manager"></a>
### Nested Schema for `management.providers.bootstrap.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--management--providers--bootstrap--patches"></a>
### Nested Schema for `management.providers.bootstrap.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--management--providers--bootstrap--patches--target))

<a id="nestedatt--management--providers--bootstrap--patches--target"></a>
### Nested Schema for `management.providers.bootstrap.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--management--providers--control_plane"></a>
### Nested Schema for `management.providers.control_plane`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--management--providers--control_plane--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--management--providers--control_plane--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--management--providers--control_plane--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--management--providers--control_plane--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--management--providers--control_plane--deployment"></a>
### Nested Schema for `management.providers.control_plane.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--management--providers--control_plane--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--management--providers--control_plane--deployment--containers"></a>
### Nested Schema for `management.providers.control_plane.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--management--providers--control_plane--fetch_config"></a>
### Nested Schema for `management.providers.control_plane.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--management--providers--control_plane--manager"></a>
### Nested Schema for `management.providers.control_plane.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--management--providers--control_plane--patches"></a>
### Nested Schema for `management.providers.control_plane.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--management--providers--control_plane--patches--target))

<a id="nestedatt--management--providers--control_plane--patches--target"></a>
### Nested Schema for `management.providers.control_plane.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--management--providers--core"></a>
### Nested Schema for `management.providers.core`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--management--providers--core--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--management--providers--core--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--management--providers--core--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--management--providers--core--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--management--providers--core--deployment"></a>
### Nested Schema for `management.providers.core.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--management--providers--core--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--management--providers--core--deployment--containers"></a>
### Nested Schema for `management.providers.core.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--management--providers--core--fetch_config"></a>
### Nested Schema for `management.providers.core.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--management--providers--core--manager"></a>
### Nested Schema for `management.providers.core.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--management--providers--core--patches"></a>
### Nested Schema for `management.providers.core.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--management--providers--core--patches--target))

<a id="nestedatt--management--providers--core--patches--target"></a>
### Nested Schema for `management.providers.core.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--management--providers--infrastructure"></a>
### Nested Schema for `management.providers.infrastructure`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--management--providers--infrastructure--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--management--providers--infrastructure--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--management--providers--infrastructure--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--management--providers--infrastructure--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--management--providers--infrastructure--deployment"></a>
### Nested Schema for `management.providers.infrastructure.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--management--providers--infrastructure--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--management--providers--infrastructure--deployment--containers"></a>
### Nested Schema for `management.providers.infrastructure.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--management--providers--infrastructure--fetch_config"></a>
### Nested Schema for `management.providers.infrastructure.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--management--providers--infrastructure--manager"></a>
### Nested Schema for `management.providers.infrastructure.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--management--providers--infrastructure--patches"></a>
### Nested Schema for `management.providers.infrastructure.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--management--providers--infrastructure--patches--target))

<a id="nestedatt--management--providers--infrastructure--patches--target"></a>
### Nested Schema for `management.providers.infrastructure.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.




<a id="nestedatt--management--providers--ipam"></a>
### Nested Schema for `management.providers.ipam`

Optional:

- `additional_manifests` (String) Inline YAML content of additional manifests to apply along with the provider components. Supports multi-document YAML (separated by `---`).
- `config_variables` (Map of String) Template variables injected into the provider's component YAML during processing (`${VAR}` substitution). These take precedence over clusterctl config and environment variables.
- `deployment` (Attributes) Deployment customization for the provider controller. (see [below for nested schema](#nestedatt--management--providers--ipam--deployment))
- `fetch_config` (Attributes) Where provider components are fetched from. Set `owner` (and `repository` for providers clusterctl does not know) to build `https://github.com/{owner}/{repository}/releases/{version}/{type}-components.yaml`; `url` and `oci` are used verbatim and exclude the other attributes. (see [below for nested schema](#nestedatt--management--providers--ipam--fetch_config))
- `manager` (Attributes) Controller manager configuration for the provider. (see [below for nested schema](#nestedatt--management--providers--ipam--manager))
- `manifest_patches` (List of String) JSON merge patches applied to rendered provider manifests. Each entry is an inline YAML/JSON blob string (RFC 7396). Cannot be used together with `patches`.
- `namespace` (String) Namespace clusterctl installs the provider into (its target namespace). Unset, clusterctl takes it from the single `Namespace` object in the provider's components, which fails with "target namespace can't be defaulted" for a provider that ships none, such as the UniFi IPAM provider (`unifi-ipam-system`, as the CAPI Operator installs it). Used when the provider is installed; changing it later does not move an installed provider.
- `patches` (Attributes List) Strategic merge patches or RFC 6902 JSON patches applied to rendered provider manifests. Cannot be used together with `manifest_patches`. (see [below for nested schema](#nestedatt--management--providers--ipam--patches))
- `resource_config` (String) Provider-specific settings as a YAML or JSON object (typically `yamlencode({ ... })`), deep-merged into the spec of the provider's generated cluster object (RFC 7396: nested maps merge, lists and scalars replace, `null` deletes): `infrastructure` → the `<Infra>Cluster` (or `<Infra>ClusterTemplate` with `cluster_class`), `control_plane` → the `<CP>ControlPlane` (or its template), `bootstrap` → the default worker `<Bootstrap>ConfigTemplate`. Use the CRD's camelCase field names. Not valid on `core`, `ipam` or `addon`. Changes apply in place.
- `secret_config_variables` (Map of String, Sensitive) Sensitive template variables injected into the provider's component YAML. Same mechanism as `config_variables` but for secret values.
- `version` (String) Release tag to install (e.g. `v0.7.9`). Omit for clusterctl's latest release; a provider already installed on the management cluster is then kept at its installed version rather than re-resolved.

<a id="nestedatt--management--providers--ipam--deployment"></a>
### Nested Schema for `management.providers.ipam.deployment`

Optional:

- `containers` (Attributes List) Container overrides for the provider deployment. (see [below for nested schema](#nestedatt--management--providers--ipam--deployment--containers))
- `node_selector` (Map of String) Node selector labels for pod scheduling.
- `replicas` (Number) Number of desired pods. Defaults to 1.
- `service_account_name` (String) Service account name for the provider pod.

<a id="nestedatt--management--providers--ipam--deployment--containers"></a>
### Nested Schema for `management.providers.ipam.deployment.containers`

Required:

- `name` (String) Container name. Must match an existing container in the deployment.

Optional:

- `args` (Map of String) Extra arguments passed to the container entrypoint. Explicit ManagerSpec values take precedence.
- `command` (List of String) Override for the container entrypoint command.
- `image_url` (String) Container image URL override.



<a id="nestedatt--management--providers--ipam--fetch_config"></a>
### Nested Schema for `management.providers.ipam.fetch_config`

Optional:

- `oci` (String) OCI artifact reference (e.g. `oci://ghcr.io/org/provider`).
- `owner` (String) GitHub owner or organization. Defaults to clusterctl's built-in repository for this provider.
- `repository` (String) GitHub repository name. Defaults to clusterctl's built-in repository for this provider; required for providers clusterctl does not know.
- `url` (String) Full clusterctl components URL (e.g. `https://github.com/{owner}/{repo}/releases/v1.0.0/infrastructure-components.yaml`).


<a id="nestedatt--management--providers--ipam--manager"></a>
### Nested Schema for `management.providers.ipam.manager`

Optional:

- `additional_args` (Map of String) Additional arguments passed as container args to the controller manager.
- `feature_gates` (Map of Boolean) Provider-specific feature gates passed as `--feature-gates` to the controller manager.
- `max_concurrent_reconciles` (Number) Maximum number of concurrent reconciles.
- `profiler_address` (String) Bind address for the pprof profiler (e.g., `localhost:6060`). Empty disables profiling.
- `verbosity` (Number) Log verbosity level. Defaults to 1.


<a id="nestedatt--management--providers--ipam--patches"></a>
### Nested Schema for `management.providers.ipam.patches`

Optional:

- `patch` (String) Inline YAML/JSON patch content.
- `target` (Attributes) Target object selector for the patch. (see [below for nested schema](#nestedatt--management--providers--ipam--patches--target))

<a id="nestedatt--management--providers--ipam--patches--target"></a>
### Nested Schema for `management.providers.ipam.patches.target`

Optional:

- `group` (String) API group of the target.
- `kind` (String) Kind of the target.
- `label_selector` (String) Label selector expression.
- `name` (String) Name of the target.
- `namespace` (String) Namespace of the target.
- `version` (String) API version of the target.






<a id="nestedatt--manifests"></a>
### Nested Schema for `manifests`

Optional:

- `management` (List of String) Objects that live on the management cluster (Hardware, rufio Machines and their BMC Secrets, IP pools, HelmChartProxies, ClusterResourceSets, any CR), as YAML or JSON documents (several per element allowed). Applied before the cluster objects, carried to the cluster itself by a self-managed pivot, and owned for the cluster's life: an edited object is re-applied, a removed one deleted from whichever cluster manages this one, and on an existing management cluster all of them are deleted after the cluster on destroy.
- `secrets` (List of String, Sensitive) Documents for the management cluster whose content is sensitive (BMC credentials, an IPAM provider's API key), handled exactly like `management` and applied ahead of it, so an object that reads a Secret finds it. Kept out of plans. On a self-managed cluster this is how credentials reach the bootstrap cluster, which no other resource can write to before the pivot.


<a id="nestedatt--network"></a>
### Nested Schema for `network`

Optional:

- `control_plane_endpoint` (Attributes) API server endpoint (`Cluster.spec.controlPlaneEndpoint`); on bare metal, the control plane VIP. (see [below for nested schema](#nestedatt--network--control_plane_endpoint))
- `pods` (Attributes) Pod network ranges (`clusterNetwork.pods`). (see [below for nested schema](#nestedatt--network--pods))
- `service_domain` (String) Cluster DNS domain (`clusterNetwork.serviceDomain`).
- `services` (Attributes) Service network ranges (`clusterNetwork.services`). (see [below for nested schema](#nestedatt--network--services))

<a id="nestedatt--network--control_plane_endpoint"></a>
### Nested Schema for `network.control_plane_endpoint`

Required:

- `host` (String) Endpoint host or IP.

Optional:

- `port` (Number) Endpoint port (1-65535). Defaults to 6443.


<a id="nestedatt--network--pods"></a>
### Nested Schema for `network.pods`

Optional:

- `cidr_blocks` (List of String) Pod CIDR blocks.


<a id="nestedatt--network--services"></a>
### Nested Schema for `network.services`

Optional:

- `cidr_blocks` (List of String) Service CIDR blocks.



<a id="nestedatt--timeouts"></a>
### Nested Schema for `timeouts`

Optional:

- `create` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours).
- `delete` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours). Setting a timeout for a Delete operation is only applicable if changes are saved into state before the destroy operation occurs.
- `update` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours).


<a id="nestedatt--wait"></a>
### Nested Schema for `wait`

Optional:

- `conditions` (List of String) Cluster conditions that must be True (`Available` is `Ready` on the legacy contract; `ControlPlaneInitialized`, `InfrastructureReady`, ...). Default `["Available"]`; an empty list waits for nothing. A self-managed create always waits for the control plane before the pivot.


<a id="nestedatt--last_operation"></a>
### Nested Schema for `last_operation`

Read-Only:

- `action` (String) `create`, `update`, `adopt` (the first update after an import, which takes fields over from other field managers) or `resume` (`capi_cluster` continuing a create that stopped at a phase).
- `duration` (String) How long the apply took, as a Go duration.
- `events` (Attributes List) What the apply did worth knowing, in order: fields taken over from other field managers, templates retired, providers installed or upgraded, pivot phases reached, media booted or ejected. (see [below for nested schema](#nestedatt--last_operation--events))
- `failures` (Attributes List) What kept the apply from finishing: a machine with its failing conditions, an object's condition a wait timed out on, the phase a cluster create stopped at, or the error itself. (see [below for nested schema](#nestedatt--last_operation--failures))
- `finished` (String) When the apply finished (RFC 3339).
- `outcome` (String) `succeeded`, `failed`, or `resumable` (`capi_cluster`: stopped at a phase, kept for the next apply).
- `started` (String) When the apply started (RFC 3339).
- `waits` (Attributes List) Every condition or readiness wait the apply ran, in order. (see [below for nested schema](#nestedatt--last_operation--waits))

<a id="nestedatt--last_operation--events"></a>
### Nested Schema for `last_operation.events`

Read-Only:

- `message` (String) What happened.
- `reason` (String) A short CamelCase reason (`TemplatesRetired`).
- `time` (String) When (RFC 3339).
- `type` (String) `Normal` or `Warning`.


<a id="nestedatt--last_operation--failures"></a>
### Nested Schema for `last_operation.failures`

Read-Only:

- `message` (String) The controller's or the error's message.
- `object` (String) The object (`Machine ns/name`).
- `reason` (String) A short reason (`Ready=False (NodeNotFound)`).


<a id="nestedatt--last_operation--waits"></a>
### Nested Schema for `last_operation.waits`

Read-Only:

- `conditions` (List of String) What had to hold: condition types, or a short phrase (`answers`).
- `duration` (String) How long the wait took, as a Go duration.
- `message` (String) Why it did not succeed.
- `outcome` (String) `succeeded`, `timed_out` or `failed`.
- `target` (String) What was waited for (`MachineDeployment ns/name`).



<a id="nestedatt--ref"></a>
### Nested Schema for `ref`

Read-Only:

- `connection` (Attributes, Sensitive) How to reach the cluster that manages it. (see [below for nested schema](#nestedatt--ref--connection))
- `name` (String) Name of the Cluster.
- `namespace` (String) Namespace of the Cluster.

<a id="nestedatt--ref--connection"></a>
### Nested Schema for `ref.connection`

Read-Only:

- `endpoint` (String) API endpoint of a cluster that manages itself; with `secrets`, each operation derives a short-lived admin credential.
- `kubeconfig` (String, Sensitive) Kubeconfig content of the managing cluster.
- `kubernetes` (Attributes) Kubernetes connection to the managing cluster, with the attributes of the `kubernetes` provider: `config_path`/`config_paths` with `config_context*`, or `host` with a token, a client certificate or basic auth. (see [below for nested schema](#nestedatt--ref--connection--kubernetes))
- `secrets` (Map of String, Sensitive) Root secrets of a cluster that manages itself (`capi_cluster.provider_secrets`), keyed `<secret>/<key>`.
- `secrets_cluster` (String) The self-managed cluster `endpoint` and `secrets` belong to. Default the referenced cluster.

<a id="nestedatt--ref--connection--kubernetes"></a>
### Nested Schema for `ref.connection.kubernetes`

Read-Only:

- `client_certificate` (String) PEM-encoded client certificate for TLS authentication.
- `client_key` (String, Sensitive) PEM-encoded client certificate key for TLS authentication.
- `cluster_ca_certificate` (String) PEM-encoded root certificates bundle for TLS authentication.
- `config_context` (String) Context to choose from the kubeconfig.
- `config_context_auth_info` (String) Kubeconfig user to use with the context.
- `config_context_cluster` (String) Kubeconfig cluster to use with the context.
- `config_path` (String) Path to a kubeconfig file (`~` is expanded).
- `config_paths` (List of String) Paths to kubeconfig files, merged in order.
- `host` (String) The hostname (in form of URI) of the Kubernetes API server.
- `insecure` (Boolean) Whether the server is accessed without verifying its TLS certificate.
- `password` (String, Sensitive) The password for HTTP basic authentication.
- `proxy_url` (String) URL of the proxy to reach the API server through.
- `tls_server_name` (String) Server name sent for SNI and checked against the server certificate.
- `token` (String, Sensitive) Bearer token.
- `username` (String) The username for HTTP basic authentication.




<a id="nestedatt--status"></a>
### Nested Schema for `status`

Read-Only:

- `bootstrap_cluster` (String) Name of the bootstrap cluster while it is in use (a self-managed create that has not pivoted yet).
- `ca_certificate` (String, Sensitive) CA certificate (PEM).
- `conditions` (Attributes List) The Cluster's conditions. (see [below for nested schema](#nestedatt--status--conditions))
- `description` (String) The cluster's object tree with conditions, as `clusterctl describe` renders it.
- `endpoint` (String) API server URL.
- `error` (String) The error that stopped the last create, when `status.phase` is not `ready`.
- `phase` (String) How far the create workflow came: `bootstrapping`, `initialized`, `control_plane_initialized`, `paused`, `handed_over`, `moved` (the cluster holds its own CAPI objects; the bootstrap is still to be torn down), `pivoted`, `ready`. Anything but `ready` is resumed by the next apply. The finer progress a resume needs (which steps must not run twice, the bootstrap cluster's identity and the machine a kind bootstrap runs on, a kubeconfig for the cluster until its root credential is captured) is kept in the resource's private state, never shown in plans.

<a id="nestedatt--status--conditions"></a>
### Nested Schema for `status.conditions`

Read-Only:

- `message` (String)
- `reason` (String)
- `status` (String)
- `type` (String)

## Import

Import is supported using the following syntax:

In Terraform v1.12.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `identity` attribute, for example:

```terraform
import {
  to = capi_cluster.example
  identity = {
    namespace = "capi-system"
    name      = "my-cluster"
  }
}
```

<!-- schema generated by tfplugindocs -->
### Identity Schema

#### Required

- `name` (String) Name of the object.

#### Optional

- `namespace` (String) Namespace of the object. Default `default`.

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import) can be used, for example:

```shell
#!/bin/bash
# [namespace/]name[@<context>] on the management cluster the kubeconfig
# context names (KUBE_CONFIG_PATH, else ~/.kube/config; no suffix: its current
# context). The kubeconfig file is recorded as an absolute path
# (management.kubernetes.config_path): configure it the same, e.g. with
# pathexpand(), for a first plan without changes. The import reads kubernetes_version, network, the providers and
# specs, and for a topology cluster its ClusterClass and every template the
# class references (recording their live names), so the configuration that
# describes it plans no change. A template that would re-render differently
# fails the import: adopting it would roll machines. The first apply
# afterwards refuses to re-point the Cluster at other objects. A cluster that
# holds its own Cluster object is imported as externally managed, with a
# warning: do not destroy it through this resource.
terraform import capi_cluster.example my-cluster
terraform import capi_cluster.example tinkerbell/talos@admin@talos
```
