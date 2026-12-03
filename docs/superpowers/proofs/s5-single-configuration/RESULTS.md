# Proof S5: capi_cluster, the kubeconfig ephemeral and Helm in one configuration

The question (design §11): can one configuration hold `capi_cluster`, the ephemeral
`capi_kubeconfig` and a `helm_release` that installs into the new cluster? What does the first
plan do while the cluster does not exist, and is a second stage needed?

**Setup.** `main.tf` in this directory, applied to the local kind + CAPD proof cluster
(`kind-capi-proof`, Cluster API v1.14.4). `capi` came from a development override of this
branch's build, `hashicorp/helm` was v3.3.0, and the chart (`chart/`) is one ConfigMap.
Each Terraform version ran in its own copy of the directory with its own state. No value
below is sensitive.

## Terraform 1.15.9

| Step | Outcome |
| --- | --- |
| `init` | Installed `hashicorp/helm v3.3.0`; the development override covers `capi`. |
| `plan -out` | `ephemeral.capi_kubeconfig.proof: Configuration unknown, deferring...`, then `Plan: 2 to add`. `helm_release.proof` is a plain create read from the local chart (`chart = "./chart"`, `version = "0.1.0"`); only `id` and `metadata` are `(known after apply)`. |
| `apply` (attempt 1) | Failed in `capi_cluster`: `KubeadmControlPlane ... "s5-control-plane" is invalid: spec.kubeadmConfigSpec: Invalid value: 0: spec.kubeadmConfigSpec in body should have at least 1 properties`. This is a provider bug (proofs report §6). `main.tf` now sets a minimal `control_plane.spec`. |
| `apply` (attempt 2) | `capi_cluster.proof: Creation complete after 2m6s`, `ephemeral.capi_kubeconfig.proof: Opening complete`, `helm_release.proof: Creation complete after 0s`, `Apply complete! Resources: 2 added`. The ConfigMap `proof` exists on the workload cluster. |
| `plan -detailed-exitcode` | Exit 0: `No changes.` The ephemeral opened during the plan, and the refresh reached the workload cluster through it. |
| `destroy` | `helm_release.proof: Destruction complete after 0s`, then `capi_cluster` failed after 871 s: `waiting for cluster s5 to be deleted: ... cluster was not deleted within timeout: default/s5 still exists after 14m59.99910424s`. |
| `destroy` (again) | After the stranded DockerMachine's finalizer was removed by hand: `Destroy complete! Resources: 0 destroyed` (Read had already dropped the vanished cluster). State empty. |

## Terraform 1.11.4

| Step | Outcome |
| --- | --- |
| `init` | Installed `hashicorp/helm v3.3.0`, then failed: `provider registry registry.terraform.io does not have a provider named registry.terraform.io/hashicorp-oss/capi`. Unlike 1.15, 1.11's `init` queries the registry for a provider under a development override. This only affects testing; the 1.15 run's lock file (helm only) was reused. |
| `plan -out` | Same as 1.15: `Configuration unknown, deferring...`, `Plan: 2 to add`, `helm_release` a plain create from the local chart. |
| `apply` | `capi_cluster.proof: Creation complete after 1m15s`, the ephemeral opened, `helm_release.proof: Creation complete after 0s`, `Apply complete! Resources: 2 added`. ConfigMap present. |
| `plan -detailed-exitcode` | Exit 0: `No changes.` |
| `destroy` | `helm_release` first (0 s). `capi_cluster` stranded its DockerMachine as on 1.15. It was released by hand about 30 s in, and the destroy then finished: `capi_cluster.proof: Destruction complete after 45s`, `Destroy complete! Resources: 2 destroyed`. |

## What this shows

- **The first plan works without the cluster.** Both versions defer the ephemeral while
  `capi_cluster.ref` is unknown and plan `helm_release` as a create, configured with unknown
  connection values. Nothing contacts the workload cluster at plan time.
- **One apply finishes the job.** Terraform orders the run: `capi_cluster`, then the
  ephemeral opens, then Helm installs. The next plan is empty on both versions, and destroy
  removes the release before the cluster.
- **A second stage is not needed for `helm_release`** with a local chart. Untested here:
  - a chart from a repository, which Helm also resolves without the cluster;
  - `kubernetes_manifest`, which needs the API server and its CRDs at plan time, so the
    kubernetes provider's guidance to keep it out of the cluster's configuration still
    applies.

  The second stage is for resources like that. Such a configuration reads the cluster
  through `capi_cluster`'s `ref`, from remote state or a data source.
- **Destroy hangs on a provider bug, on both versions.** The foreground delete (proofs
  report §6) strands the control plane's DockerMachine. This is not a single-configuration
  problem: a cluster on its own hangs the same way.
