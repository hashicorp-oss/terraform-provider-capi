# A pool of bare-metal workers on the talos cluster's stack: its worker
# class, its topology entry and its machines' Hardware and BMC Secrets.
resource "capi_node_pool" "amd64" {
  cluster = capi_cluster.talos.ref
  name    = "amd64"
  variant = "amd64"

  machines = {
    worker-1 = {
      mac = "aa:bb:cc:dd:ee:21"
      bmc = {
        host                = "192.168.2.21"
        protocol            = "redfish"
        username            = "admin"
        password_wo         = var.bmc_password
        credentials_version = 1
      }
    }
  }

  autoscaling = { min = 1, max = 3 }
  rollout     = { strategy = "RollingUpdate", max_surge = 0, max_unavailable = 1 }
}

# A pool on a CAPD cluster: no machines to describe.
resource "capi_node_pool" "workers" {
  cluster  = capi_cluster.dev.ref
  name     = "workers"
  replicas = 2
}

# A topology-mode capi_machine_deployment becomes a pool with a moved block;
# the first apply takes its entry over.
moved {
  from = capi_machine_deployment.amd64
  to   = capi_node_pool.amd64
}
