# v7 end to end on CAPD (build plan Task 25): the configuration
# TestAccClusterAndPools (capi/acceptance_v7_test.go) applies first, for a
# run by hand against a kind + CAPD management cluster. The test's later
# steps remove pool b, hand its topology entry to a capi_machine_deployment
# (removed + import) and move it back into a pool (moved).
#
# The management reference stands in for another capi_cluster's ref: a
# scoped token on the management cluster. The test creates it with
# capi.EnsureToken (cluster acc-manager, namespace default); by hand, read
# it from Secret default/acc-manager-capi-token after the test's setup, or
# from any capi_cluster's ref.

terraform {
  required_version = ">= 1.11"
  required_providers {
    capi = { source = "tinkerbell-community/capi" }
    helm = { source = "hashicorp/helm", version = "3.3.0" }
  }
}

variable "management" {
  description = "The managing cluster's reference: name, namespace, endpoint, ca_certificate and token."
  type = object({
    name           = string
    namespace      = string
    endpoint       = string
    ca_certificate = string
    token          = string
  })
  sensitive = true
}

resource "capi_cluster" "test" {
  name               = "acc-v7"
  namespace          = "default"
  kubernetes_version = "v1.31.0"

  stack         = { docker_kubeadm = {} }
  management    = { cluster = var.management }
  control_plane = { replicas = 1 }

  # Bounds a destroy that hangs.
  timeouts = { delete = "15m" }
}

resource "capi_node_pool" "a" {
  cluster  = capi_cluster.test.ref
  name     = "a"
  replicas = 1
}

resource "capi_node_pool" "b" {
  cluster  = capi_cluster.test.ref
  name     = "b"
  replicas = 1
}

ephemeral "capi_kubeconfig" "test" {
  cluster = capi_cluster.test.ref
}

provider "helm" {
  kubernetes = {
    host                   = ephemeral.capi_kubeconfig.test.host
    cluster_ca_certificate = ephemeral.capi_kubeconfig.test.cluster_ca_certificate
    client_certificate     = ephemeral.capi_kubeconfig.test.client_certificate
    client_key             = ephemeral.capi_kubeconfig.test.client_key
  }
}

resource "helm_release" "test" {
  name      = "acc"
  chart     = "${path.module}/../../../../capi/testdata/acc/chart"
  namespace = "default"
  wait      = false
}
