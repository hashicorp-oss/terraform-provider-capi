# The kubernetes provider writes Secrets on talos.
#
# The default configuration takes the cluster's kubeconfig for the run from
# capi_kubeconfig: read from the talos-kubeconfig Secret, never written to
# state. That kubeconfig reaches the cluster itself; talos holds its own
# Cluster object, so that is also where the cluster's management objects live.
# Objects that build from the cluster use it (the BMC Secrets the Hardware
# names, hardware.tf).

variable "cluster_kubeconfig" {
  description = "Configure the kubernetes provider from the cluster's kubeconfig (capi_kubeconfig). The tests turn it off: they mock the cluster, so it has no kubeconfig to read."
  type        = bool
  default     = true
  nullable    = false
}

# Its own capi configuration (the provider takes no arguments): the tests mock
# the default one, and a mock provider cannot serve an ephemeral resource.
provider "capi" {
  alias = "kubeconfig"
}

ephemeral "capi_kubeconfig" "this" {
  provider = capi.kubeconfig
  count    = var.cluster_kubeconfig ? 1 : 0
  cluster  = capi_cluster.this.ref
}

provider "kubernetes" {
  host                   = one(ephemeral.capi_kubeconfig.this[*].host)
  cluster_ca_certificate = one(ephemeral.capi_kubeconfig.this[*].cluster_ca_certificate)
  client_certificate     = one(ephemeral.capi_kubeconfig.this[*].client_certificate)
  client_key             = one(ephemeral.capi_kubeconfig.this[*].client_key)
  token                  = one(ephemeral.capi_kubeconfig.this[*].token)
}

# The management cluster, from the input capi_cluster.this connects with, for
# an object the cluster needs before it exists: the UniFi credentials Secret
# its IPAM Instance reads (ipam.tf). Configured through the cluster, the
# Secret could only follow it, and the cluster's create waits for machines
# that cannot get an address without it.
provider "kubernetes" {
  alias          = "management"
  config_path    = pathexpand(var.management.config_path)
  config_context = var.management.config_context
}
