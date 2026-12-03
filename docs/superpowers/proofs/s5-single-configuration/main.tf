# Proof S5 (docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md
# §11): capi_cluster, the kubeconfig ephemeral and a Helm release in one
# configuration. RESULTS.md records what each Terraform version planned and
# applied against the kind + CAPD proof cluster.

terraform {
  required_version = ">= 1.11"
  required_providers {
    capi = { source = "hashicorp-oss/capi" }
    helm = { source = "hashicorp/helm", version = "3.3.0" }
  }
}

variable "kubeconfig" {
  description = "Kubeconfig of the kind + CAPD management cluster (context kind-capi-proof)."
  type        = string
}

resource "capi_cluster" "proof" {
  name               = "s5"
  kubernetes_version = "v1.37.0"

  # The context pins the proof cluster: a kubeconfig naming another cluster
  # fails instead of applying there.
  management = {
    kubernetes = { config_path = var.kubeconfig, config_context = "kind-capi-proof" }
  }
  infrastructure = { provider = "docker" }
  control_plane = {
    provider     = "kubeadm"
    replicas     = 1
    machine_spec = {}
    # Cluster API v1.14's KubeadmControlPlane needs a non-empty
    # kubeadmConfigSpec; the provider's default is {} (RESULTS.md).
    spec = {
      kubeadmConfigSpec = {
        clusterConfiguration = { apiServer = { certSANs = ["localhost", "127.0.0.1"] } }
      }
    }
  }

  # The API answers once the first control plane is up; with no CNI the
  # cluster never reports Available.
  wait = { conditions = ["ControlPlaneInitialized"] }

  # Bounds a destroy that hangs (the foreground delete, RESULTS.md).
  timeouts = { delete = "15m" }
}

ephemeral "capi_kubeconfig" "proof" {
  cluster = capi_cluster.proof.ref
}

provider "helm" {
  kubernetes = {
    host                   = ephemeral.capi_kubeconfig.proof.host
    cluster_ca_certificate = ephemeral.capi_kubeconfig.proof.cluster_ca_certificate
    client_certificate     = ephemeral.capi_kubeconfig.proof.client_certificate
    client_key             = ephemeral.capi_kubeconfig.proof.client_key
  }
}

resource "helm_release" "proof" {
  name      = "proof"
  chart     = "${path.module}/chart"
  namespace = "default"
  wait      = false
}
