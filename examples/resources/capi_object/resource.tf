# Any object of an installed provider; the API version is resolved from its
# CRDs. Only the fields the configuration sets are compared on read.
resource "capi_object" "pool" {
  cluster       = capi_cluster.prod.ref # only its connection is used
  provider_type = "ipam"
  provider_name = "unifi"
  kind          = "UnifiIPPool"
  name          = "workers"
  namespace     = "capi"
  spec = {
    network = "10.0.80.0/24"
    ranges  = [{ start = "10.0.80.100", end = "10.0.80.200" }]
  }
  wait     = { conditions = ["Ready"] }
  timeouts = { create = "5m", update = "5m" }
}

# With an explicit API version, and a seed: fields written once at create
# under their own field manager and then left to the controllers (CAPT writes
# the IPAM address from its claim, Tinkerbell turns netboot off), so their
# live values never plan a change.
resource "capi_object" "hardware" {
  cluster     = capi_cluster.prod.ref
  api_version = "tinkerbell.org/v1alpha2"
  kind        = "Hardware"
  name        = "worker-1"
  namespace   = "capi"
  spec = {
    agentID  = "3c:ec:ef:00:00:01"
    instance = { lookupID = "3c:ec:ef:00:00:01" }
  }
  seed = {
    spec = {
      networkInterfaces = {
        "3c:ec:ef:00:00:01" = {
          dhcp = { ipv4 = { leaseTimeSeconds = 86400 } }
          ipam = {
            ipv4 = {
              address     = "10.0.80.21"
              gateway     = "10.0.80.1"
              prefix      = 24
              hostname    = "worker-1"
              nameservers = ["10.0.80.1", "1.1.1.1"]
              classlessStaticRoutes = [
                { destinationDescriptor = "10.0.80.10/32", router = "10.0.80.1" },
              ]
            }
          }
          netboot = { disabled = false }
        }
      }
    }
  }
}
