# A cluster's Cluster API secrets (<cluster>-<purpose>) for the run, never
# stored: here a Talos cluster's secrets bundle and talosconfig, read from
# its namespace on the management cluster its ref connects to.
ephemeral "capi_cluster_secret" "talos" {
  cluster = capi_cluster.this.ref
  purpose = "talos" # the <cluster>-talos Secret
}

ephemeral "capi_cluster_secret" "talosconfig" {
  cluster = capi_cluster.this.ref
  purpose = "talosconfig"
}

locals {
  # The bundle is YAML: cluster id and secret, certificates, tokens.
  talos_secrets = yamldecode(ephemeral.capi_cluster_secret.talos.data["bundle"])
  talosconfig   = ephemeral.capi_cluster_secret.talosconfig.data["talosconfig"]
}

# Hand them to another module, whose variables are declared ephemeral.
module "talos_ops" {
  source = "./modules/talos-ops"

  cluster_id  = local.talos_secrets.cluster.id
  talosconfig = local.talosconfig
}
