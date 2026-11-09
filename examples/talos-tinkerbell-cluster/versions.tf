terraform {
  required_version = ">= 1.11"

  required_providers {
    capi = { source = "hashicorp-oss/capi" }
    # The Secrets only: the UniFi credentials (ipam.tf) and the BMC
    # credentials (hardware.tf), kept out of capi_cluster's manifests, which
    # are not sensitive. Configured in providers.tf.
    kubernetes = { source = "hashicorp/kubernetes" }
  }
}
