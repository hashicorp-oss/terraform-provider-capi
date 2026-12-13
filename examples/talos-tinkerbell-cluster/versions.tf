terraform {
  required_version = ">= 1.11"

  required_providers {
    capi = { source = "hashicorp-oss/capi" }
    # Cilium's BGP objects with bgp.cilium_peering (bgp.tf).
    helm = { source = "hashicorp/helm", version = "~> 3.3" }
  }
}
