# `capi_cluster` as the root: build from the cluster, not onto it

Status: design, 2026-11-09, branch `revert-single`. Code references are to `111bcf9`.
Supersedes the resource layout of `2026-11-04-provider-design.md` §12 (the EKS shape); the
v5 lifecycle work (phases, resume, private-state checkpoint, import) is kept.

## 1. Why

The v5 layout (7514ba7 → 34cd4e3 → 3bca271) split one cluster into a dozen resources and made
the provider block the management connection. It reads like `aws_eks_cluster`, but CAPI is not
AWS: there is no management API until something stands one up, and a self-managed cluster
*becomes* its own management cluster when it pivots. So the management cluster and the
workload cluster have to be one resource, and that resource has to come first.

In the v5 layout everything is built *onto* a management cluster the provider block names:
`capi_provider`, `capi_cluster_class` and the template resources must exist before the
cluster, and for a self-managed cluster the provider block has to name a cluster that
`capi_cluster` itself creates. `capi_cluster_class` and the templates exist only to feed one
cluster; on their own they do nothing.

The new layout builds *from* the cluster. `capi_cluster` is the root: the only `capi_*`
resource that depends on nothing (or only on the `capi_cluster` that manages it). It stands up
(or is given) the management cluster, installs the providers, renders its class, applies the
objects the cluster needs to come up, creates the Cluster and pivots. Everything else takes a
reference to it.

## 2. The layout

```hcl
provider "capi" {}   # names no cluster

resource "capi_cluster" "talos" {
  name               = "talos"
  namespace          = "tinkerbell"
  kubernetes_version = "v1.34.0"
  network            = { control_plane_endpoint = { host = "192.168.1.100" } }

  management = {
    # Either an existing management cluster ...
    kubernetes = { config_path = "/home/me/.kube/config", config_context = "admin@talos" }
    # ... or another capi_cluster:  cluster = capi_cluster.mgmt.ref
    # ... or self_managed = true with a bootstrap (kind or kairos), as today.
    providers = { infrastructure = { tinkerbell = { version = "v0.7.9" } }, ... }  # optional
  }

  infrastructure = { provider = "tinkerbell", spec = { ... } }
  control_plane  = { provider = "talos", replicas = 3, machine_spec = { ... }, spec = { ... } }

  # Present: generate a ClusterClass and a topology Cluster. Absent: direct objects.
  class = {
    variables = [ ... ]    # ClusterClass.spec.variables, as CAPI defines them
    patches   = [ ... ]    # ClusterClass.spec.patches
    workers   = { general = { machine_spec = { ... }, bootstrap_spec = { ... } } }
  }
  variables = { talosVersion = "v1.13", strategicPatches = [ ... ] }  # spec.topology.variables

  # Objects that live on the management cluster and follow it through the pivot.
  manifests = { management = [ yamlencode(local.cilium_proxy), yamlencode(local.ip_pool), ... ] }
  inventory = { machine = [ ... ] }
}

resource "capi_machine_deployment" "general" {
  cluster  = capi_cluster.talos.ref
  name     = "general"
  class    = { name = "general" }
  replicas = 3
}

resource "capi_helm_chart_proxy" "metrics" {
  cluster = capi_cluster.talos.ref
  ...
}
```

| Resource | v6 | Note |
| --- | --- | --- |
| `capi_cluster` | **root** | absorbs providers, the class and its templates; owns `manifests` for life |
| `capi_machine_deployment`, `capi_machine_health_check` | kept, take `cluster` ref | direct-mode MD renders its own templates (§4.2) |
| `capi_helm_chart_proxy`, `capi_cluster_resource_set` | kept, take `cluster` ref | |
| `capi_hardware` | kept, takes `cluster` ref | machines added after the cluster exists |
| `capi_object` | kept, takes `cluster` ref | any CR after the cluster exists |
| ephemeral `capi_kubeconfig`, data `capi_cluster`, actions | kept, take `cluster` ref | |
| data `capi_provider_components` | unchanged | reads a release, no cluster |
| `capi_provider` | **removed** → `capi_cluster.management.providers` | |
| `capi_cluster_class` | **removed** → `capi_cluster.class` | |
| `capi_machine_template`, `capi_control_plane_template`, `capi_bootstrap_template` | **removed** → rendered by `capi_cluster` (class, control plane) and `capi_machine_deployment` (direct mode) | |

## 3. Goals, non-goals, anti-goals

### Goals

1. Only a `capi_cluster` can be a root. Every other resource, data source, action and the
   ephemeral kubeconfig reaches a cluster through a `capi_cluster`'s `ref` (or a hand-written
   equivalent for a cluster outside the configuration). A `capi_cluster` depends on nothing, or
   on the `capi_cluster` that is its management cluster (§4.2 item 2).
2. One apply stands up a self-managed cluster from nothing, including everything its own
   `wait` needs (CNI proxy, Hardware, IP pools): those go in `manifests` / `inventory`.
3. The pivot is invisible to the rest of the configuration: `ref` reaches whichever cluster
   manages the Cluster once `capi_cluster` has finished, and stays stable across updates.
4. `capi_cluster` owns its manifests for the cluster's life: applied before the cluster
   objects, carried through the pivot, updated in place when edited, deleted when removed.
5. The talos example (`examples/talos-tinkerbell-cluster`) and cluster-bootstrap's
   `modules/cluster` can be written in the new layout with the class variables kept.
6. The live talos cluster imports into the new layout: its ClusterClass and templates are
   adopted under their live names, the canonical configuration plans no change, and nothing
   rolls (§4.2 item 10).

### Non-goals

- Self-managed import (part 3 of `2026-11-06-cluster-import-design.md`): still not built.
- The migration plan's prerequisites other than the ones this layout absorbs (§7): `paused`,
  the field-manager handoff (P5), labels on import (P4) and node-group import fidelity (P3) stay
  separate branches.
- Manifests applied *into the workload cluster* when it is not the management cluster: that is
  what `capi_helm_chart_proxy` and `capi_cluster_resource_set` are for.
- Anything run against live hardware.

### Anti-goals

These would make this a failure even if it works.

- Any resource or provider-block setting that must exist *before* `capi_cluster`.
- A migration, rename or upgrade that changes a template name on an existing cluster and so
  rolls its machines (the 2026-11-05 incident).
- `capi_cluster` touching providers it was not given. talos runs Cluster API **Operator**
  providers and has no clusterctl inventory; with no `management.providers` the resource must
  not init, upgrade, read the inventory through a call that creates its CRD, or delete anything.
- A credential that expires stored in another resource's state, so that resource fails on a
  later plan (see §4.1).

## 4. Decisions

### 4.1 Decided in conversation

- `capi_cluster` is the root; resources build from it.
- `capi_cluster_class`, `capi_provider` and the three template resources fold back into
  `capi_cluster`.
- `capi_helm_chart_proxy`, `capi_cluster_resource_set`, `capi_machine_deployment`,
  `capi_machine_health_check`, `capi_hardware`, `capi_object`, the ephemeral kubeconfig, the
  data sources and the actions stay, and take `capi_cluster`'s reference.
- The provider block stops naming a cluster. An existing management cluster is given to
  `capi_cluster` itself (as v4's `management.kubeconfig` did).
- `capi_cluster` deploys manifests that follow the pivot (Tinkerbell Hardware, rufio Machines,
  BMC Secrets, IP pools, HelmChartProxies, ClusterResourceSets, any CR), and owns them for the
  cluster's life: edits update, removals delete, on whichever cluster manages it at the time.
- `inventory` stays as the typed shorthand for Hardware and renders into the same mechanism;
  `capi_hardware` stays for machines added later (BMC power-off, refusing to delete claimed
  Hardware).
- Importing the live talos cluster, class and templates included, is part of this build.
- A `capi_cluster` can take its management cluster from another `capi_cluster` in the same
  configuration (`management = { cluster = capi_cluster.mgmt.ref }`).
- Kept from v5: `infrastructure` / `control_plane` generating their objects (including the
  hash-named control-plane machine template from `machine_spec`), phases and
  `on_failure = resume`, the private-state checkpoint, import, `wait.conditions`, `timeouts`,
  `provider_secrets`, status.

### 4.2 Calls made in this document (check these)

1. **`ref`.** `capi_cluster` exports a computed `ref = { name, namespace, connection }`, with
   `connection` sensitive. Every dependent resource takes it as `cluster`. `connection` carries
   *stable* inputs, never a derived kubeconfig:
   - external management: the `management.kubeconfig` content or `management.kubernetes`
     settings as configured;
   - self-managed after the pivot: `endpoint` + the root secrets (`provider_secrets`); each
     consumer derives a short-lived kubeconfig per operation, as `derivedKubeconfig` does today.

   The same object can be written by hand (`{ name, namespace, connection = { kubernetes =
   {...} } }`) for a cluster outside the configuration. `ref` keeps its prior value across
   updates (`UseStateForUnknown`-style) so dependents do not plan against unknowns on every
   cluster change; on a create in the same apply it is unknown, and dependents must plan
   without contacting the cluster.
2. **`management` connection fields.** The provider block's `kubeconfig` (content) and
   `kubernetes` block (config path/context or host and credentials) move to
   `capi_cluster.management`, joined by `management.cluster`, which takes another
   `capi_cluster`'s `ref` (decided in conversation); at most one of the three, and none with
   `self_managed`. The provider block keeps no attributes. With `management.cluster`, the
   management cluster's providers are still that cluster's own, and item 8's external rules
   apply to anything this cluster lists.
3. **`class`.** One optional object; present means topology mode with a generated ClusterClass
   named `<name>` (overridable by `class.name`, for adopting a live class). The class's
   templates come from the same inputs as direct mode: `infrastructure.spec` → the
   infrastructure ClusterTemplate, `control_plane.spec` → the ControlPlaneTemplate,
   `control_plane.machine_spec` → its machine template; `class.workers` → one worker class per
   key. `class.variables` / `class.patches` pass through as CAPI defines them. Topology values
   are a top-level `variables` map (name → value), valid only with `class` (the migration
   plan's P2). Switching class ↔ direct replaces, as today.
4. **`class.workers` is one dynamic attribute** (an object keyed by worker class), not a map
   nested attribute: the framework refuses a dynamic `machine_spec` inside a collection at
   provider start (CLAUDE.md §1).
5. **Templates** rendered by `capi_cluster` and by direct-mode `capi_machine_deployment` keep
   the template resources' scheme: `<name>-<8 hex sha256(spec)>` over the same (wrapped) spec
   input as today, so upgraded state keeps its names; a spec change creates a new revision and
   rolls through the referrer, unreferenced old revisions are collected. The name in use is
   recorded in state and reused until the spec changes, never recomputed from scratch, so
   import can adopt live names that do not follow the scheme (item 10).
6. **Worker providers.** Worker templates use `infrastructure.provider`'s MachineTemplate kind
   and the bootstrap provider in `class.bootstrap.provider`, which defaults to
   `control_plane.provider` (talos/talos, kubeadm/kubeadm); a missing ConfigTemplate kind is an
   apply-time error naming the attribute. Direct-mode `capi_machine_deployment` mirrors
   `capi_cluster`'s shape: `infrastructure = { provider, spec }` and
   `bootstrap = { provider, spec }`, both required, rendered into its own templates; topology
   mode names a `class.workers` key instead.
7. **`manifests.management`** stays a list of YAML strings (multi-document allowed), so
   `yamlencode`, `file` and `templatefile` all work. Object identity is
   apiVersion/kind/namespace/name parsed from them; removal is detected against prior state.
8. **Providers.** `management.providers` is valid for external management clusters too (v4
   behaviour); absent or empty means hands off (anti-goal above). Providers already installed
   at create are adopted. On an **external** management cluster, which other clusters may share,
   `capi_cluster` never runs `clusterctl delete`: removing an entry only stops managing it (with
   a warning), and destroy leaves every provider installed unless `management.uninstall = true`
   (v4), which still skips adopted ones. On a **self-managed** cluster the providers are its
   own: removing an entry deletes it, as v5 does. Several clusters listing providers on one
   management cluster is allowed; versions converge to the last apply, and the docs say so.
9. **Schema version 6.** Upgraders reach v6 from every version as raw-JSON rewrites. Where v6
   cannot represent old state without guessing (a v5 `class` that refers to an external
   ClusterClass, say), the upgrader refuses with a message that names import as the way
   forward, never a rewrite that plans a replace or a roll. No v5 state is known to be applied
   on real infrastructure (talos was only planned with an import block).
10. **Import adopts the live class.** Import (decided in conversation to be part of this build)
    extends `ReadLiveCluster` / `Inputs` from the Cluster to its ClusterClass and every template
    the class references:
    - `class.name` from the topology's class ref when it differs from `<name>`;
    - `class.variables`, `class.patches` from the ClusterClass; `variables` from
      `spec.topology.variables`;
    - `infrastructure.spec`, `control_plane.spec`, `control_plane.machine_spec` and each
      `class.workers.<k>.{machine_spec, bootstrap_spec}` from the templates' specs, and the
      provider names from their kinds (`KindCatalog`); `class.bootstrap.provider` only when it
      differs from the default;
    - every template's live name into state (item 5), whether or not it follows the scheme.

    The canonical configuration (those values) then plans no change. A live class the schema
    cannot express (a worker class on another infrastructure provider, two bootstrap providers,
    templates in another namespace) fails the import and names what it found; the first update
    still runs `CheckAdoption`. `2026-11-06-live-import-analysis.md` records talos's actual
    names (its cluster template has no hash suffix; the others hash the inner spec).

### 4.3 Left to the builder

- Import: import gets no configuration, so the ID (or identity) must carry the management
  connection for `capi_cluster` and every dependent resource. v4 used a kubeconfig prefix; pick
  a format and use it everywhere.
- How manifests cross the pivot: re-apply after `clusterctl move` (today's behaviour), move
  labels, or both; and what happens to status-bearing objects (Hardware, rufio Machine).
- Ordering of manifest pruning relative to cluster deletion, and on a reverse pivot.
- Restoring the ClusterClass generator: `internal/capi/generate_clusterclass.go` and its golden
  file were deleted in 34cd4e3 and are the starting point.
- Code layout, test split, and the order of the work.

## 5. Constraints

- **Framework:** no dynamic attribute inside a collection nested attribute; `.test`
  (`go install ./... && terraform validate`) after every schema change. No configuration at
  import. Resources cannot read each other's state, only what is passed as attributes.
- **Plan-time unknowns:** a dependent of a `capi_cluster` being created plans with an unknown
  `ref`; kinds and API versions are then resolved at apply (`KindCatalog`).
- **Destroy order** follows the references: dependents go first, then `capi_cluster` deletes the
  cluster, then its manifests and inventory (CAPT releases Hardware before it is deleted).
- **Anything the cluster's own `wait` needs must be in `manifests`.** A `capi_helm_chart_proxy`
  for the CNI, built from the cluster, would wait on a cluster that waits on it.
- **Live talos:** CAPI Operator providers, its own Cluster object, objects owned by SSA field
  manager `terraform`, paused since 2026-11-05.
- Conventions in `.claude/CLAUDE.md` §5 (layout, timeouts, identity, validators, golines,
  docs through `make generate`, CHANGELOG ⚠️ Breaking Changes).

## 6. Ripple

- `examples/`: every resource example, `examples/talos-tinkerbell-cluster` (its `class.tf`
  becomes `capi_cluster.class`; `ipam.tf`'s `capi_object`s and the Cilium proxy become
  `manifests`; `capi_hardware` stays for nodes outside the seed), `.test`.
- `.claude/CLAUDE.md` §2–§4 describe v5 and must be rewritten; `README.md`, `templates/`.
- Tests of the removed resources go; the generator's golden manifests gain the class again.

## 7. Effect on the cluster-bootstrap migration plan

`/home/appkins/src/tfc/cluster-bootstrap-capi-migration/docs/superpowers/plans/2026-11-08-capi-provider-migration.md`
assumes the v5 layout. After this lands it needs revising:

- P1 (template revision adoption, keep live names) is absorbed: `capi_cluster` import adopts
  the live class and its templates (§4.2 item 10).
- P2 (`variables`) is absorbed by §4.2 item 3; `paused` is not.
- P6 (`capi_provider` read without writing the CRD) is replaced by the hands-off anti-goal.
- P3–P5 are unaffected in intent.
