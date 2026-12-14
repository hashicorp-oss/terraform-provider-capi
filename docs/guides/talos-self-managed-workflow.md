---
page_title: "Self-Managed Cluster Workflow"
subcategory: "Guides"
description: |-
  How a capi_cluster with no management (a cluster that manages itself) stands itself up: the disposable bootstrap cluster, the phases, the handover and pivot, resuming a create that stopped, and what a destroy does.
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
  kubernetes_version = "v1.34.0"

  # No management block: the cluster manages itself.
  stack = {
    tinkerbell_talos = {
      talos      = { version = "v1.11.5" }
      tinkerbell = { address = "10.0.0.111", actions = { repository = "ghcr.io/sidero-community/actions", tag = "..." } }
    }
  }
  network       = { endpoint = { host = "10.0.0.100" } }
  addresses     = { range = { start = "10.0.0.120", end = "10.0.0.129" } }
  cni           = { cilium = { version = "1.18.4" } }
  control_plane = { machines = { cp-1 = { mac = "...", bmc = { host = "10.0.1.11" } } } }

  bootstrap = {
    on_failure = "resume"
    coreos = {
      machine = { name = "nuc", mac = "...", bmc = { host = "10.0.1.50" } } # the live node
      address = "10.0.0.50"
      iso     = { url = "...", sha256 = "..." }
      serve   = { listen = ":8080", url = "http://10.0.0.5:8080" }
    }
  }
}
```

## The bootstrap cluster

The stack decides what it is:

| Stack | What runs | When |
| --- | --- | --- |
| `docker_kubeadm` | A kind cluster on the machine running Terraform, named `<name>-bootstrap` (`<namespace>-<name>-bootstrap` outside the default namespace). | CAPD, for tests. |
| `tinkerbell_talos` | The machine `bootstrap.coreos.machine` describes, booted from the stock Fedora CoreOS live ISO, customized by the provider to run k3s from RAM; nothing touches its disk, and after the pivot it is powered off and provisioned as a cluster member. | Bare metal with a BMC (Redfish, Intel AMT), where the provisioning stack must run on the hardware's own network. |

A kind bootstrap exists only on the machine that created it: a resume or a
destroy that needs it stops at plan time when run elsewhere. `bootstrap`
matters only at create: a later change records the value and does nothing.

## Phases

`phase` names where the create is:

| Phase | Reached when |
| --- | --- |
| `bootstrapping` | The bootstrap cluster is being stood up. |
| `initialized` | The providers (`providers`, else the stack's pinned versions) and the bootstrap's own addons are installed on it. |
| `control_plane_initialized` | The cluster objects are applied and the first control-plane machine answers. |
| `paused` / `handed_over` | The handover: the Cluster is paused, in-flight provisioning finishes, the bootstrap's provisioning stack is taken down and the cluster's own is up, so one DHCP responder exists at any time. |
| `moved` | `clusterctl move` carried every object into the cluster. From here a failure is always kept for the resume: starting over would provision the machines again. |
| `pivoted` | The bootstrap is deleted and the cluster's root credential is captured into `provider_secrets`. |
| `ready` | The Cluster is `Available` (`ControlPlaneInitialized` on `docker_kubeadm`), the scoped token exists, and `ref` is set: dependents can build from it. |

Every step is check-before-act: a resumed apply reuses an existing bootstrap
(by the name its checkpoint recorded), converges the providers, server-side
applies the objects, and skips the steps the checkpoint records as done.

## When a create stops

`bootstrap.on_failure` decides:

- `resume` (default): the resource is saved with the phase reached
  (`phase`), nothing is torn down, and the next apply continues
  from there with the values then configured (a longer `boot.timeout`, a
  fixed `coreos.serve.url`). The plan says what it resumes.
- `fail`: nothing is saved; the Cluster is deleted from the bootstrap (so
  Cluster API powers off what it provisioned) and the bootstrap is removed.
  The next apply creates from scratch. For CI.

Once management has moved (`moved` and later), a failure is kept for the
resume whatever `on_failure` says.

With `TF_LOG_PROVIDER=INFO` the phases, waits, boot attempts, ISO uploads
and provider installs are in Terraform's log as they happen
(`TF_LOG_PROVIDER_CAPI_ENGINE=DEBUG` for the engine's detail alone).

## After the pivot

The cluster manages itself. The apply creates a ServiceAccount token scoped
to the cluster's objects (`<namespace>/<name>-capi-token`), and `ref`
carries the cluster's endpoint, CA certificate and that token; dependents
take `cluster = capi_cluster.prod.ref`. The root credential (the
`<name>-talos` bundle or the `<name>-ca` key pair) stays in
`provider_secrets`, which only `capi_cluster` reads. A refresh reads
`kubernetes_version`, the control plane's replicas and `network` back from
the cluster, so an edit out of band plans the revert. An update that
changes only `bootstrap` or `timeouts` records the values and applies
nothing.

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
