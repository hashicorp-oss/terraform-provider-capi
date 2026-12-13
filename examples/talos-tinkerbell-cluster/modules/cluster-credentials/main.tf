# A Talos cluster's credentials, read through its ref's scoped token for the
# length of a run and never written to state: the kubeconfig the root module configures its
# providers with, and the Cluster API root secrets in the shapes
# cluster-bootstrap's core module takes them (its base chart keeps the
# <cluster>-talos, -talosconfig, -ca and -kubeconfig Secrets).
#
# What cluster-bootstrap's secrets and bootstrap modules produced: there, the
# machine secrets were generated once and kept in 1Password, and the
# kubeconfig came from the Talos provider. Here they are what the cluster
# itself holds: CACPPT generates them for a cluster it creates (the pivot
# moves them with the cluster), and on talos they are the ones
# cluster-bootstrap seeded. The token's Role must grant these Secrets: a Role
# narrowed to the kinds the stack renders would refuse every read here. Handing core the values the cluster already has
# keeps its base chart's re-render, on a secrets_revision bump, a no-op.
#
# A child module because ephemeral outputs are not allowed in a root one:
#
#   module "credentials" {
#     source  = "./examples/talos-tinkerbell-cluster/modules/cluster-credentials"
#     cluster = module.cluster.ref
#   }
#
#   provider "kubernetes" {
#     host                   = module.credentials.kubernetes.host
#     cluster_ca_certificate = module.credentials.kubernetes.cluster_ca_certificate
#     client_certificate     = module.credentials.kubernetes.client_certificate
#     client_key             = module.credentials.kubernetes.client_key
#   }

variable "cluster" {
  description = "The cluster's reference: capi_cluster.<name>.ref, or the talos-tinkerbell-cluster module's `ref` output."
  type        = any
  sensitive   = true
  nullable    = false
}

# The provider's connection for the run: the <cluster>-kubeconfig Secret
# Cluster API writes, as clusterctl get kubeconfig reads it.
ephemeral "capi_kubeconfig" "this" {
  cluster = var.cluster
}

ephemeral "capi_cluster_secret" "kubeconfig" {
  cluster = var.cluster
  purpose = "kubeconfig"
}

ephemeral "capi_cluster_secret" "talos" {
  cluster = var.cluster
  purpose = "talos"
}

ephemeral "capi_cluster_secret" "talosconfig" {
  cluster = var.cluster
  purpose = "talosconfig"
}

locals {
  # The Talos secrets bundle (CABPT's secrets.Bundle, YAML): certificates and
  # keys base64-encoded PEM, as the Talos provider's machine_secrets has them.
  bundle = yamldecode(ephemeral.capi_cluster_secret.talos.data["bundle"])
}

output "kubernetes" {
  description = "Provider configuration for the cluster: host, cluster_ca_certificate, client_certificate and client_key as PEM (no base64decode), and token when the kubeconfig carries one."
  ephemeral   = true
  value = {
    host                   = ephemeral.capi_kubeconfig.this.host
    cluster_ca_certificate = ephemeral.capi_kubeconfig.this.cluster_ca_certificate
    client_certificate     = ephemeral.capi_kubeconfig.this.client_certificate
    client_key             = ephemeral.capi_kubeconfig.this.client_key
    token                  = ephemeral.capi_kubeconfig.this.token
  }
}

output "kubeconfig" {
  description = "The <cluster>-kubeconfig Secret's kubeconfig, verbatim (core's kube_config)."
  ephemeral   = true
  value       = ephemeral.capi_cluster_secret.kubeconfig.data["value"]
}

output "talos_config" {
  description = "The <cluster>-talosconfig Secret's talosconfig (core's talos_config)."
  ephemeral   = true
  value       = ephemeral.capi_cluster_secret.talosconfig.data["talosconfig"]
}

output "machine_secrets" {
  description = "The <cluster>-talos bundle in the Talos provider's machine_secrets shape (core's machine_secrets)."
  ephemeral   = true
  value = {
    cluster = {
      id     = local.bundle.cluster.id
      secret = local.bundle.cluster.secret
    }
    secrets = {
      bootstrap_token             = local.bundle.secrets.bootstraptoken
      secretbox_encryption_secret = local.bundle.secrets.secretboxencryptionsecret
      aescbc_encryption_secret    = try(local.bundle.secrets.aescbcencryptionsecret, null)
    }
    trustdinfo = {
      token = local.bundle.trustdinfo.token
    }
    certs = {
      etcd               = { cert = local.bundle.certs.etcd.crt, key = local.bundle.certs.etcd.key }
      k8s                = { cert = local.bundle.certs.k8s.crt, key = local.bundle.certs.k8s.key }
      k8s_aggregator     = { cert = local.bundle.certs.k8saggregator.crt, key = local.bundle.certs.k8saggregator.key }
      k8s_serviceaccount = { key = local.bundle.certs.k8sserviceaccount.key }
      os                 = { cert = local.bundle.certs.os.crt, key = local.bundle.certs.os.key }
    }
  }
}
