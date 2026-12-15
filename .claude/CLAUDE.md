# terraform-provider-capi: implementation guide

`capi_cluster` is the root: it names its management cluster (or stands one up
and pivots into it), installs its providers, renders its ClusterClass and
templates, and owns the objects it needs on its management cluster. Every
other resource builds from it through `cluster = capi_cluster.<name>.ref`; the
provider block names no cluster. Current design (v7, typed stacks and
`capi_node_pool`): `docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md`
(proofs: `2026-12-03-cluster-and-node-pools-proofs.md`); build plan:
`docs/superpowers/plans/2026-12-13-cluster-and-node-pools-build.md`. Earlier:
`2026-11-09-cluster-root-design.md` (v6), `2026-11-04-provider-design.md`.

## 0. v7 in one page (read first; §3 describes the v6 engine v7 drives)

- **`capi_cluster` schema 7** (`capi/cluster_v7_schema.go`,
  `clusterResourceModel`) is a typed stack, not a generic class: `stack`
  holds exactly one of `tinkerbell_talos { talos {version, image},
  tinkerbell {address, actions} }` or `docker_kubeadm {}`
  (`validateStack`); plus `network {endpoint, pods, services, nodes}`,
  `addresses {pool | range}`, `cni.cilium`, `control_plane {replicas,
  machines, rollout, health_check, deletion}`, `providers`, `management`
  (absent = self-hosted: bootstrap + pivot; `{ cluster = <ref> }` = managed
  by another cluster; RequiresReplace), `bootstrap.on_failure`, `manifests`,
  `overrides`, `deletion_protection`, `timeouts`; computed `id`,
  `endpoint`, `ca_certificate`, `phase` (a non-terminal phase plans the
  resume), `ref`, `provider_secrets`. Status conditions, description and
  the bootstrap name live in private state.
- **Adapter**: every RPC converts the v7 model to the v6 one
  (`v6FromV7`, `cluster_v7_adapter.go`; no `management` → v6
  `self_managed`, `management.cluster` → v6 `management.cluster`) and runs
  the v6 engine of §3; the stack renders the ClusterClass, templates and
  Cluster (`internal/capi/stack_*.go`: `TinkerbellTalosStack`,
  `DockerKubeadmStack`, `stack_render.go`, `stack_cni.go`,
  `stack_machines.go`); `stackFromModel`/`buildCreateOptionsV7`
  (`cluster_stack.go`). The wait condition follows the stack
  (`stackWaitCondition`: `ControlPlaneInitialized` for `docker_kubeadm`,
  whose CAPD cluster never reports Available without a CNI, else
  `Available`).
- **`ref` = `{name, namespace, endpoint, ca_certificate, token}`** (token
  sensitive). `ObjectClient.EnsureToken` (`internal/capi/token.go`) applies
  ServiceAccount/Role/RoleBinding `<c>-capi`, ClusterRole/Binding
  `capi-crd-read-<ns>-<c>` (CRD reads for the kind catalog) and the token
  Secret `<c>-capi-token` (made by hand, so token cleanup leaves it); the
  Role covers every kind the stack renders (`stackRenderedKinds`) plus the
  pool objects. `ReadToken` returns token + CA. Dependents open the ref
  with that token (`clusterRefModel.open`; `probeToken` checks it once,
  stubbed in `TestMain`, `realTokenProbe(t)` restores it); a ref without
  endpoint/token (an import before the first apply) keeps state with
  "No connection recorded" (`refConnectionMissing`). The plan warning lists
  the token objects a create adds (B3, `cluster_plan_warnings.go`).
- **`capi_node_pool`** (`capi/node_pool_*.go`, schema 0, identity
  `namespace/cluster/name`): one topology `MachineDeployment` entry plus its
  worker class in the generated ClusterClass (`capi.RenderPoolClass`),
  under its own field manager; `class` (defaults to `name`), `variant`,
  `allow_discovered`, `talos.config_patches`, `replicas` or `autoscaling
  {min, max}`, `rollout`, `overrides`, computed `object_name`.
  The placeholder worker class `capi-placeholder` is on the class only while
  it has no other worker class: `keepWorkerEntries` drops it (entry,
  templates, recorded roles) beside a live worker class, a pool's apply
  removes it (`ObjectClient.RemoveWorkerEntry`, `removePlaceholder`), the
  last pool's delete swaps its entry for it (`RenderPlaceholderClass`).
  `ResourceWithMoveState` accepts `capi_machine_deployment` states v1..v2
  (`node_pool_move.go`: v1 is decoded with the v2 schema); Read of a pool
  imported before the token exists keeps state. Delete waits for the
  realised MD with background propagation.
- **Tinkerbell v0.29.0's v1alpha2** (upstream's types; CAPT v0.12.0): the
  stack's Hardware (`MachineObjects`, read back by `StackMachineFromLive`)
  has `agent.id`, `workflows`, `platform.firmware` and `spec.bmc {host,
  credentialsSecretRef, providerSelection, providerOptions, tls}` (no
  connection port), the install Task reads `instance.userData` and
  `platform.arch` (`testdata/live/talos/install-task.yaml` is the migrated
  live Task), and the quiescer reads v1alpha2 Workflows' `Succeeded`
  condition, v1alpha1 only where v1alpha2 is not served. Field map:
  Tinkerbell's `docs/technical/v1alpha2/MIGRATION.md` "Fields that moved".
- **BMC passwords** (write-only, sent when `credentials_version` changes)
  never ride in the machine's own apply: `capi.ApplyCredentials` sends them
  under `CredentialsFieldManager(<manager>)` (`<manager>/credentials`), so
  an apply that sends none leaves them; the plan lists them through
  `CredentialsSecrets` as "re-sends". A pool drops machines after its
  topology entry and refuses Hardware CAPT has claimed (`HardwareOwner`).
- **Validation**: `docker_kubeadm` requires `management`; a managed
  cluster's namespace is its manager's (`validateManagementV7`); `management`
  replaces only when added or removed, `management.cluster` only on another
  name/namespace. Read refreshes the ref's token from its Secret
  (`refreshRefToken`, stub `clusterTokenAt`).
- **Import**: `tinkerbell_talos` clusters import from the live class
  (`internal/capi/adopt_stack.go`: `HealthCheckFromLive`,
  `DeletionFromLive`, `ReadStackMachines`); rollout, health-check
  remediation and `tinkerbell.address` are not read back yet (the first
  plan shows them).
- **Ephemerals**: `capi_kubeconfig` has no `ttl` (it reads the
  `<name>-kubeconfig` Secret through the token; a missing Secret names it
  and the Cluster's phase, `clusterPhaseNote`); `capi_cluster_secret`
  reads through the same token.
- **Tests**: `capi/acceptance_v7_test.go` (`TestAccClusterAndPools`, CAPD,
  needs `KUBE_CONFIG_PATH`; uses `testAccManagementRef`), proof tests
  `internal/capi/*_proof_test.go` (kind-capi-proof only). The talos
  example (`examples/talos-tinkerbell-cluster`) is the v7 import target;
  its plan against the build is in
  `docs/superpowers/specs/2026-12-03-talos-example-v7-plan.md` §3.1.

---

## 1. Schema conventions

**Nested-first.** Every concept that groups attributes is a
`schema.SingleNestedAttribute` (`MapNestedAttribute` for named instances,
`ListNestedAttribute` for ordered collections, `MapAttribute` for key/value
pairs). Never blocks. Multi-word attributes become nested objects
(`control_plane_endpoint` → `network { control_plane_endpoint { host, port } }`);
single-subject compounds stay one object (`control_plane`). Computed outputs
live under `status`. Snake case; nested object names are domain nouns;
booleans positive; sensitive values marked.

**Dynamic attributes** (`schema.DynamicAttribute`) carry object specs
(`spec`, `machine_spec`, `variables`, `patches`). terraform-plugin-framework
refuses a dynamic attribute *inside a collection nested attribute* at provider
start ("Dynamic types inside of collections are not currently supported"),
which no Go test catches: the provider map entries' `resource_config` and the
machine-deployment list in older schemas are therefore YAML/JSON strings
(`yamlObject`). Run `.test` (`go install ./... && terraform validate`) after
any schema change.

**Observations carry over; Read refreshes them** (`capi/observations.go`).
A computed attribute without a plan modifier is planned unknown on every
update, and Terraform renders an unknown nested object or list as its whole
prior content removed (an import planned 1,371 `- reason = ... -> null`
lines). So `object_name` takes `UseStateForUnknown`; `manifest`, `status`
and `conditions` (and a CRS's `objects`, a Hardware's `status` on
`adopted`) take `useStateForUnknownUnlessChanged(<resource>ManifestInputs...)`
/ `...Func(nodeGroupManifestInputs)`, which keeps the prior value only while
every listed input is known and unchanged (list exactly what renders it,
never `timeouts`, `wait`, `seed`, `force_conflicts`; an Optional+Computed
input planned unknown makes it unknown, hence MHC's `plannedWhenUnset`), so
an update that changes what is applied returns `status`/`conditions` fresh.
Update must then return exactly the planned value: each resource names its
observations (`objectObservations`, ...) for `keepPlannedObservations` after
`State.Set` (capi_cluster restores `status` on the model before `setRef`).
Inputs compare by content (`sameAttrContent`), and every ModifyPlan starts
with `keepPriorContent` (`capi/plan_content.go`): a dynamic attribute whose
planned content is the state's under other types (a `list(string)` variable
for the tuple an import records) is planned as the state has it, which
Terraform accepts for a non-computed attribute only when the planned value
is exactly the prior one; otherwise it plans an update that shows nothing
(tftypes' `Equal` is lenient there, so the framework sees no change).
`capi_cluster`'s own `status` keeps `UseStateForUnknown` (its ModifyPlan
decides), and its Read refreshes `kubernetes_version`,
`control_plane.replicas`, `network` and `variables` from the Cluster once it
is ready (`cluster_drift.go`: projected onto what the configuration set, by
content).
capi_cluster's `ModifyPlan` plans `status` unknown for a resume and, when an
update is already planned, for `statusMovesOnUpdate`; any plan that differs
from state also plans `last_operation` unknown there.

**`last_operation`** (`capi/last_operation.go`, `internal/capi/operation.go`)
is computed with no plan modifier on all seven resources: `action`
(`create`/`update`/`adopt`/`resume`), `outcome`
(`succeeded`/`failed`/`resumable`), times, `waits`, `failures`, `events`
(caps 20/20/25, latest kept, first event notes the drops, messages one line
≤ 300 runes). Create/Update call `startOperation` (a `capi.Operation` in the
context) and set it from `op.value` before `State.Set`; every Update defers
`op.finishFailedUpdate`, which on an error saves the prior state with only
`last_operation` replaced. The engine records through
`capi.OperationFrom(ctx)` (nil-safe): `ObjectClient.WaitForConditions`
(failing conditions on a timeout), the manager's waits, phases, providers
and bootstrap events, `CollectRetiredTemplates`, the CoreOS/Kairos
bootstrappers, takeover (`addTakeOverWarning`). Mark a timeout with
`capi.MarkTimedOut` (message unchanged) so a wait records `timed_out`.
Import sets it null (`lastOperationNull()`); a model built by hand must set
it too, or `State.Set` fails on the zero object.

**Kinds and API versions are discovered, never hardcoded**
(`internal/capi/kinds.go`, `KindCatalog`: CRDs labelled
`cluster.x-k8s.io/provider=<label>`, resolved by kind suffix (the kinds named after the provider first: docker → DockerCluster, not CAPD's DevCluster; then the shortest unique), version by the
contract label for the core contract in use; `ByKind` for a kind name;
`KindsOf` for a provider's kinds; `ResolveAs(key, suffix, kind)` for an
explicit kind, the family's other kinds derived by prefix). The configuration
may name a kind (`infrastructure.kind`, `control_plane.kind`,
`class.bootstrap.kind`, a node group's `infrastructure.kind`/`bootstrap.kind`);
every apply records the kinds in use (`templateRecord.Kinds` by
`capi.KindRole*`, templates in their `RecordedTemplate.Kind`), import
records the live ones, and `manifestBuilder.resolveKind` /
`nodeGroupTemplateKind` refuse a heuristic that now differs from the record
naming the attribute; `changedKinds` (ModifyPlan) replaces the cluster for a
kind other than the recorded one. Ref shapes follow the contract: v1beta2
`{apiGroup, kind, name}`, legacy `{apiVersion, kind, name, namespace}`.

**Logging** (`internal/capi/logging`, `capi/engine_logger.go`): the engine
logs through `logging.Logger` (`Debug`/`Info`/`Warn` taking the call's ctx,
`With` for bound fields, `Nop` default, `Std` as a level-prefixed adapter
for tests and e2e). INFO is progress (phases via `logging.F("phase", …)`,
clusterctl init/upgrade/move, boot attempts, ISO build/upload, addons, the
delete paths), WARN a tolerated failure with `error` as a field, DEBUG
polling and session detail. The provider's `engineLogger` writes to the
tflog subsystem `engine` (`TF_LOG_PROVIDER_CAPI_ENGINE`); `engineContext`
registers it and sets `resource`/`cluster`/`namespace` at the top of every
capi_cluster RPC. `Operation` events stay the record; the Logger is the
progress.

**Clients are shared per connection** (`internal/capi/clientcache.go`,
`DefaultClientCache`): `NewObjectClient`, the CRD resolver, the waiter,
quiescer, node stack and applier (`DynamicApplier.client`) share one dynamic
client, REST mapper and kind catalog per `Fingerprint(rest.Config)`; the
catalog is revalidated per use by a metadata-only CRD list and dropped by
`Invalidate` after a clusterctl init/upgrade/delete; `Cluster.RESTConfig`
carries the connection the provider built (`writeConnection`); `Describe`
discovers the tree through a shared controller-runtime client on
`describeScheme`.

---

## 2. Resources

| Resource | Object(s) | Cloud analogue |
| --- | --- | --- |
| `capi_cluster` (root) | `Cluster`, `<Infra>Cluster`, `<CP>ControlPlane` (+ its own machine template), or with `class` a generated `ClusterClass`, its hash-named templates and a topology `Cluster`; providers, `manifests.management`, `inventory`; the bootstrap/pivot (kind, or a CoreOS or Kairos live node, §3.7); exports `ref` | `aws_eks_cluster` |
| `capi_node_pool` | one topology `MachineDeployment` entry + its worker class (§0) | `aws_eks_node_group` |
| `capi_machine_deployment` | v6: `MachineDeployment` with its own hash-named templates (direct) or one topology entry under its own field manager; moves to `capi_node_pool` | `aws_eks_node_group` |
| `capi_machine_health_check` | `MachineHealthCheck` (v1beta2 `checks`/`remediation` and legacy shapes) | — |
| `capi_helm_chart_proxy` | CAAPH `HelmChartProxy` + per-cluster `HelmReleaseProxy` wait; `force_delete` | `aws_eks_addon` |
| `capi_cluster_resource_set` | `ClusterResourceSet` + its ConfigMaps/Secrets; `prune`, `wait.applied`/`ready` | `aws_eks_addon` |
| `capi_hardware` | Tinkerbell `Hardware`, rufio `Machine`, BMC `Secret`; `adopted`, `force` | `aws_ec2_host` |
| `capi_object` | any CR of an installed provider; `seed.spec` applied once at create under `terraform-provider-capi/seed` | `kubernetes_manifest` |
| ephemeral `capi_kubeconfig` | `<name>-kubeconfig` Secret, read through the ref's token | `aws_eks_cluster_auth` |
| ephemeral `capi_cluster_secret` | the `<name>-<purpose>` Secret (CAPI `util/secret.Purpose`, Talos `talos`/`talosconfig`): `name`, `type`, decoded `data` (sensitive) | — |

Every resource except `capi_cluster` (and data `capi_provider_components`)
takes `cluster` = a cluster reference (`capi/cluster_ref.go`: v7 `{name,
namespace, endpoint, ca_certificate, token}`, §0; v6 carried `connection
{kubeconfig | kubernetes | endpoint + secrets}` and the text below is v6's),
`objectClientFor` opens it per operation, `splitImportConnection` reads an
import ID's `@<context>` suffix; an import records the reference the
configuration will pass, `cluster_ref_import.go`: the name only from the
object itself (`importedSelectorCluster` for the addons,
`importedObjectCluster` for capi_object/capi_hardware: label, annotation,
owners, claiming machine; a null name is a gap and a wrong one plans a
replacement, except on capi_object, which adds `soleCluster`), and through
`buildClusterRef` the connection capi_cluster's ref carries
(`importedConnection`: endpoint + root secrets of a cluster that manages
itself, proven like `refreshRootCredential` and memoised per process, else
the import's own; tests stub `clusterEndpointAt` next to
`managesItselfAt`/`readRootSecretsAt`); variants for ephemeral, data source and action
schemas in `cluster_ref_variants.go`).
| data `capi_cluster`, `capi_provider_components` | describe; kinds a release ships | — |

Shared machinery: `internal/capi/objects.go` (`ObjectClient`: server-side
apply with a field manager, get, `GetByGroupKind`, list, delete, patch,
condition and deletion waits, `WithFieldManager`, `WorkloadClient` through a
cluster's kubeconfig Secret or `WithWorkloadClients`), `capi/object_engine.go`
(render, apply-and-wait, subset drift detection, `wait` and metadata
attributes, `attr.Value` ↔ Go for dynamic specs), `capi/connection.go`
(`connectKubernetes`: kubeconfig content or a `kubernetes` block written to
a private file), `capi/lifecycle.go` (`runCreate`/`runUpdate`/`runDelete`:
the one Create/Update/Delete sequence of the six object resources, each
naming its parts in a `lifecycle[M]`; `lifecycle_test.go` pins the order).

---

## 3. `capi_cluster` engine (v6 schema; v7 reaches it through `v6FromV7`, §0)

### 3.1 Target HCL

```hcl
provider "capi" {}

resource "capi_cluster" "dev" {                      # on an existing management cluster
  name               = "dev"
  kubernetes_version = "v1.31.0"
  management         = { kubernetes = { config_path = "~/.kube/config", config_context = "mgmt" } }
  infrastructure     = { provider = "docker" }
  control_plane      = { provider = "kubeadm", replicas = 1, machine_spec = {} }
}

resource "capi_cluster" "talos" {                    # topology: the class is generated
  name = "talos"; namespace = "tinkerbell"; kubernetes_version = "v1.37.0"
  management     = { kubernetes = { config_path = "~/.kube/talos", config_context = "admin@talos" } }
  infrastructure = { provider = "tinkerbell", spec = {} }
  control_plane  = { provider = "talos", replicas = 3, machine_spec = {...}, spec = {...} }
  class          = { variables = [...], patches = [...], workers = { general = { machine_spec = {...}, bootstrap_spec = {...} } } }
  variables      = { talosVersion = "v1.13" }
  manifests      = { management = [yamlencode(local.ip_pool), yamlencode(local.cilium_proxy)] }
}

resource "capi_cluster" "edge" {                     # managed by another capi_cluster
  management = { cluster = capi_cluster.prod.ref }
  ...
}

resource "capi_cluster" "prod" {                     # self-managed: bootstrap + pivot (create-only bits)
  management = { self_managed = true, providers = {...}, bootstrap = { type = "coreos", machine = "nuc", coreos = { iso = {...}, serve = {...} } } }
  inventory  = { machine = [...] }
  ...
}

resource "capi_machine_deployment" "general" {       # builds from the cluster
  cluster = capi_cluster.talos.ref
  name    = "general"
  class   = { name = "general" }
}
```

### 3.2 Attributes

| Attribute | Type / mutability | Notes |
| --- | --- | --- |
| `name`, `namespace` | Required / Optional-Computed (`default`); RequiresReplace | the Cluster's identity |
| `kubernetes_version` | Optional, in place | CP `version`, or `spec.topology.version` (required with `class`) |
| `network` | Optional, in place | `control_plane_endpoint {host, port}`, `pods`/`services {cidr_blocks}`, `service_domain` |
| `infrastructure` | `{ provider (RequiresReplace), spec (Dynamic) }` | required; with `class` its spec is the ClusterTemplate's |
| `control_plane` | `{ provider (RequiresReplace), replicas, infrastructure = ref, machine_spec (Dynamic), spec (Dynamic) }` | `provider` required; direct: one of `infrastructure`/`machine_spec`; `class`: `machine_spec`, no ref |
| `class` | `{ name, variables (Dynamic), patches (Dynamic), workers (Dynamic: {<class> = {machine_spec, bootstrap_spec, failure_domain, labels, annotations}}), bootstrap { provider } }` | generated ClusterClass (`validateClusterShape`); class↔direct switch and a `class.name` change replace (ModifyPlan) |
| `variables` | Dynamic object | `spec.topology.variables`; needs `class` |
| `management` | `{ kubeconfig, kubernetes, cluster (a ref), uninstall, self_managed (RequiresReplace), providers {6 maps}, bootstrap { type (kind, coreos, kairos), machine, on_failure, boot, coreos, kairos, addons } }` | exactly one connection unless `self_managed` (`validateManagementConnection`); `bootstrap` only with `self_managed`; live nodes §3.7 |
| `manifests.management`, `manifests.secrets` | List(String), owned; `secrets` Sensitive | applied before the cluster objects (`secrets` first) and after a move; removed objects pruned (`PreviousManagementManifests`), deleted on destroy of an external cluster; `secrets` is how credentials reach a bootstrap cluster |
| `inventory` | `{ manage, source, machine[] }` | Tinkerbell seed inventory, same ownership as manifests; later machines are `capi_hardware` |
| `ref` | Computed `{name, namespace, connection (Sensitive)}` | what dependents take; kept across in-place updates (`plannedRef`); null until a self-managed create finishes |
| `wait` | `{ conditions (default ["Available"]) }` | `Available` is `Ready` on the legacy contract; empty list waits for nothing |
| `deletion_protection` | Optional bool, in place | `true` refuses every destroy/replace, `false` none, unset refuses them for a cluster that manages itself (`cluster_protection.go`: private key `manages_itself`, written by import and every Read through `managesItselfAt`; a `self_managed` (v7: self-hosted) cluster once its create finished, `pivotComplete`); checked in ModifyPlan (destroy, and `plannedReplacements`, which re-runs the schema's own plan modifiers since ModifyPlan cannot see their decisions) and again in Delete; state value only |
| `timeouts` | `{ create (2h), update (60m), delete (2h) }` | operation budgets; the waits get what is left (`remaining(ctx, …)`) |
| `status` | Computed, `UseStateForUnknown` | `phase`, `error`, `endpoint`, `ca_certificate`, `description`, `bootstrap_cluster`, `conditions[]`; unknown for a resume or `statusMovesOnUpdate` (ModifyPlan) |
| `last_operation` | Computed | what the last apply did (§1); `resume` for a create continued from a phase, `resumable` when one stopped again; a `PhaseError` is a failure |
| `provider_secrets` | Computed, sensitive, `UseNonNullStateForUnknown` | root credential captured after the pivot (`<name>-talos` bundle or `<name>-ca`); for an external cluster that manages itself (imported through its own kubeconfig), captured by Read once a derived certificate proved it (`cluster_self_hosted.go`: `refreshRootCredential`, `hostedConnection`; `externalConnection` and `refValue` then use endpoint + secrets, Read falls back to the configured connection when it stops working and drops it when the cluster is managed from elsewhere; tests stub `readRootSecretsAt`/`managesItselfAt`); until then a `coreos` bootstrap's PKI (`coreos/` keys), dropped when a self-managed create finishes (`finishedProviderSecrets`); connections read `rootSecrets(...)` only |

Private state: `create`/`delete` (checkpoints), `import`, `templates` (the
generated templates' names and hashes by role plus retired revisions and
the `kinds` the cluster's objects were rendered under, `cluster_templates.go`),
`providers_adopted` (`{v, keys}`; the bare list is still read),
`manages_itself`; every record carries `v`, checked by `checkPrivateVersion`.
Removed in v6: the provider
block's connection, `capi_provider`, `capi_cluster_class` and the template
resources; `class` is no longer a reference.

### 3.3 Provider maps (`management.providers`)

`providerMapAttribute(desc, lifecycle)` with the shared `providerNestedObject()`
(`version`, `fetch_config {owner, repository, url, oci}`, `config_variables`,
`secret_config_variables`, `deployment`, `manager`, `additional_manifests`,
`manifest_patches`, `patches`, `resource_config` YAML/JSON string). Entries become
`capi.ProviderConfig` in a `capi.ProviderSet`; `fetch_config` resolves through
`capi.ResolveFetchURL` (`internal/capi/fetch.go`); customizations through the
customizing repository factory injected into both the init and the cluster
client (`newClusterctlClient`). Self-managed: `infrastructure`/`bootstrap`/
`control_plane` key changes replace (`providerMapRequiresReplace`); other
changes are `clusterctl upgrade apply` / init / delete in place
(`providerChanges` → `UpgradeProviders`/`RemovedProviders`, `SkipInit` when
nothing changed). On an existing management cluster (`provider_adoption.go`):
no entries means no clusterctl call at all (talos: CAPI Operator); init with
`InitNoDefaults` for new entries, upgrade for changed ones, never delete (a
removed entry warns); an entry without `version` that the inventory lists is
pinned to its installed version before init (`pinInstalledVersions`); providers already installed are adopted
(`providers_adopted`), and destroy with `uninstall` removes only the rest
(`UninstallSet`). `resource_config` of the infrastructure and control-plane
entries merges under the cluster's `infrastructure.spec` / `control_plane.spec`
(RFC 7396: `providerDefaults` ← `resource_config` ← cluster spec ← wiring).

### 3.4 Generated objects (`internal/capi/generate.go`)

Direct mode: `Cluster <name>` (network + refs), `<Infra>Cluster <name>`,
`<CP>ControlPlane <name>-control-plane` (`version`, `replicas`,
`machineTemplate` ref in the shape `ControlPlaneRefShape` decides), and, with
`machine_spec`, the hash-named `<Infra>MachineTemplate
<name>-control-plane-<hash>` (a spec change rotates it and rolls the control
plane). With a `control_plane.infrastructure` ref nothing else is generated.
Class mode (`generate_clusterclass.go`, v1beta2 core only): the
`<Infra>ClusterTemplate <name>-<hash>`, `<CP>ControlPlaneTemplate` and
`<Infra>MachineTemplate` `<name>-control-plane-<hash>`, per worker class a
MachineTemplate and a ConfigTemplate `<name>-<class>-<hash>` (bootstrap
provider: `class.bootstrap.provider`, default the control plane's), the
`ClusterClass` and a `Cluster` with `spec.topology {classRef, version,
controlPlane.replicas, variables}` (no workers: node groups are
`capi_machine_deployment` entries). `TemplateObject` hashes the wrapped
`{"template":{"spec":...}}` and keeps a recorded name while the hash matches;
`ManifestGenerator.Render` returns the names used (`Generated.Templates`,
`ClusterResult.Templates`). `ClassRef` (a Cluster on an existing class) is
still rendered by `topologyOnClassRef` but nothing in `capi/` sets it. Golden
manifests: `internal/capi/testdata/golden/` (`UPDATE_GOLDEN=1 go test
./internal/capi -run TestGenerate` regenerates). CRD fixtures:
`internal/capi/testdata/crds/`.

### 3.5 Lifecycle (`cluster_resource.go`, `internal/capi/manager.go`)

- **Create/Update** share `run` (an update of a ready cluster that changes
  only `management.bootstrap` or `timeouts` skips it: `tuningOnlyUpdate`,
  `cluster_tuning.go`): external management (`!self_managed`) →
  `externalConnection` (management.kubeconfig/kubernetes/cluster), providers
  per `externalProviderPlan`, previous manifests pruned; a self-managed cluster that has
  pivoted (`status.phase == ready`) → a kubeconfig derived from
  `provider_secrets` + `status.endpoint` (`derivedKubeconfig`), providers
  converged by `providerChanges`; otherwise the bootstrap flow
  (`ManagementKubeconfig = ""`, `SelfManaged`, `KeepBootstrapOnFailure` when
  `on_failure = resume`).
- **Phases** (`capi.Phase`): bootstrapping → initialized →
  control_plane_initialized → paused → handed_over → moved → pivoted → ready, reported
  through `CreateClusterOptions.OnPhase` and carried by `*capi.PhaseError`
  (with the bootstrap cluster left in place). With `on_failure = resume` a
  failure saves `status.phase`/`status.error` with a warning; `ModifyPlan`
  marks `status` unknown for any non-terminal phase so the next apply re-runs
  the workflow (every step is check-before-act: kind reuses an existing
  cluster, Kairos reuses a node answering over SSH, init converges, objects
  are server-side applied). `fail` returns the error (taint and replace),
  except after the move: from `moved` on a failure is always kept for the
  resume, since a replace would provision the machines a second time.
- **Private state** (`cluster_checkpoint.go`, `internal/capi/checkpoint.go`):
  `status.phase` stays the visible summary (only a visible change plans the
  resuming apply); key `create` holds a versioned `capi.Checkpoint`: steps
  that must not run twice (`bootstrap_addons_removed`, `moved`,
  `bootstrap_deleted`), the bootstrap record (type, name, and for kind the
  host it runs on), the workload kubeconfig from the move until the root
  credential is captured, attempts. The manager skips recorded steps; after
  `moved` it resumes on the cluster itself (`resumeAfterMove` →
  `finishPivot`), never on the bootstrap. `foreignKind` stops a resume,
  refresh connection or destroy (in `ModifyPlan`, at plan time) that needs a
  kind bootstrap living on another host. Key `delete` holds
  `DeleteCheckpoint.MovedTo` after a failed reverse pivot; a lost bootstrap is
  then an error, not a silent success. Private state is saved only when an
  RPC returns (written on every path), never diffed, never readable by
  other resources (so `provider_secrets` stays an attribute), and survives
  state upgrades untouched (hence the `v` field). Unit tests use
  `fakePrivate`; `TestClusterResource_ModifyPlan_DestroyNeedsTheBootstrapHost`
  feeds real private bytes through the protocol server.
- **Pivot** (`Manager.CreateCluster`, at most one DHCP responder at any step):
  bootstrap (kind named `BootstrapName(namespace, name)`:
  `<name>-bootstrap`, `<namespace>-<name>-bootstrap` outside default, hashed
  when too long; a resume reuses `cp.Bootstrap.Name`; or a live node: a CoreOS node boots the customized stock
  ISO and answers its generated PKI, a Kairos node answers SSH; §3.7; a
  bootstrapper whose Create fails after starting a node returns it with the
  error, and `fail` keeps or deletes it like any bootstrap) →
  providers + `bootstrap.addons` → inventory (bootstrap machine
  excluded) + `manifests.management` → cluster objects →
  `ControlPlaneInitialized` → `handOver` (pause the Cluster, Tinkerbell
  quiescence, uninstall bootstrap addons and stop what the node started
  itself, `management.bootstrap.{coreos,kairos}.workloads` through `NodeStack`:
  Deployments/StatefulSets to zero, DaemonSets onto no node; both waited for
  after the bootstrap addons and both under step `bootstrap_addons_removed`,
  `WaitForAddons` on the CAAPH proxies) → init workload (unversioned
  providers pinned to the bootstrap's inventory, `pinnedToInstalled`) → `clusterctl move` → re-apply inventory and
  manifests → delete bootstrap (a failure is kept for the resume at `moved`;
  `StepBootstrapDeleted` once done) → `readRootSecrets` into
  `provider_secrets` (3 attempts within 2 min; a read error other than
  not-found is kept for the resume, never "no credential") → readiness.
  `on_failure = fail` returns the error with nothing saved: the bootstrap is
  deleted on a context of its own (`deleteBootstrap`, 2 min) after the
  Cluster, when it was applied, is deleted from it (`releaseAppliedCluster`,
  bounded 5 min, best effort); a teardown that fails is
  `PhaseError.CleanupErr` and a "Bootstrap cluster left running" warning.
- **Read**: `GetClusterInfo` through `managementKubeconfig` (the management
  connection, kind bootstrap path while unpivoted, derived otherwise); a v5
  state with no connection recorded warns and keeps state. It opens one
  `ObjectClient` (`m.objects`) for the Cluster and its `<name>-kubeconfig`
  Secret; only Describe goes through clusterctl, and `RenderObjectTree`
  renders absolute transition times so a refresh with no change rewrites
  nothing. `ErrClusterNotFound` removes the resource unless the delete
  checkpoint records a move (`MovedTo`: state kept with a warning, the next
  destroy resumes there); any other connection or read error is an error that
  keeps state, except for an unfinished self-managed create
  (`!pivotComplete`), where it is a warning so the plan can drive the resume.
  The unpivoted kind path reaches the bootstrap through
  `Manager.BootstrapKubeconfig` (the bootstrapper's `KubeconfigExporter`,
  re-exported into `<user cache>/terraform-provider-capi/kind/`), the
  bootstrap name falls back from `status.bootstrap_cluster` to the checkpoint
  (`bootstrapNameFrom`), and `setStatusWithFallback` keeps
  `status.bootstrap_cluster` while the pivot is unfinished. Status carries the
  Cluster's conditions and the description. A self-managed cluster reached
  through the checkpoint's kubeconfig (no root secrets) has it re-read from
  `<name>-kubeconfig` and warns within 30 days of its certificate's expiry
  (`cluster_kubeconfig_refresh.go`).
- **Plan warnings**: an update that changes `controlPlaneInputs` (version, CP `machine_spec`/`spec`/`infrastructure`, class `variables`/`patches`, topology `variables`, the control-plane provider entry) warns that control-plane machines may be replaced (in place if an extension accepts, else delete-first under `maxSurge: 0`); dynamic values compare by content (`sameInput`).
- **Delete**: unpivoted self-managed → delete through the kind bootstrap or
  power the live node off (`liveNode`, `managerFor`); otherwise `DeleteCluster` (wait for the Cluster
  to vanish; self-managed = reverse pivot through a fresh kind cluster,
  `deleteSelfManaged`, resumable; it decides on `DeleteCheckpoint.MovedTo`
  before probing the workload, `resumeDeleteFromBootstrap`). A destroy of an
  unfinished create whose bootstrap name is lost errors when
  `bootstrapStarted` instead of dropping the resource. Failures are errors,
  never warnings, except `capi.ErrBootstrapLeft` (the reverse pivot deleted
  the cluster but not its bootstrap): a warning naming the kind cluster, and
  the resource leaves state.
- **Import** (`cluster_import.go`, `internal/capi/adopt.go`; spec
  `2026-11-06-cluster-import-design.md`): `[namespace/]name[@<context>]` on
  the kubeconfig context the suffix names (written to `management.kubernetes`). `ReadLiveCluster`/`Inputs` read the version,
  network, class or providers, replicas and the control plane's template
  (`machine_spec` when generator-named, else a ref) into the state Create
  would store, so the canonical configuration plans no change; an unreadable
  cluster fails the import. Private key `import` makes the first Update run
  `CheckAdoption` (refuse to re-point refs) and `Manager.AdoptCluster`
  (re-apply the imported state without forcing) before applying, and that
  update applies with `CreateClusterOptions.TakeOver` (see "Field-manager
  takeover" below). Provider and
  `self_managed` replace only when state recorded a value. A cluster that
  holds its own Cluster object imports as external with a warning
  (self-managed import is not built yet).

### 3.6 State upgrades (`cluster_resource_upgrade.go`)

Every upgrader is a raw-JSON rewrite to v6: `upgradeV0JSON` (flat → v1 shape),
`upgradeV1JSON` (→ v2 → v3 → v4 → v5), `upgradeV2JSON`, `upgradeV3JSON`
(`upgradeV3ToV4JSON` refuses Talos/in-place bootstraps), `upgradeV4JSON`:
namespace to the top level, provider maps under `management.providers`,
`cluster_class`/`topology` → `class` or `infrastructure` + `control_plane`
(the generated control-plane template becomes `machine_spec` as a typed
dynamic value, `dynamicJSON`, so the hash and the template name are unchanged
and nothing rolls), `output`/`status.kubeconfig` dropped, `wait.enabled` →
`wait.conditions` (`wait.timeout` dropped, `timeouts` null: a configured
duration moves to the configuration's `timeouts`), `status.phase = ready`,
`bootstrap.on_failure = resume`.

| Version | Change |
| --- | --- |
| 0 | flat attributes |
| 1 | nested objects + inventory |
| 2 | provider maps, `fetch_config`, `topology`, `ipam` |
| 3 | generated manifests: `resource_config`, `network`, `cluster_class` |
| 4 | Kairos pivot only; `cni`, `management.addons`, Talos bootstrapper removed |
| 5 | EKS shape: `namespace`, `infrastructure`/`control_plane`/`class`, `management.providers`, phases and `on_failure`, `wait.conditions`, derived connection |
| 6 | cluster as root: `management.{kubeconfig, kubernetes, cluster, uninstall}`, `ref`, generated `class` + `variables` (`upgradeV5JSON`; a v5 class reference refuses and names import; v4's `management.kubeconfig` path becomes `management.kubernetes.config_path`) |
| 7 | typed stacks (§0): `UpgradeState` refuses every earlier version (`olderStateRefusal` names the cluster): remove it from state and import; the `upgradeV*JSON` rewrites described above were removed with it |

### 3.7 Live-node bootstraps (`coreos`, `kairos`)

`management.bootstrap.type = "coreos"` (new work) or `"kairos"` boots the
`inventory.machine` entry `bootstrap.machine` names (its `bmc`,
`network.ip_address`) into a k3s that runs from RAM; nothing touches its
disk; after the move it is powered off and CAPT provisions it as a member.
`managerFor` (`kairos_bootstrap.go`) wires the bootstrapper by type;
`liveNode(type)` covers the delete paths, `managementKubeconfig` and
`bootstrapMachineHostname`; `workloadSelectors` feeds either block's
`workloads` to `opts.BootstrapWorkloads`.

- **CoreOS** (`internal/capi/coreos`, `capi/coreos_bootstrap.go`): the stock
  Fedora CoreOS live ISO (`coreos.iso.url`, `sha256` required for http(s)),
  downloaded once into `<user cache>/terraform-provider-capi/iso/<sha256>.iso`
  (`ISOFetcher`: verified on download and on every cached copy, temp file +
  rename) and customized in pure Go by `internal/capi/liveiso` (an ISO 9660
  primary-tree reader and coreos-installer's `iso customize` format: Ignition
  as a gzip newc cpio in the `coreos/igninfo.json` area, kargs in every
  `coreos/kargs.json` area; fixture `liveiso/testdata/mkfixture.sh`). Kargs
  `coreos.liveiso.fromram enforcing=0` + `kernel_args`. `BuildIgnition`
  (spec 3.4.0): the k3s binary by URL + `sha256-` hash (default pinned
  v1.37.1+k3s1; too big for the 256 KiB embed area), `/etc/hostname`, the k3s
  PKI under `/var/lib/rancher/k3s/server/tls/` (`PKI`: server, client,
  request-header, etcd peer and server CAs, ECDSA P-256, plus the RSA
  `service.key`; k3s uses CAs present at first start), `k3s.service`
  (`--snapshotter=native` because the live root is overlayfs, `--tls-san`
  the address), the user `ignition` merged through `ignition.config.merge`
  (data URL). No SSH: the provider's admin cert (`system:masters`, issued
  from the client CA every load, never persisted) probes `/readyz`.
  `Create` loads the PKI from `BootstrapOptions.ProviderSecrets` (else
  `Config.Secrets`, which `Exists` uses) or generates it, reuses a node that
  answers it, else builds the ISO (work copy in `<user cache>/…/coreos`, or
  `iso.output`), serves it on `serve.listen` at `<serve.url>/<name>.iso`
  (`ISOHandler`, `http.ServeContent`) or, with `upload = true` (exclusive
  with `serve` unless manual; `validateCoreOSDelivery`), pushes it and boots
  `bmc.Image{URL, Path, Upload}` (`MediaBoot.BootImage`: AMT redirection
  streams the local path; `Upload` goes to `bmc.MediaUploader`, which
  `Lib.UploadMedia` implements over net/http: service root → Managers →
  VirtualMedia member with `CD` (else `DVD`) → `#VirtualMedia.InsertMedia`
  target, multipart `InsertMediaRequestBody` then `Image`, exact
  Content-Length, basic auth, https with the self-signed certificate
  accepted as bmclib does, budget `max(30m, size at 1 MiB/s)`, not retried;
  a later attempt re-arms an unchanged image the BMC still reports inserted
  (`MediaInserted`) instead of uploading again; another BMC with neither URL
  nor upload fails `ErrNoServe` before any power action). Each attempt's
  boot timeout starts after `BootImage` returns. Once the API answers it
  stops the server and `MediaBoot.Unmount`s (releases redirection, or ejects
  virtual media: the image holds the CA keys; NanoKVM deletes an uploaded
  copy on eject), waits for a Ready node, installs `addons`. Tests: the
  httptest Redfish service in `bmc/upload_test.go`. The PKI goes back in `Cluster.ProviderSecrets`
  (keys `coreos/…`) and, on a failure after a boot started, with the
  error. `boot.method = "manual"` needs `iso.output`. Resource side:
  `keptProviderSecrets` keeps it on a resumable failure, `ModifyPlan` plans
  `provider_secrets` unknown for a resume holding it, `finishedProviderSecrets`
  drops it when the create finishes. Plan-time checks: attribute validators
  (`validators.SHA256Validator`, `HTTPURLValidator`, `HostPortValidator`,
  `IgnitionValidator`, `KernelArgValidator`) and `validateCoreOSConfig` in
  ValidateConfig; `validateCoreOSBootstrap` again at apply; with `upload`
  the bootstrapper probes the BMC (`bmc.MediaProber.ProbeMedia`) before
  building the ISO. `management.bootstrap.kind.node_image` wires
  `NewKindBootstrapperWithNodeImage` through `managerFor`. QEMU end to end:
  `TestE2E` in `internal/capi/coreos` (env `COREOS_E2E_*`, doc comment).
- **Kairos** (`internal/capi/kairos`): a user-built AuroraBoot ISO, k3s
  kubeconfig read over SSH; kept as is. Kairos v4.4 cannot run k3s from RAM
  without a disk (live-CD mode runs no user stages; `kairos.ram` needs local
  OEM/PERSISTENT partitions), hence CoreOS for new work.

---

## 4. Other resources: what to know

- **Templates** have no resource: `capi_cluster` (class, control plane) and
  direct-mode node groups render them (`capi.TemplateObject`), record the
  names in private `templates`, and `capi.CollectRetiredTemplates` deletes
  replaced revisions once `capi.TemplateReferences` (MDs, MachineSets,
  MachinePools, ClusterClasses, control planes) shows nothing uses them.
- **Node groups** (`machine_deployment_*.go`, schema v2): `nodeGroupInputs` →
  direct `MachineDeployment` on its own templates (`nodeGroupTemplates`:
  `infrastructure`/`bootstrap {provider, spec}`, `<cluster>-<name>-<hash>`,
  removed with the group) (autoscaler annotations on the object, selector
  labels on the template) or a topology entry applied under
  `terraform-provider-capi/machine-deployment/<name>` (listType=map keyed by
  name, so capi_cluster never touches it); `readClusterFacts` supplies the
  core version, topology version, worker classes and failure domains; a wait
  timeout lists each machine's phase, failing conditions and the deletion
  timeout that applies (`readMachineFailures`). Deleting a topology entry
  waits for the controller to remove the realised MD.
- **Addons**: `helmChartProxyReady` requires the proxy's observed generation,
  the conditions, and a Ready `HelmReleaseProxy` (label
  `helmreleaseproxy.addons.cluster.x-k8s.io/helmchartproxy-name`) per matched
  cluster; vacuously ready with no matches. CRS: ConfigMaps `<name>-<i>`,
  Secrets `<name>-secret-<i>` (type `addons.cluster.x-k8s.io/resource-set`),
  `strategy` and the selector immutable (webhook), bindings read from
  `ClusterResourceSetBinding <cluster>`, `objectReady` per kind.
- **Hardware**: `capi.HardwareObjects` renders through `capi.HardwareNetboot`
  (`NetbootAllowed`, `NetbootAdopted`, `NetbootProvisioned(liveAllowPXE)`):
  `adopted` is the configuration's (Read never sets it; CAPT's provisioning is
  `status.provisioned`/`allow_pxe`; only import records provisioned + PXE off
  as `adopted`), and `apply` reads the live Hardware first so that, once CAPT
  has provisioned it, it renders no marker and `allowPXE` as live carries it
  (`spec.interfaces` is an atomic list CAPT's update took over); CAPT ownership labels
  `v1alpha1.tinkerbell.org/ownerName|ownerNamespace`, provisioned annotation
  `v1alpha1.tinkerbell.org/provisioned`; `adopted` = provisioned + PXE off.
- **Import** (`capi_cluster`): a topology cluster's ClusterClass and every
  template it references are read (`LiveCluster.readClass`) and mapped onto
  `class`/`control_plane`/`infrastructure`/`variables` (`classInputs`); each
  template is re-rendered and must equal the live spec, else the import
  fails naming it and the differing keys; live names are recorded with the
  generator's hash (`ClusterInputs.Recorded` → private `templates`).
  `CheckAdoption` also compares the class's template refs.
- **Field-manager takeover** (`internal/capi/takeover.go`,
  `capi/import_takeover.go`): every importing resource writes private key
  `import` (`markImported`); its first update gets a `TakeOverReport`
  (`takeOverAfterImport`), applies through `ObjectClient.WithTakeOver`
  (capi_cluster: `TakeOver` on the run), warns once (`addTakeOverWarning`)
  and clears the key. Takeover strips, from other Apply managers at the same
  API version (never update managers, the status subresource or this
  provider's own `terraform-provider-capi[/...]` managers), the fields this
  manager owns after its apply: whole list items, leaves elsewhere, never a
  field it does not set (taking a whole foreign set would delete, say, a
  Hardware's user data on the next apply). The managedFields rewrite is a
  JSON patch with the resourceVersion. retried on a write conflict (8 attempts,
  growing pause). An unforced `Apply` that conflicts only
  with a storage migration's update (`storageMigrationManagers`:
  `tinkerbell-storage-migration`, which v0.29's upgrade leaves owning every
  Hardware's bmc, interfaces, agent, platform and workflows) or, in
  take-over mode, other tools' applies (`conflictForceable`: the API server
  names an apply's manager bare, an update's with "using <version>") is
  repeated with force, so a field whose value the update changes is taken
  too. capi_cluster and node groups (also on
  delete) first re-apply the state (`AdoptCluster`, `adoptNodeGroup`) so a
  removal in that update takes effect.
- **`capi_object` Read** projects live labels/annotations onto the configured
  keys (`readMetadata`, shared with capi_hardware). An import
  (`importedObjectModel`) records what a configuration states, since
  Terraform diffs state against configuration and an import sees none: for
  an object this provider's manager applied at the live API version, what
  that `managedFields` entry owns (`capi.OwnedBy`, `internal/capi/owned.go`:
  spec fields, labels, annotations; never a controller's or the `/seed`
  manager's fields), so the configuration that applied it plans nothing;
  for any other object the whole live spec, labels and annotations (kubectl's
  last-applied annotation left out), where the first plan is the takeover
  update anyway and, while the import mark is set, `ModifyPlan` warns with
  what the configuration leaves out (`warnImportedContentLeftOut`: planned
  as removed, left on the object; a field `seed.spec` sets is not counted).
  The update never re-applies the imported state. Every write is a
  server-side apply PATCH, never a replace. Dynamic specs: `dynamicToMap` leaves null members out, `dynamicToPatch`
  keeps them for the specs merged over defaults/`resource_config`, so `null`
  deletes through `buildSpec`. Durations (`node_startup_timeout`, condition
  `timeout`s, helm `options.timeout`) use `durationType`
  (`duration_type.go`, semantic equality on the parsed value). Wrap
  `diag.Diagnostics` in errors with `diagsError`/`diagsText`, never `%v`.
- **`capi_object.seed`** is write-only (`WriteOnly` on `seed` and
  `seed.spec`, Terraform 1.11+): never in a plan or a state, so Create reads
  it from `req.Config` (a test calling Create directly must pass `Config`),
  a later change plans nothing and an imported object plans no update for
  it. Create applies the object, then `seed.spec` (spec only, no metadata)
  through `WithFieldManager(<manager>/seed)` without forcing (`applySeed`),
  then waits (`waitForObject`); Update, Read and import never apply or
  compare it. The `/seed`
  manager is one of this provider's own, so takeover never strips it.
  `ValidateConfig` refuses a field in both `spec` and `seed.spec`
  (`overlappingFields`). Tests stub `objectResourceClient` /
  `objectImportClient` with a merging SSA fake (`object_resource_test.go`).
- **Ephemeral `capi_kubeconfig`**: no `RenewAt` (the resource has no Renew,
  and a renewed certificate cannot reach configured provider blocks); no
  `ttl` since v7: it returns the `<name>-kubeconfig` Secret read through the
  ref's token; `cluster` is a reference. `capi_cluster`'s own derived
  kubeconfig lives for what is left of the operation's timeout + 1h.
- **Ephemeral `capi_cluster_secret`**: opens the ref's connection
  (`conn.open`, any connection kind) and reads `<cluster.name>-<purpose>` in
  `cluster.namespace` through `DynamicApplier.GetSecret` (type + decoded
  data; `ReadSecret` is built on it); not found is an error naming
  `namespace/name`. No `RenewAt`. `purpose` is validated as a DNS-subdomain
  suffix. Tests serve Secrets from an `httptest` API server.

---

## 5. Conventions and tooling

Structure and style follow terraform-provider-unifi.

- **Layout**: the provider package is `capi/` (package `capi`, which imports
  the engine `internal/capi` under the same name, as unifi imports go-unifi):
  one resource per `<thing>_resource.go`, data sources `*_data_source.go`,
  actions `*_action.go` (shared bits in `action_helpers.go`), the ephemeral
  resource `kubeconfig_ephemeral.go`, tests named after the file they test.
  Implementation and model types are unexported (`clusterResource`,
  `clusterResourceModel`); constructors `New*` are exported. Interface
  assertions sit in one `var ( ... )` block per type under "Ensure provider
  defined types fully satisfy framework interfaces.".
- **Timeouts**: every resource has `timeouts` (create, update, delete) from
  terraform-plugin-framework-timeouts; each operation reads
  `data.Timeouts.<Op>(ctx, default)` and wraps ctx in `context.WithTimeout`
  (defaults in `timeouts_helper.go`). `wait` blocks only name conditions;
  the wait budget is `remaining(ctx, fallback)`, and every wait loop ends at
  `capi.WaitDeadline(ctx, timeout)` (a reserve of a tenth of what is left on the
  context, at most 30s) and sleeps `capi.PollDelay(interval, deadline)`, so a
  timeout is diagnosed and recorded before the context expires; the Cluster
  waits end at once on a 401/403 and report the last read error (`ReadFailed`)
  when the object was never read. Models built outside
  configuration (import) set `Timeouts: timeoutsNullValue()`. A change to
  `timeouts` or to a known `cluster` (`recordOnlyPaths`: the connection; on
  capi_object the name too; never a plan that replaces, never a connection
  still unknown, which is a cluster being created) plans and applies nothing
  else (`timeouts_only.go`): each
  object resource's `ModifyPlan` is `planTimeoutsOnly` (unknowns the
  configuration does not carry are planned as the state has them, so
  `last_operation` stays), `runUpdate` then records the plan before any
  connection (`timeoutsOnlyUpdate`, import marker kept); capi_cluster does
  the same for a ready, non-imported cluster ahead of `tuningOnlyUpdate`.
- **Identity**: every resource implements `ResourceWithIdentity`
  (`identity.go`: namespaced, node group, provider, object). Identity is set
  next to every `resp.State.Set` and at the top of every Read (the framework
  rejects a Read, even a removal, without one). `ImportState` starts with
  `importID(ctx, req, <format>)`, so an import by identity runs the ID path;
  templates resolve a logical name to the newest revision. Examples:
  `examples/resources/<type>/import-by-identity.tf`.
- **Validators**: `capi/validators` (CIDR, IP, MAC, Go duration) and
  terraform-plugin-framework-validators (`stringvalidator.OneOf`,
  `listvalidator.ValueStringsAre`) on the attribute, not in ValidateConfig,
  when a value is checkable on its own.
- **Formatting**: `make fmt` (`golangci-lint fmt`: gci, gofmt with the
  `interface{}`→`any` rewrite, gofumpt, goimports, golines at 100 columns).
  Signatures wrap one parameter per line.
- **Tests**: `make test` (gotestsum with `-race`, `junit.xml`, `coverage.txt`)
  or `go test ./...`; acceptance tests (`make testacc`) run against the
  management cluster `KUBE_CONFIG_PATH` names and skip without one. Every
  resource, action and import opens its connection through the
  `openObjectClient`/`openImportClient` variables (`cluster_ref.go`), which
  tests swap for a fake (`stubObjectClient`); `fakeObjectClient(...)
  .WithKindResolver(...)` serves a fixture catalog (`WithWorkloadClients` a
  workload cluster; the fake's resource names are `lower(kind)+"s"`, so add
  objects through `client.Apply` when the real plural differs); the fake's SSA reactor
  decodes integers as float64, so seed integer fields through
  `fake.Tracker().Add`. Destructive paths run through the provider server
  (`deleteViaServer`, `dependents_lifecycle_test.go`; `createViaServer`,
  `cluster_create_test.go`); engine seams: `DynamicApplier.WithClients`,
  `SDKHelmClient.WithConfiguration` (in-memory Helm), `recordingLogger`,
  `providerLogContext` (tflog to a file). `TestAttrTypes_MatchSchemas` (`attr_types_test.go`)
  checks every `*AttrTypes()` map against its schema: register a new map
  there; render/readback tests next to each resource; fake dynamic client
  with an SSA reactor in `internal/capi/objects_test.go` (`newFakeObjectClient`,
  register kinds in `testKinds`); framework-level tests through
  `providerserver.NewProtocol6WithError(New("test")())` (identity, private
  state); `fakePrivate` stands in for the framework's private state. The
  v7 proof tests (`internal/capi/*_proof_test.go`, `TestProof_*`) run against
  a kind + CAPD cluster only when `CAPI_PROOF_KUBECONFIG` names a kubeconfig
  whose current context is `kind-capi-proof` (`checkProofContext` refuses any
  other), each in its own namespace deleted with background propagation;
  `internal/capi/testdata/live/talos/` is the live talos class, captured
  read-only on 2026-12-03 with values redacted.
- **Lint**: `if ! rtk proxy golangci-lint run ./... ; then` (RTK masks exit
  codes); three pre-existing findings are ignored (`customize_test.go`
  forcetypeassert, `customize.go` nilerr, `bootstrap.go` unparam). CI gates on
  new issues only.
- **Docs**: `make generate` (tfplugindocs) renders `templates/` (index,
  resources, data sources, ephemeral resources, actions, `guides/`) with `examples/`; nothing in `docs/`
  is edited by hand except `docs/superpowers`.
- **CI**: `.github/workflows/ci.yaml` (lint, build, generate diff, unit
  tests), `acctest.yaml` (Terraform version matrix on a kind + CAPD cluster
  the job stands up, `.github/kind/capd.yaml`; nightly and by hand until
  three green runs), `release.yaml`
  (goreleaser); `CHANGELOG.md` keeps an `[Unreleased]` section with
  ✨ Features, ⚠️ Breaking Changes and 🐛 Bug Fixes.
- `.test/`: gitignored harness on the Kairos pivot topology; `go install ./...
  && terraform validate` there is the only place schema-construction errors
  surface.
