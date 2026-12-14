# Talos on Tinkerbell bare metal, managing itself. The first apply boots
# the bootstrap machine from the stock Fedora CoreOS live ISO, customized to
# run k3s from RAM, builds the cluster from it, moves management into the
# cluster and powers the bootstrap machine off.
resource "capi_cluster" "talos" {
  name               = "talos"
  namespace          = "tinkerbell"
  kubernetes_version = "v1.34.0"

  stack = {
    tinkerbell_talos = {
      talos = {
        version = "v1.11.5"
        image   = { extensions = ["siderolabs/intel-ucode"] }
      }
      tinkerbell = {
        address = "192.168.1.111" # the Tinkerbell stack's service address
        actions = { repository = "ghcr.io/sidero-community/actions", tag = "v1.0.0" }
      }
    }
  }

  network = {
    endpoint = { host = "192.168.1.100" } # the control plane's VIP
    pods     = ["10.244.0.0/16"]
    services = ["10.96.0.0/12"]
    nodes    = { prefix = 24, gateway = "192.168.1.1", nameservers = ["192.168.1.1"] }
  }
  addresses = { range = { start = "192.168.1.101", end = "192.168.1.129" } }
  cni       = { cilium = { version = "1.18.4" } }

  control_plane = {
    machines = {
      cp-1 = {
        mac  = "aa:bb:cc:dd:ee:01"
        ip   = "192.168.1.101"
        disk = "/dev/nvme0n1"
        bmc = {
          host                = "192.168.2.11"
          protocol            = "redfish"
          username            = "admin"
          password_wo         = var.bmc_password # write-only: never in a plan or state
          credentials_version = 1                # bump to send the password again
        }
      }
    }
    health_check = { remediation = { enabled = false } }
  }

  bootstrap = {
    on_failure = "resume" # a failed apply keeps the node and continues next time
    coreos = {
      machine = {
        name = "nuc"
        mac  = "aa:bb:cc:dd:ee:50"
        bmc  = { host = "192.168.2.50", protocol = "redfish", username = "admin", password_wo = var.bmc_password }
      }
      address = "192.168.1.50"
      iso = {
        url    = "https://builds.coreos.fedoraproject.org/prod/streams/stable/builds/44.20261023.3.1/x86_64/fedora-coreos-44.20261023.3.1-live-iso.x86_64.iso"
        sha256 = "c08323ea851e56bb65f5700e51a07f78a049165cea32b26642a7cea5dc2a6ac8"
      }
      serve = {
        listen = "0.0.0.0:8087"
        url    = "http://192.168.1.5:8087" # where the BMC fetches the customized ISO
      }
    }
  }

  deletion_protection = true
}

variable "bmc_password" {
  type      = string
  sensitive = true
}
