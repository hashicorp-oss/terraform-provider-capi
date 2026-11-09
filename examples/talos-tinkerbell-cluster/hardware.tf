# One Tinkerbell v1alpha2 Hardware per node, with its BMC connection embedded
# and the credentials in a <node>-auth Secret, as cluster-bootstrap's
# modules/node renders them.
#
# The Hardware is a capi_object: capi_hardware renders the older v1alpha1
# Hardware with a separate rufio Machine. Only the fields set here are
# compared on read: CAPT's owner labels, the agent attributes and the instance
# user data stay the controllers'. The network seed (networkInterfaces, written once at
# create by cluster-bootstrap) is not rendered; a board new to this module
# needs it from whoever enrols it.
#
# spec.arch is left out: Tinkerbell's controller drops it on its next write
# (seen on talos 2026-11-09, gone 25 seconds after an apply set it), so it
# would plan a change on every run. The install Task reads the architecture
# from the tinkerbell.org/talos-arch annotation.
locals {
  # Redfish over gofish with basic auth by default (KVM-class BMCs degrade
  # under bmclib's full provider gauntlet); a node's provider_options override
  # these key by key.
  hardware_bmc = {
    for name, node in local.nodes : name => node.bmc == null ? null : merge(
      {
        host        = node.bmc.host
        insecureTLS = node.bmc.insecure_tls
        providerOptions = merge({
          preferredOrder = ["gofish"]
          redfish        = merge({ useBasicAuth = true }, node.bmc.port == null ? {} : { port = node.bmc.port })
        }, try({ for k, v in node.bmc.provider_options : k => v if v != null }, {}))
      },
      node.bmc.port == null ? {} : { port = node.bmc.port },
      node.bmc.auth == null ? {} : { credentialsRef = { name = "${name}-auth", namespace = var.namespace } },
    )
  }

  # Each node's Hardware: labels, annotations and spec, shared by
  # capi_object.hardware and, in pivot mode, the seed control plane's
  # manifest (bootstrap.tf).
  hardware = {
    for name, node in local.nodes : name => {
      labels = {
        "tinkerbell.org/role"    = node.machine_type
        "tinkerbell.org/variant" = local.node_variants[name]
      }

      # The install Task reads the talos-* annotations. The node already
      # running the cluster is marked provisioned, so CAPT adopts it instead
      # of imaging it.
      annotations = merge(
        {
          "cluster.x-k8s.io/cluster-name"  = var.cluster_name
          "tinkerbell.org/talos-schematic" = local.node_operating_systems[name].slug
          "tinkerbell.org/talos-version"   = local.node_operating_systems[name].version
          "tinkerbell.org/talos-arch"      = node.arch
        },
        name == local.bootstrap_node ? { "v1alpha1.tinkerbell.org/provisioned" = "true" } : {},
      )

      spec = merge(
        local.hardware_bmc[name] == null ? {} : {
          bmc = {
            connection = local.hardware_bmc[name]
            bootMode   = node.bmc.boot_mode
          }
        },
        {
          agentID        = node.interfaces[0].mac
          auto           = { enrollmentEnabled = true }
          instance       = { lookupID = node.interfaces[0].mac }
          storageDevices = [for d in node.disks : { name = d.device }]
        },
      )
    }
  }

  # The nodes this file creates Hardware for: every one, less the seed
  # control plane a pivot hands to capi_cluster.this.
  hardware_nodes = { for name, node in local.nodes : name => node if name != local.seed_node }
}

resource "kubernetes_secret_v1" "bmc_auth" {
  for_each = { for name, node in local.hardware_nodes : name => node.bmc.auth if node.bmc != null && node.bmc.auth != null }

  metadata {
    name      = "${each.key}-auth"
    namespace = var.namespace
  }

  data = {
    username = each.value.username
    password = each.value.password
  }
  type = "kubernetes.io/basic-auth"
}

resource "capi_object" "hardware" {
  for_each = local.hardware_nodes

  cluster     = capi_cluster.this.ref
  api_version = "tinkerbell.org/v1alpha2"
  kind        = "Hardware"
  name        = each.key
  namespace   = var.namespace

  labels      = local.hardware[each.key].labels
  annotations = local.hardware[each.key].annotations
  spec        = local.hardware[each.key].spec

  depends_on = [kubernetes_secret_v1.bmc_auth]
}
