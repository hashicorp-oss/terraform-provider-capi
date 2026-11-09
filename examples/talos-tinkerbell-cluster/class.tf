# The ClusterClass's template specs. capi_cluster renders the class and its
# templates from them, each named <cluster>[-<role>]-<8 hex of the spec>: a
# spec change is a new template and rolls the machines that use it, and the
# replaced one is deleted once nothing references it. Imported templates keep
# their live names until their specs change.
#
# cluster-bootstrap's modules/cluster sets five class variables on the
# Cluster (talosVersion, imageFactory, strategicPatches,
# workerStrategicPatches, ipPool) and patches them into one shared template
# per kind. Here every template is already per class, so the values are
# written into the specs and the class carries no variables or patches; set
# class.variables/patches and variables on capi_cluster to keep the original's.

locals {
  # Every machine template draws its address from the pool (ipam.tf).
  address_from_pool = {
    apiGroup = "unifi.ipam.cluster.x-k8s.io"
    kind     = "IPPool"
    name     = local.ip_pool_name
  }

  # TalosControlPlaneTemplate. The control planes alone carry the BGP
  # documents (bgp.tf): they answer for the API VIP and Cilium peers from them.
  control_plane_spec = {
    controlPlaneConfig = {
      controlplane = {
        generateType     = "controlplane"
        talosVersion     = local.talos_version
        imageFactory     = local.image_factory_specs.controlplane
        strategicPatches = concat(local.strategic_patches, local.bgp_patches)
      }
    }
    # A single-VIP control plane cannot surge.
    rolloutStrategy = { type = "RollingUpdate", rollingUpdate = { maxSurge = 0 } }
  }

  # TinkerbellMachineTemplate of the control-plane machines.
  control_plane_machine_spec = {
    templateInline   = local.install_templates.staged
    bootOptions      = { bootMode = "netboot" }
    hardwareAffinity = { required = [{ labelSelector = { matchLabels = { "tinkerbell.org/role" = "controlplane" } } }] }
    addressFromPool  = local.address_from_pool
  }

  # One worker class per group: boards of the group's variant (plus
  # auto-discovered boards without a role when allow_discovered is set), and
  # a TalosConfigTemplate with the group's own schematic and patches.
  worker_classes = {
    for name, d in local.worker_deployments : name => {
      machine_spec = {
        templateInline = local.install_templates[d.install_workflow]
        bootOptions    = { bootMode = "netboot" }
        hardwareAffinity = {
          required = concat(
            [{ labelSelector = { matchLabels = { "tinkerbell.org/role" = "worker", "tinkerbell.org/variant" = d.variant } } }],
            d.allow_discovered ? [{ labelSelector = { matchExpressions = [
              { key = "tinkerbell.org/auto-discovered", operator = "In", values = ["true"] },
              { key = "tinkerbell.org/role", operator = "DoesNotExist" },
            ] } }] : [],
          )
          preferred = [{
            weight               = 100
            hardwareAffinityTerm = { labelSelector = { matchLabels = { "tinkerbell.org/role" = "worker" } } }
          }]
        }
        addressFromPool = local.address_from_pool
      }
      bootstrap_spec = {
        generateType     = "worker"
        talosVersion     = local.talos_version
        imageFactory     = d.image_factory
        strategicPatches = d.strategic_patches
      }
    }
  }
}
