# Adopt the live objects instead of creating them: the Cluster, its worker
# groups, the Hardware and the Secrets. Once they are in state these blocks
# are no-ops.
#
# The capi IDs end in @<context>: the kubeconfig context the import connects
# through. The file comes from KUBE_CONFIG_PATH (default ~/.kube/config), so
# plan with it pointing at the same file as var.management.config_path:
#
#   KUBE_CONFIG_PATH=~/.kube/config terraform plan
#
# Import blocks only work in a root module: delete this file (and the tests'
# import_existing) before using the example as a child module. The README's
# "Moving a live cluster to this module" has the module-addressed blocks.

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

# The Cluster. The import reads its ClusterClass, the class's variables and
# patches and every template it references into class, control_plane,
# infrastructure and variables, and records each template's live name, so
# nothing is renamed or rolled. It fails, naming the template and keys, if
# re-rendering a template from the imported values would change its spec.
import {
  for_each = local.import ? toset(["this"]) : toset([])
  to       = capi_cluster.this
  id       = "${var.namespace}/${var.cluster_name}${local.import_context}"
}

# One topology worker entry per group: namespace/cluster/entry. Entries are
# named with hyphens; the worker classes keep the underscores.
import {
  for_each = { for k, v in local.worker_deployments : k => v if local.import }
  to       = capi_machine_deployment.worker[each.key]
  id       = "${var.namespace}/${var.cluster_name}/${replace(each.key, "_", "-")}${local.import_context}"
}

# Hardware is named by its group (no CAPI provider serves the kind). The
# import binds the object without copying its spec into state: the user data
# holds the node's Talos secrets.
import {
  for_each = { for k, v in local.hardware_nodes : k => v if local.import }
  to       = capi_object.hardware[each.key]
  id       = "Hardware.tinkerbell.org:${var.namespace}/${each.key}${local.import_context}"
}

# The kubernetes provider's Secrets: namespace/name.
import {
  for_each = { for name, node in local.hardware_nodes : name => node if local.import && node.bmc != null && node.bmc.auth != null }
  to       = kubernetes_secret_v1.bmc_auth[each.key]
  id       = "${var.namespace}/${each.key}-auth"
}

import {
  for_each = local.import ? toset(["unifi-credentials"]) : toset([])
  to       = kubernetes_secret_v1.unifi_credentials[0]
  id       = "${var.namespace}/${each.key}"
}
