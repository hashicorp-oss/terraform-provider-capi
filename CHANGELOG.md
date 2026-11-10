# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased]

### ✨ Features

- **`capi_cluster` is the root; everything builds from it.** It names its management cluster (`management.kubeconfig`, `management.kubernetes`, or `management.cluster = <another capi_cluster>.ref`) or stands one up (`self_managed`), and exports `ref`. Every other resource, the data source, the ephemeral kubeconfig and the actions take `cluster = capi_cluster.<name>.ref`: node groups (`capi_machine_deployment`, direct or a topology entry under its own field manager, with autoscaler bounds), `capi_machine_health_check`, addons (`capi_helm_chart_proxy`, `capi_cluster_resource_set`), `capi_hardware` (Tinkerbell Hardware, rufio Machine and BMC Secret) and `capi_object` (any CR).
- **`capi_cluster.class` generates the ClusterClass** and its templates from the cluster's own specs plus `class.workers`, with `class.variables`, `class.patches` and topology `variables`. Templates are hash-named; the names in use are kept in private state, so templates imported under other names keep them until their specs change, and replaced revisions are deleted once nothing references them.
- **`capi_cluster.management.providers` on any management cluster**: init for new entries, upgrade apply for changed ones; providers already installed are adopted; nothing is ever removed from an existing management cluster except, with `management.uninstall`, what this cluster installed. Leave it out to keep hands off providers someone else manages (no clusterctl call at all).
- **`manifests.management` and `inventory` are owned for the cluster's life**: applied before the cluster objects, carried through the pivot, re-applied when edited, deleted when removed, and on an existing management cluster deleted after the cluster on destroy.
- **Import adopts a live ClusterClass**: `capi_cluster` import reads the class and every template it references into `class`, `control_plane` and `infrastructure` under their live names, and refuses a template that would re-render differently (adopting it would roll machines). Import IDs take an optional `@<context>` suffix naming the kubeconfig context.
- **`capi_cluster.class.control_plane { deletion, health_check }`** and per-worker `deletion` and `health_check` render the ClusterClass's machine deletion timeouts and MachineHealthChecks. Import reads them, and refuses a ClusterClass that sets a field `class` cannot express instead of dropping it.
- **The first apply after an import takes fields over from the field managers that applied the objects before**, so a field or list item dropped from the configuration is removed instead of staying with the old tool. Only server-side-apply managers lose fields, and only the ones this provider sets (a list item it owns goes whole); controllers' plain updates, the status subresource and fields this provider does not set are left alone. It warns once with what it took. `capi_cluster` and `capi_machine_deployment` first re-apply the imported state without forcing, so a removal in that same apply takes effect.
- **`capi_object.seed`**: fields written once, at create, under their own field manager (`terraform-provider-capi/seed`) and never compared, re-applied or removed afterwards, for what a controller owns after create (a Tinkerbell Hardware's `networkInterfaces`: DHCP lease, IPAM address and routes, netboot flags). A field set in both `spec` and `seed.spec` is refused; an imported object is never seeded.
- **`capi_object` imports objects no CAPI provider serves** by a group-qualified kind (`Hardware.tinkerbell.org:<namespace>/<name>`), resolved through the API server's preferred version.
- **`capi_cluster.manifests.secrets`**: sensitive documents for the management cluster (BMC credentials, an IPAM provider's API key), handled like `manifests.management` and applied ahead of it, so credentials reach a self-managed cluster's bootstrap cluster, which no other resource can write to before the pivot.
- **`management.bootstrap.kairos.workloads`**: what a Kairos node's cloud-config starts itself (k3s `HelmChart` manifests such as its Tinkerbell and MetalLB) is waited for before the cluster objects and stopped in the handover: Deployments and StatefulSets scaled to zero, DaemonSets given a node selector no node carries, until no pod matches. The node's stack no longer has to be installed by the provider for the pivot to keep a single DHCP responder.
- **`examples/talos-tinkerbell-cluster` pivot mode** (`bootstrap`): the cluster is stood up through a Kairos node booted from virtual media, whose cloud-config runs Tinkerbell on host networking as a k3s HelmChart and gives the node tinkerbell_ip; the node installs the first control plane only, its Tinkerbell is scaled to zero in the handover, and the cluster's own takes over.
- **Direct-mode `capi_machine_deployment` renders its own templates** from `infrastructure = { provider, spec }` and `bootstrap = { provider, spec }`.
- **`ephemeral.capi_cluster_secret`**: one of a cluster's Cluster API secrets (`<cluster>-<purpose>`: `kubeconfig`, `ca`, a Talos cluster's `talos` bundle and `talosconfig`) with its `type` and decoded `data`, read from the cluster's namespace on the management cluster its `ref` connects to and never written to state, to hand root credentials to other modules.
- **`ephemeral.capi_kubeconfig`**: a cluster's kubeconfig from its Secret, or derived from a self-managed cluster's root credential, never written to state.
- **Data sources** `capi_cluster` and `capi_provider_components`.
- **Actions** `capi_pause`, `capi_resume`, `capi_rollout_restart`, `capi_remediate_machine` and `capi_move`.
- **Resumable self-managed creates.** `capi_cluster` records its progress in `status.phase` (`bootstrapping` … `handed_over`, `moved`, `pivoted`, `ready`) and in private state (steps that must not run twice, the bootstrap cluster and the machine a kind bootstrap runs on, a kubeconfig until the root credential is captured). With `management.bootstrap.on_failure = "resume"` the next apply continues where the last stopped; after the move a failure is always kept for the resume. A resume or destroy that needs a kind bootstrap on another machine stops at plan time.
- **Disposable Kairos bootstrap node** for bare metal, with a one-DHCP-responder Tinkerbell handover before the pivot.
- **`timeouts`** (`create`, `update`, `delete`) on every resource, through terraform-plugin-framework-timeouts. Waits get what is left of the operation's timeout.
- **Resource identity** on every resource: import with an `identity` block (Terraform 1.12 and later) as well as by ID.
- **Validators** for CIDR blocks, IP and MAC addresses, Go durations and enumerations, so mistakes surface at plan.
- **`capi_provider` adopts** a provider that was already installed (or is imported): it manages the version, and destroy leaves it installed.

### ⚠️ Breaking Changes

- **`capi_cluster` schema v6: the cluster is the root.**
  - The provider block names no cluster; `kubeconfig` and `kubernetes` moved to `capi_cluster.management` (plus `management.cluster`). State from v5 upgrades with no connection recorded; the next apply records the configured one.
  - `class` is the generated ClusterClass, no longer a reference: a v5 `class = { name, namespace }` state refuses to upgrade and names the way forward (`terraform state rm` and import).
  - `management.providers` applies to existing management clusters too; a structural provider-map change replaces only a self-managed cluster.
- **Removed: `capi_provider`, `capi_cluster_class`, `capi_machine_template`, `capi_control_plane_template`, `capi_bootstrap_template`.** Providers are `capi_cluster.management.providers`; the class and its templates are `capi_cluster.class`; direct-mode node groups render their own templates.
- **`cluster` is a reference everywhere** (`capi_cluster.<name>.ref`) on `capi_machine_deployment`, `capi_machine_health_check`, `capi_helm_chart_proxy`, `capi_cluster_resource_set`, `capi_hardware`, `capi_object`, `ephemeral.capi_kubeconfig`, `data.capi_cluster` and the actions. `capi_machine_deployment` and `capi_machine_health_check` take their `namespace` from it; `cluster_selector` now overrides the reference's cluster rather than excluding it; `ephemeral.capi_kubeconfig` loses `namespace`, `secrets` and `endpoint`; `capi_move` loses `from_kubeconfig`. Older states upgrade the bare cluster name into a reference without a connection.
- **`capi_machine_deployment` schema v2**: `template = { infrastructure, bootstrap }` refs → `infrastructure = { provider, spec }` and `bootstrap = { provider, spec }`; a v1 state with template refs refuses to upgrade and names import.
- **`capi_cluster` schema v5.** The resource keeps what `aws_eks_cluster` would: `infrastructure { provider, spec }`, `control_plane { provider, replicas, infrastructure | machine_spec, spec }` or `class { name, namespace }`, `management { self_managed, providers, bootstrap }`. Node groups, templates and classes moved to their own resources. State upgrades from every earlier version run automatically; configuration needs to change. The mapping:
  - The six top-level provider maps → `management.providers.{core, infrastructure, bootstrap, control_plane, ipam, addon}` (self-managed clusters only; elsewhere use `capi_provider`).
  - `management.{kubeconfig, skip_init, uninstall, namespace}` → the provider block; `namespace` is a top-level attribute.
  - `topology` → `control_plane.replicas` and `capi_machine_deployment`; `cluster_class` → `capi_cluster_class` and `class`.
  - `output.kubeconfig_path` and `status.kubeconfig` → `ephemeral.capi_kubeconfig`.
  - `wait = { enabled, timeout }` → `wait = { conditions }` and `timeouts = { create, update, delete }` (`2h`, `60m`, `2h` by default). A configured `wait.timeout` moves to `timeouts`.
  - The Talos bootstrapper and the in-place bootstrap are removed; `management.bootstrap.type` is `kind` or `kairos`.
- **`wait.timeout` is gone from every resource**, replaced by `timeouts`.
- **`capi_machine_deployment`**: the node lifecycle durations moved from `timeouts = { node_drain, node_volume_detach, node_deletion }` to `deletion = { node_drain_timeout, node_volume_detach_timeout, node_deletion_timeout }`, freeing `timeouts` for the operation timeouts.
- **`ephemeral.capi_kubeconfig`**: a derived certificate is valid for `8h` by default (was `1h`).

### 🐛 Bug Fixes

- **`ephemeral.capi_kubeconfig` no longer fails runs longer than about an hour.** It asked Terraform to renew it without implementing renewal; it now asks for none, and the certificate outlasts the run.
- **A resumed self-managed create no longer reinstalls the bootstrap Tinkerbell** after the handover removed it, and **no longer re-applies the cluster to an emptied bootstrap** after `clusterctl move`.
- **A failure after the pivot keeps the captured root credential**, and phase `pivoted` resumes on the cluster itself rather than through a new bootstrap.
- **A refresh after the move reads the cluster itself** instead of dropping the resource because the bootstrap no longer holds it.
- **A destroy whose objects were moved to a lost bootstrap cluster fails** instead of reporting success while machines may still run.
- **Importing a topology `capi_machine_deployment` plans no change**: the import and Read take the entry's variable overrides (`class.variables`), the autoscaler bounds from its annotations, its rollout strategy, and its labels and annotations.
- **`capi_object` import no longer copies the live object into state.** The spec and manifest stay null until the configuration sets them, so an object's secrets (a Hardware's user data) never reach state or the plan.
- **The provider example** uses `kubernetes = { ... }` (a nested attribute), and the Kairos example names the template kinds next to their API versions.
