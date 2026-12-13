# Adopt the live cluster instead of creating it: capi_cluster and one
# capi_node_pool per worker group. Once they are in state these blocks are
# no-ops. Hardware and BMC Secrets need no blocks of their own: they belong to
# the cluster (control planes) and the pools (workers), and each import reads
# its own.
#
# The IDs end in @<context>: the kubeconfig context the import connects
# through. The file comes from KUBE_CONFIG_PATH (default ~/.kube/config), so
# plan with it pointing at var.management.config_path:
#
#   KUBE_CONFIG_PATH=~/.kube/config terraform plan
#
# The context is only how the import connects. talos holds its own Cluster
# object, so capi_cluster imports it as self-hosted and captures its root
# credential; every later operation, the pools' included, reaches the cluster
# through that and the scoped token in capi_cluster.this.ref.
#
# Import blocks only work in a root module: delete this file (and the tests'
# import_existing) before using the example as a child module. The README's
# "Moving a live cluster to this module" has the module-addressed blocks, and
# the path from state written by the v6 example.

variable "import_existing" {
  description = "Import the live objects (import.tf) instead of creating them. The tests turn it off: a mock provider cannot import."
  type        = bool
  default     = true
  nullable    = false
}

locals {
  # Nothing to import in pivot mode: the pivot creates the cluster.
  import         = var.import_existing && !local.pivot
  import_context = var.management.config_context != null ? "@${var.management.config_context}" : ""
}

# The cluster: namespace/name. The import reads the ClusterClass, its
# variables and patches, the control plane's templates, the install Task and
# the control planes' Hardware into stack, network, addresses and
# control_plane, records each template's live name so nothing is renamed or
# rolled, and fails, naming the object and keys, if re-rendering one from the
# imported values would change it. The BMC passwords are write-only and
# cannot be read back: the first apply sends them (credentials_version).
import {
  for_each = local.import ? toset(["this"]) : toset([])
  to       = capi_cluster.this
  id       = "${var.namespace}/${var.cluster_name}${local.import_context}"
}

# One pool per topology entry: namespace/cluster/entry. Entries are named
# with hyphens; the worker classes keep the underscores. The import reads the
# entry, its worker class and templates (their live names recorded), its
# variable overrides, and the Hardware of the boards the class selects.
import {
  for_each = { for k, v in local.pools : k => v if local.import }
  to       = capi_node_pool.worker[each.key]
  id       = "${var.namespace}/${var.cluster_name}/${replace(each.key, "_", "-")}${local.import_context}"
}
