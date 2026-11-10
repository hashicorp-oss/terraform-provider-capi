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
