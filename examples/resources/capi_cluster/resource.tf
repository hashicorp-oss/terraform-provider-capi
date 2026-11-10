# A docker cluster on an existing management cluster, rendering its own
# control-plane machine template. Node groups build from its ref.
resource "capi_cluster" "example" {
  name               = "my-cluster"
  kubernetes_version = "v1.31.0"

  management = {
    kubernetes = { config_path = "~/.kube/config", config_context = "kind-mgmt" }
  }

  infrastructure = { provider = "docker" }

  control_plane = {
    provider     = "kubeadm"
    replicas     = 1
    machine_spec = {}
  }

  timeouts = { create = "30m" }
}

resource "capi_machine_deployment" "md_0" {
  cluster  = capi_cluster.example.ref
  name     = "md-0"
  replicas = 2
  version  = "v1.31.0"

  infrastructure = { provider = "docker", spec = {} }
  bootstrap      = { provider = "kubeadm", spec = {} }
}

# Topology mode: the cluster generates its own ClusterClass from the same
# specs, plus a worker class per class.workers entry, and installs the
# providers it lists on the management cluster (never removing them).
resource "capi_cluster" "classy" {
  name               = "classy"
  kubernetes_version = "v1.31.0"

  management = {
    kubernetes = { config_path = "~/.kube/config", config_context = "kind-mgmt" }
    providers = {
      addon = { helm = {} }
    }
  }

  infrastructure = { provider = "docker" }
  control_plane  = { provider = "kubeadm", replicas = 3, machine_spec = {} }

  class = {
    variables = [{
      name     = "imageRepository"
      required = false
      schema   = { openAPIV3Schema = { type = "string", default = "registry.k8s.io" } }
    }]
    workers = {
      default = { machine_spec = {}, bootstrap_spec = {} }
    }
  }
  variables = { imageRepository = "registry.k8s.io" }

  # Objects the cluster needs on its management cluster before its machines
  # (here the CNI's HelmChartProxy), owned for its life.
  manifests = {
    management = [file("${path.module}/cni-proxy.yaml")]
  }
}

resource "capi_machine_deployment" "classy_default" {
  cluster  = capi_cluster.classy.ref
  name     = "md-0"
  class    = { name = "default" }
  replicas = 2
}

# A workload cluster managed by a self-managed cluster of this configuration
# (capi_cluster.kairos of resource_kairos_bootstrap.tf, below).
resource "capi_cluster" "edge" {
  name               = "edge"
  kubernetes_version = "v1.34.0"

  management = { cluster = capi_cluster.kairos.ref }

  infrastructure = { provider = "tinkerbell" }
  control_plane  = { provider = "talos", replicas = 1, machine_spec = {} }
}
