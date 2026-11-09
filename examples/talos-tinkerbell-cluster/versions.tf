terraform {
  required_version = ">= 1.11"

  required_providers {
    capi = { source = "hashicorp-oss/capi" }
    # One object only: the UniFi credentials Secret (ipam.tf), kept out of
    # capi_cluster's manifests, which are not sensitive.
    kubernetes = { source = "hashicorp/kubernetes" }
  }
}
