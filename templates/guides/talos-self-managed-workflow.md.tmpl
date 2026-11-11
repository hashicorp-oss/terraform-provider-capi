---
page_title: "Self-Managed Cluster Workflow"
subcategory: "Guides"
description: |-
  How a capi_cluster with management.self_managed = true stands itself up: the disposable bootstrap cluster, the phases, the handover and pivot, resuming a create that stopped, and what a destroy does.
---

# Self-Managed Cluster Workflow

A self-managed cluster hosts its own Cluster API management plane. Nothing
can create it before it exists, so `capi_cluster` stands up a disposable
bootstrap cluster, builds the cluster from it, moves management into the
cluster and deletes the bootstrap. One apply does all of it; a create that
stops partway resumes from where it stopped.

```hcl
resource "capi_cluster" "prod" {
  name               = "prod"
  namespace          = "tinkerbell"
  kubernetes_version = "v1.37.0"

  management = {
    self_managed = true
    providers = {
      core           = { cluster-api = { version = "v1.14.3" } }
      infrastructure = { tinkerbell = { version = "v0.7.9" } }
      bootstrap      = { talos = { version = "v0.10.4" } }
      control_plane  = { talos = { version = "v0.11.1" } }
    }
    bootstrap = {
      type    = "coreos"          # or "kind" (default) on the machine running Terraform
      machine = "nuc"             # the inventory.machine entry a live node boots on
      coreos  = { iso = { url = "...", sha256 = "..." }, serve = { listen = ":8080", url = "http://10.0.0.5:8080" } }
    }
  }

  infrastructure = { provider = "tinkerbell", spec = {} }
  control_plane  = { provider = "talos", replicas = 3, machine_spec = {}, spec = {} }
  class          = { workers = { general = { machine_spec = {}, bootstrap_spec = {} } } }
  inventory      = { machine = [ /* the hardware, including "nuc" */ ] }
}
```

## The bootstrap cluster

`management.bootstrap.type` picks it:

| Type | What runs | When |
| --- | --- | --- |
| `kind` (default) | A kind cluster on the machine running Terraform, named `<name>-bootstrap` (`<namespace>-<name>-bootstrap` outside the default namespace). `kind.node_image` names the node image (an air-gapped registry). | Any infrastructure the machine running Terraform can reach. |
| `coreos` | One `inventory.machine` entry booted from the stock Fedora CoreOS live ISO, customized by the provider to run k3s from RAM; nothing touches its disk, and after the pivot it is powered off and provisioned as a cluster member. | Bare metal with a BMC (Redfish, Intel AMT), where the provisioning stack must run on the hardware's own network. |
| `kairos` | A user-built Kairos live ISO, reached over SSH. | Kept for existing configurations. |

A kind bootstrap exists only on the machine that created it: a resume or a
destroy that needs it stops at plan time when run elsewhere.

## Phases

`status.phase` names where the create is:

| Phase | Reached when |
| --- | --- |
| `bootstrapping` | The bootstrap cluster is being stood up. |
| `initialized` | The providers (`management.providers`) and the bootstrap's own addons are installed on it. |
| `control_plane_initialized` | The cluster objects are applied and the first control-plane machine answers. |
| `paused` / `handed_over` | The handover: the Cluster is paused, in-flight provisioning finishes, the bootstrap's provisioning stack is taken down and the cluster's own is up, so one DHCP responder exists at any time. |
| `moved` | `clusterctl move` carried every object into the cluster. From here a failure is always kept for the resume: starting over would provision the machines again. |
| `pivoted` | The bootstrap is deleted and the cluster's root credential is captured into `provider_secrets`. |
| `ready` | The `wait.conditions` hold; `ref` is set and dependents can build from it. |

Every step is check-before-act: a resumed apply reuses an existing bootstrap
(by the name its checkpoint recorded), converges the providers, server-side
applies the objects, and skips the steps the checkpoint records as done.

## When a create stops

`management.bootstrap.on_failure` decides:

- `resume` (default): the resource is saved with the phase reached and the
  error in `status`, nothing is torn down, and the next apply continues
  from there with the values then configured (a longer `boot.timeout`, a
  fixed `coreos.serve.url`). The plan says what it resumes.
- `fail`: nothing is saved; the Cluster is deleted from the bootstrap (so
  Cluster API powers off what it provisioned) and the bootstrap is removed.
  The next apply creates from scratch. For CI.

Once management has moved (`moved` and later), a failure is kept for the
resume whatever `on_failure` says.

`last_operation` records what the apply did: the phases reached, every
wait and what it waited for, the boot attempts and ISO uploads, the
providers installed, and the failure that stopped it. With
`TF_LOG_PROVIDER=INFO` the same progress is in Terraform's log as it
happens (`TF_LOG_PROVIDER_CAPI_ENGINE=DEBUG` for the engine's detail alone).

## After the pivot

The cluster manages itself. `ref` carries its connection, derived from the
root credential in `provider_secrets` (the `<name>-talos` bundle or the
`<name>-ca` key pair); dependents take `cluster = capi_cluster.prod.ref`.
A refresh reads `status`, and `kubernetes_version`, `control_plane.replicas`,
`network` and `variables`, back from the cluster, so an edit out of band
plans the revert. An update that changes only `management.bootstrap` or
`timeouts` records the values and applies nothing.

A cluster whose provider creates neither root Secret is reached through the
kubeconfig the move captured; a refresh keeps it current and warns within
thirty days of its certificate's expiry.

## Destroy

A destroy of a self-managed cluster is the reverse pivot: a fresh kind
bootstrap cluster (named like the first) takes management back, the
Cluster is deleted from it so the machines are released, and the bootstrap
is removed. An interrupted destroy records where the objects went and the
next destroy continues there; a bootstrap that cannot be removed after the
cluster is gone is a warning naming it, not a failed destroy.

`deletion_protection = true` refuses every destroy and replacement at plan
time; left unset, a cluster that manages itself through the connection it
describes is refused as well, since destroying its Cluster object would
destroy every Machine with it.
