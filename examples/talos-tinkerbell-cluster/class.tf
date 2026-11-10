# The ClusterClass capi_cluster generates (cluster.tf), as cluster-bootstrap's
# modules/cluster defines it: one template per kind, the per-cluster values
# (Talos version, schematic, strategic patches, IP pool) carried as class
# variables and patched into the templates, so a value change goes in place
# through CABPT/CACPPT instead of renaming a template. capi_cluster renders the
# templates named <cluster>[-<role>]-<8 hex of the spec>, or keeps the names an
# import recorded; a spec change is a new template and rolls the machines that
# use it, and the replaced one is deleted once nothing references it.

locals {
  # Every machine template draws its address from the pool (ipam.tf); the
  # ipPool variable patches the name in.
  address_from_pool = {
    apiGroup = "unifi.ipam.cluster.x-k8s.io"
    kind     = "IPPool"
    name     = local.ip_pool_name
  }

  # MachineHealthChecks, one for the control plane and one per worker class,
  # created and owned by the topology controller. Remediation is a re-image:
  # thirty minutes covers a slow install (4-15 minutes from Machine to Node)
  # and CAPT's 20-minute power cycle of a NotReady node before it.
  health_check_checks = {
    nodeStartupTimeoutSeconds = 1800
    unhealthyNodeConditions = [
      { type = "Ready", status = "Unknown", timeoutSeconds = 1800 },
      { type = "Ready", status = "False", timeoutSeconds = 1800 },
    ]
  }

  # The control planes are checked but never remediated automatically: with
  # unhealthyLessThanOrEqualTo = 0 any unhealthy machine short-circuits
  # remediation (RemediationAllowed False) while HealthCheckSucceeded still
  # reports it. A remediation re-images the board and the control planes hold
  # local-path volumes, so a failed one waits for a human; etcd keeps quorum
  # with one of three down. talos runs the same check.
  control_plane_health_check = {
    checks      = local.health_check_checks
    remediation = { triggerIf = { unhealthyLessThanOrEqualTo = 0 } }
  }

  # Every worker class is a single machine or a few: one re-image at a time.
  worker_health_check = {
    checks = local.health_check_checks
    remediation = {
      triggerIf   = { unhealthyLessThanOrEqualTo = 1 }
      maxInFlight = 1
    }
  }

  # Bounded drain and volume detach for every Machine deletion: a node whose
  # kubelet still answers otherwise drains forever, and a control plane never
  # reaches CACPPT's etcd pre-terminate hook.
  machine_deletion = {
    nodeDrainTimeoutSeconds        = 600
    nodeVolumeDetachTimeoutSeconds = 300
  }

  # TalosControlPlaneTemplate. A single-VIP control plane cannot surge;
  # rollingUpdate stays set under OnDelete, since CACPPT rejects a nil one.
  # remediation is CACPPT's defaults, written out.
  control_plane_spec = {
    controlPlaneConfig = { controlplane = { generateType = "controlplane" } }
    rolloutStrategy    = { type = var.rollout_strategy, rollingUpdate = { maxSurge = 0 } }
    remediation = {
      maxRetry                = 3
      retryPeriodSeconds      = 300
      minHealthyPeriodSeconds = 3600
    }
  }

  # TinkerbellMachineTemplate of the control-plane machines.
  control_plane_machine_spec = {
    tasks            = local.install_tasks
    bootOptions      = { bootMode = "netboot" }
    hardwareAffinity = { required = [{ labelSelector = { matchLabels = { "tinkerbell.org/role" = "controlplane" } } }] }
    addressFromPool  = local.address_from_pool
  }

  # One worker class per group: boards of the group's variant (plus
  # auto-discovered boards without a role when allow_discovered is set). The
  # TalosConfigTemplate is the same for every class; the group's schematic and
  # patches reach it through the imageFactory and workerStrategicPatches
  # variable overrides of its capi_machine_deployment.
  worker_classes = {
    for name, d in local.worker_deployments : name => {
      machine_spec = {
        tasks       = local.install_tasks
        bootOptions = { bootMode = "netboot" }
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
      bootstrap_spec = { generateType = "worker" }
      deletion       = local.machine_deletion
      health_check   = local.worker_health_check
    }
  }

  # spec.topology.variables. The control planes get their machine
  # configuration (talos.tf) and alone carry the BGP documents (bgp.tf): they
  # answer for the API VIP and Cilium peers from them.
  topology_variables = {
    talosVersion           = local.talos_version
    imageFactory           = local.image_factory_specs.controlplane
    strategicPatches       = concat(local.control_plane_patches, local.bgp_patches)
    workerStrategicPatches = []
    ipPool                 = local.ip_pool_name
  }
}

# The class variables and one patch per variable: each definition selects the
# control-plane template or every worker class and adds the value at the path
# CABPT, CACPPT or CAPT reads.
locals {
  worker_class_names = keys(local.worker_deployments)

  control_plane_selector = {
    apiVersion     = "controlplane.cluster.x-k8s.io/v1beta1"
    kind           = "TalosControlPlaneTemplate"
    matchResources = { controlPlane = true }
  }
  control_plane_machine_selector = {
    apiVersion     = "infrastructure.cluster.x-k8s.io/v1beta2"
    kind           = "TinkerbellMachineTemplate"
    matchResources = { controlPlane = true }
  }
  worker_config_selector = {
    apiVersion     = "bootstrap.cluster.x-k8s.io/v1beta1"
    kind           = "TalosConfigTemplate"
    matchResources = { machineDeploymentClass = { names = local.worker_class_names } }
  }
  worker_machine_selector = {
    apiVersion     = "infrastructure.cluster.x-k8s.io/v1beta2"
    kind           = "TinkerbellMachineTemplate"
    matchResources = { machineDeploymentClass = { names = local.worker_class_names } }
  }

  class_variables = [
    {
      name     = "talosVersion"
      required = true
      schema   = { openAPIV3Schema = { type = "string", pattern = "^v[0-9]+\\.[0-9]+(\\.[0-9]+)?$" } }
    },
    {
      name     = "imageFactory"
      required = true
      schema = { openAPIV3Schema = {
        type = "object"
        properties = {
          extensions      = { type = "array", items = { type = "string" } }
          extraKernelArgs = { type = "array", items = { type = "string" } }
          overlay = {
            type       = "object"
            properties = { name = { type = "string" }, image = { type = "string" } }
            required   = ["name", "image"]
          }
          bootloader = { type = "string", enum = ["auto", "dual-boot", "grub", "sd-boot"] }
        }
      } }
    },
    {
      name     = "strategicPatches"
      required = true
      schema   = { openAPIV3Schema = { type = "array", items = { type = "string" } } }
    },
    {
      name     = "workerStrategicPatches"
      required = true
      schema   = { openAPIV3Schema = { type = "array", items = { type = "string" } } }
    },
    {
      name     = "ipPool"
      required = true
      schema   = { openAPIV3Schema = { type = "string", minLength = 1 } }
    },
  ]

  # Worker definitions only exist when there is at least one class: the
  # ClusterClass webhook rejects an empty machineDeploymentClass.names list.
  class_patches = [
    {
      name = "talosVersion"
      definitions = concat(
        [{ selector = local.control_plane_selector, jsonPatches = [{ op = "add", path = "/spec/template/spec/controlPlaneConfig/controlplane/talosVersion", valueFrom = { variable = "talosVersion" } }] }],
        length(local.worker_class_names) > 0 ? [{ selector = local.worker_config_selector, jsonPatches = [{ op = "add", path = "/spec/template/spec/talosVersion", valueFrom = { variable = "talosVersion" } }] }] : [],
      )
    },
    {
      name = "imageFactory"
      definitions = concat(
        [{ selector = local.control_plane_selector, jsonPatches = [{ op = "add", path = "/spec/template/spec/controlPlaneConfig/controlplane/imageFactory", valueFrom = { variable = "imageFactory" } }] }],
        length(local.worker_class_names) > 0 ? [{ selector = local.worker_config_selector, jsonPatches = [{ op = "add", path = "/spec/template/spec/imageFactory", valueFrom = { variable = "imageFactory" } }] }] : [],
      )
    },
    {
      name        = "strategicPatches"
      definitions = [{ selector = local.control_plane_selector, jsonPatches = [{ op = "add", path = "/spec/template/spec/controlPlaneConfig/controlplane/strategicPatches", valueFrom = { variable = "strategicPatches" } }] }]
    },
    {
      name        = "workerStrategicPatches"
      definitions = length(local.worker_class_names) > 0 ? [{ selector = local.worker_config_selector, jsonPatches = [{ op = "add", path = "/spec/template/spec/strategicPatches", valueFrom = { variable = "workerStrategicPatches" } }] }] : []
    },
    {
      name = "ipPool"
      definitions = concat(
        [{ selector = local.control_plane_machine_selector, jsonPatches = [{ op = "add", path = "/spec/template/spec/addressFromPool/name", valueFrom = { variable = "ipPool" } }] }],
        length(local.worker_class_names) > 0 ? [{ selector = local.worker_machine_selector, jsonPatches = [{ op = "add", path = "/spec/template/spec/addressFromPool/name", valueFrom = { variable = "ipPool" } }] }] : [],
      )
    },
  ]
}
