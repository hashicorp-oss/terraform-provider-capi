# Provider audit, 2026-11-10: findings, fixes and proposal

Status: audit complete; three fix passes merged; the proposal (§4) and the
open questions (§5) were approved as a whole on 2026-11-10 and are
implemented (§1.5). Base commit `fe8404b` (branch
`feat/talos-example-current-shape`). Line numbers in the audit are from the
base; this document locates code by name.

For engineers who know terraform-plugin-framework but not this codebase: the
provider package is `capi/` (one `<thing>_resource.go` per resource), the
engine is `internal/capi` (`Manager`, `ObjectClient`, bootstrappers), and
`.claude/CLAUDE.md` is the implementation guide. `capi_cluster` is the root
resource; every other resource takes `cluster = capi_cluster.<name>.ref`.


## 1. Method

### 1.1 The audit

Eight reviewers read the tree at `fe8404b`, one dimension each, read-only,
with `go build`, `go vet`, `go test -cover` and the pinned module sources as
their only tools:

| Dimension | What it looked at |
| --- | --- |
| schema-plan | schema shape, plan modifiers, defaults, validators, Read normalisation, "inconsistent result after apply" paths |
| state-models | models and `*AttrTypes()` maps, state upgraders v0→v6, private state, dynamic conversions |
| logging-diagnostics | diagnostics, `last_operation`, tflog, redaction, error wrapping |
| engine-robustness | discovery, waits, server-side apply, takeover, temp files, nondeterminism |
| lifecycle-stability | create/resume/pivot/destroy paths, version coupling, import takeover |
| structure-conventions | the unifi-style conventions, duplication, cohesion, docs, CI hygiene |
| performance | per-RPC connection and discovery cost, CRD catalog, `capi_cluster` Read |
| testing-ci | coverage by path, seams, acceptance workflow, network-dependent tests |

They produced 68 findings: 10 high, 32 medium, 26 low as reported. Every
high and medium finding (42) then went to a skeptic who tried to refute it
from the code and the framework/client-go/cluster-api sources, and wrote a
verdict with a corrected claim and a corrected fix (the corrected fix
supersedes the reviewer's). Low findings were not re-verified; the fixers
verified each one against the code before touching it, and the two they
found inaccurate are noted in §3. Verdicts: 25 confirmed, 16 partially
confirmed (the mechanism holds, the severity, scope or proposed fix did
not), 1 refuted (`state-models[1]`). After verification: 4 high, 22 medium,
15 low, 26 low unverified.

Items are named `<dimension>[<index>]` throughout.

### 1.2 First fix pass (merged)

Seven groups, each in its own worktree from `fe8404b`, each restricted to a
file list so that they could run in parallel; two sequential groups owned
`capi/cluster_resource.go`. Rules for every group: no `go install`, no
cluster, no network; one parameter per line in wrapped signatures, golines
at 100 columns; `golangci-lint fmt` before every commit; a test for every
behaviour change; `go build ./... && go test ./...` green before every
commit; lint gated on the three pre-existing findings only; no
`go generate`, no `CHANGELOG.md`, no `.claude/CLAUDE.md` (collected here
instead).

| Group | Files | Commits |
| --- | --- | --- |
| hardware-object | `capi_hardware`, `capi_object`, `inventory.go` | `590c379`, `4f3ce9b` |
| mhc-hcp-md | MHC, HelmChartProxy, node groups, `duration_type.go` | `1e1a62b` |
| engine-manager | `manager.go`, `bootstrap.go`, `describe.go`, `info.go` | `00f6e54` |
| engine-clients | `kinds.go`, `objects.go`, `waiter.go`, `takeover.go`, `installer.go`, `customize.go`, `references.go`, `coreos/iso.go` | `6caaf87`, `2978290`, `e54fd55`, `7f23e3f`, `f6bcbf0`, `09b93dd`, `4816727`, `7bd75e9`, `339de55` |
| structure-ci | workflows, Makefile, templates, actions, `attr_types_test.go` | `8df09ae`, `ec9cdde`, `9bed777`, `058b0d0`, `46f24df` |
| cluster-read (sequential) | `capi_cluster` Read/Delete/connections | `14fe93f` |
| cluster-plan (sequential) | `capi_cluster` plan modifiers, validators, dynamic specs, private state, diagnostics | `25d08ab`, `53cc36c`, `dbfac46`, `87aca1b` |

Every worktree had been created at `0140a38` (an old `main` without
`capi/`); each group reset to `fe8404b` before working, and the branches were
merged into `feat/talos-example-current-shape`. The `internal/capi` test
package went from ~48 s to ~3 s (`testing-ci[4]`).

### 1.3 Second fix pass (on the merged tree)

Landed: the universal object-client seam (`openObjectClient`/`openImportClient`
in `capi/cluster_ref.go`, `testing-ci[0]` step 1; the five per-resource
variables are gone), the shared `coreGVK`/`coreKind` and
`parseNamespacedImportID` helpers (`structure-conventions[5]`/`[6]`), the
server-side-apply conflict message that names the owning field managers
instead of a `force_conflicts` attribute only `capi_object` has
(`schema-plan[0]` step 3, `ff921e2`), and the `on_failure = fail` description
(`9e0eea3`).

Deferred to §4.8, with the reason: removing the empty `providerData`
plumbing (`structure-conventions[1]`), the table-driven failed-update tests
across the six object resources (`structure-conventions[0]` step 1), and
`status`/`conditions` returned fresh after an update that changes the object
(`schema-plan[4]`). The second pass ran out of agent budget before them; each
is self-contained and small.

### 1.4 Not done anywhere

Nothing was run against a cluster; the findings that need a live check are
flagged in §3 and §5, and §1.6 lists them.

### 1.5 Third pass: the proposal, implemented (2026-11-10)

The owner approved §4 and §5 as a whole. Everything below landed on the
branch after `1a02a97`, by hand, each item with its tests; the §3 table rows
are not rewritten, this list is the status of record.

- The two deferred items: `status`/`conditions` fresh after a changing
  update (`d1ee6bc`, per-resource `<resource>ManifestInputs`) and the
  table-driven lifecycle suite for the six object resources
  (`068fb7f`, `capi/lifecycle_test.go`). `providerData` was kept rather
  than removed: §4.4 wanted a provider-held cache, which is now the engine's
  `DefaultClientCache`, so the struct stays empty by design.
- §4.3: `capi/lifecycle.go` (`runCreate`/`runUpdate`/`runDelete`) with the
  six resources on it (`55a1d2d`); `cluster_resource.go` split along its
  markers into `cluster_resource_schema.go`, `cluster_validation.go`,
  `cluster_connection.go` and `cluster_resource_types.go` (`a164ba7`, pure
  moves).
- §4.2: `GetClusterInfo` reads `LiveInputs` (the control plane by
  `ObjectClient.GetByGroupKind` in direct mode) and `capi_cluster` Read
  refreshes `kubernetes_version`, `control_plane.replicas`, `network` and
  `variables`, projected onto what the configuration set (`ea91acd`,
  `capi/cluster_drift.go`).
- §4.6: `infrastructure.kind`, `control_plane.kind`, `class.bootstrap.kind`
  and the node group's `infrastructure.kind`/`bootstrap.kind`;
  `KindCatalog.ResolveAs`; the kinds in use recorded in the templates
  record (`Kinds`) and by import; a heuristic that drifts from the record is
  refused naming the attribute; a kind change against the record replaces
  (`ec21d70`).
- §4.7: `BootstrapName(namespace, name)`; a resume reuses the recorded name
  (`c099289`).
- §4.1: `internal/capi/logging` (`Logger`, `Nop`, `Std`), every engine
  package on it, 93 sites levelled, phases logged with a `phase` field, the
  provider's `engineLogger` over the tflog subsystem `engine` with
  `resource`/`cluster`/`namespace` set per RPC (`0e0da47`).
- §4.4: `ClientCache` (`DefaultClientCache`, `Fingerprint`), catalog
  revalidation by CRD metadata, invalidation after clusterctl changes,
  `Cluster.RESTConfig`, the applier/waiter/quiescer/node-stack clients
  through it, `Describe` through a shared controller-runtime client on
  clusterctl's scheme (`d33435e`). The measurement gate (§4.4 "before
  starting") was not run; the design does not depend on it.
- §4.8: `%w: %w` at the seven sites; typed checks in
  `isRetryableMoveError`; the manages-itself probe failure at WARN with its
  elapsed time; `ErrBootstrapLeft` from the reverse pivot, a warning on the
  resource; `bmc.RedactedURL` for the Kairos events and the AMT log;
  `management.bootstrap.kind = { node_image }` (and
  `BootstrapOptions.KubernetesVersion` removed); the tuning-only update
  (`management.bootstrap`/`timeouts`) that applies nothing; the workload
  init pinned to the bootstrap's inventory (`pinnedToInstalled`); the BMC
  media probe before the ISO build (`bmc.MediaProber`); the checkpoint
  kubeconfig refreshed by Read with a 30-day expiry warning (`be8dc4d`).
- §4.5: destructive-path suites through the provider server
  (`capi/dependents_lifecycle_test.go`: CRS prune on destroy with a workload
  fake through `ObjectClient.WithWorkloadClients`, HelmChartProxy
  `force_delete` stripping orphaned releases, the topology node group's
  deletion wait, `capi_object` Delete), `capi_cluster` Create for an
  external cluster through the server (`cluster_create_test.go`), the
  applier on a fake (`DynamicApplier.WithClients`), the Helm SDK client over
  an in-memory store (`SDKHelmClient.WithConfiguration`), and
  `acctest.yaml` standing its own kind + CAPD cluster up (nightly and by
  hand, `.github/kind/capd.yaml`, `capi/dependents_acc_test.go` importing by
  ID and by identity).
- The stale `talos-self-managed-workflow` guide was rewritten for the
  current shape.

### 1.6 Still to check live

- A label change on a CAPT-provisioned Hardware (`590c379`).
- `pinInstalledVersions` with a `fetch_config.url` embedding another tag
  (`f6bcbf0`).
- `KindBootstrapper.Kubeconfig` against a real kind (`KIND_E2E=1`).
- A `fail` create after the manifest on hardware (`releaseAppliedCluster`).
- The in-place `references`/`vars` behaviour of CABPT v0.10.4 on talos.
- The acceptance workflow's first runs (restore `pull_request` after three).
- The refresh drift (§4.2) on the talos example: `terraform plan` after the
  import must stay empty.
- The client cache under Terraform's parallelism on a real API server
  (shared mapper; `TF_LOG=TRACE` request counts before and after).

## 2. Assessment by dimension

### 2.1 Schema and plan

The schema layer is careful: nested-first attributes, identity set at the
top of every Read and next to every `State.Set`, `useStateForUnknownUnlessChanged`
with explicit render-input lists, `keepPlannedObservations` so an Update
returns exactly what was planned, `RequiresReplaceIfRecorded` for imported
gaps, `plannedWhenUnset` so an Optional+Computed input does not poison the
manifest, and a `ModifyPlan` that re-runs attribute modifiers to enforce
deletion protection. No "inconsistent result after apply" path was found.

The weaknesses were in Read: `capi_hardware` copied a CAPT-derived fact into
the configured `adopted` (a perpetual `true -> false` diff that re-applied
`allowPXE: true`, confirmed high); MHC and HelmChartProxy rewrote a
configured `10m` as `10m0s` (confirmed, re-rated medium: plan noise and a
no-op re-apply, no data loss); `capi_cluster.Read` refreshes only `status`
and `ref`, so an out-of-band change to the version, replicas, network or
variables is never planned and the next forced SSA silently reverts it
(confirmed medium, proposal §4.2). The whole `management.bootstrap` object
was `RequiresReplace`, which replaced a cluster for a tuning change the
resume would have consumed (confirmed; the "self-managed clusters are exempt
from deletion protection" half is documented design, not a defect). Planned
`status` is returned stale after an update that changes the object: that is
deliberate (commit `2eebf0a`), but outputs and same-apply dependents see
pre-update values (confirmed medium, second pass). The rest were small.

### 2.2 State and models

In good shape: every nested model has a matching `*AttrTypes()` map (now
checked by one test), the raw-JSON upgraders are chained v0→v6 and decoded
against the live schema in tests, every import path builds a complete model,
private state is written on every RPC return. The real defects were at three
seams: Read rebuilt `status` from `GetClusterInfo`, which never reports a
bootstrap cluster, so a refresh of an unfinished kind create nulled
`status.bootstrap_cluster` and a later destroy silently orphaned the
bootstrap and the machines (confirmed high); a Delete error inside
`CollectRetiredTemplates` truncated the retired list callers persist
(confirmed, low); `null` in a dynamic spec was dropped before the RFC 7396
merge although the schema promised it deletes a key (confirmed, low). The
claim that the v4→v6 upgrader fabricates `control_plane.provider = "kubeadm"`
was refuted: v4 generated a KubeadmControlPlane when no map existed, so the
recorded value is the live truth and the replacement it would force on a
`talos` edit is correct.

### 2.3 Logging and diagnostics

`capi.Operation` and `last_operation` are nil-safe, capped and consistent
across the seven resources; sensitive attributes are marked where they live;
no `panic` outside tests; the few `tflog` calls carry no secrets. The weak
spots are structural: all engine logging goes through `log.New(os.Stderr,
...)` (126 `Printf` sites, 10 loggers), which go-plugin forwards at DEBUG
with no fields, so `TF_LOG_PROVIDER=INFO` shows nothing of a two-hour pivot
(partially confirmed: the create-path bootstrap-delete failure was already
an event; the other "Warning:" lines were DEBUG-only; proposal §4.1).
`capi_cluster.Read` turned connection and read failures into `tflog.Warn`
and "No changes" (confirmed, fixed). `%v` on `diag.Diagnostics` printed Go
struct text in user-facing errors (fixed). The one real redaction gap was an
ISO URL with userinfo reaching `status.error` and `last_operation` (re-rated
low: the attribute itself is plaintext; fixed at the source). A failed
bootstrap cleanup after a `fail` create was visible only at DEBUG (fixed:
`PhaseError.CleanupErr` and a warning). Handed to a security review, outside
this audit: the CoreOS ISO, which embeds the cluster CA keys, is served over
plain HTTP while the node boots (`internal/capi/coreos/serve.go`).

### 2.4 Engine robustness

Every polling loop ends on `WaitDeadline`/`PollDelay` and selects on
`ctx.Done()`; waits and failures flow into the operation; SSA goes through
one `ObjectClient` with explicit force semantics and a resourceVersion-guarded
takeover; templates hash canonical JSON. At the edges: `KindCatalog.Resolve`
picked the shortest matching kind, so on CAPD ≥ v1.10 `docker` rendered
`DevCluster` and the API server rejected it (confirmed high, fixed with a
provider-name-first heuristic; an explicit override is proposal §4.6); the
`DynamicWaiter` loops swallowed every non-NotFound error and burned the whole
budget before saying "not found" (fixed: 401/403 fail fast, the last read
error is reported); one real nil dereference in the takeover re-read and one
latent one on a missing `HelmReleaseProxy` CRD (fixed); the post-pivot root
credential read and the bootstrap cleanup degraded silently (fixed: retried
and kept for resume; cleanup on a context of its own). The workload admin
kubeconfig lived at a fixed name-keyed path in the shared temp dir and was
never removed (fixed; keying by namespace is proposal §4.7). Map iteration
into container args (fixed), four wait loops misreported as `failed` instead
of `timed_out` (fixed), and `DynamicApplier` rebuilding discovery on every
call (proposal §4.4).

### 2.5 Lifecycle stability

The create is well protected: checkpointed at the right points,
`resumeAfterMove` never touches the bootstrap again, the move retry
unpauses first, the CoreOS bootstrapper reuses a node that answers its PKI.
The two self-managed *deletion* paths were less so: Read ignored the delete
checkpoint, so a refresh after a destroy that had moved the objects to a
kind bootstrap removed the resource and its private state while the machines
stayed provisioned (confirmed high, fixed); `deleteSelfManaged` probed the
workload API before consulting `MovedTo`, so a half-deleted cluster could
never be destroyed again (fixed). Three environmental couplings were fragile
and are fixed: unpinned provider versions resolved to GitHub "latest" on every
init and clusterctl refused once upstream moved (now pinned to the installed
version); the kind kubeconfig lived in `os.TempDir()` and was used without
re-export (now exported by the bootstrapper into the user cache dir); the
kind node image was derived from the workload `kubernetes_version` (now
kind's pinned image). The takeover silently skipped managers at another API
version (now a second warning); `on_failure = fail` deleted the bootstrap
without deleting the Cluster, leaving CAPT-provisioned machines (now a
bounded best-effort release first). Left open, all low: the Redfish upload's
CD/DVD assumption, and a checkpointed workload kubeconfig that expires with
its certificate (§4.8).

### 2.6 Structure and conventions

The layout follows the unifi conventions closely; `go build` and `go vet`
are clean; CI pins actions by SHA and gates lint on new issues. The
weaknesses are duplication and cohesion: six object resources repeat a
~60-line Create/Update sequence whose ordering invariants live only in the
copies (partially confirmed, re-rated low: the helpers already land fixes
once, only sequence changes need six copies; proposal §4.3); `providerData`
is an empty struct nobody reads behind eleven `Configure` methods (second
pass); `cluster_resource.go` is 2,817 lines (proposal §4.3). The 73
`*AttrTypes()` maps were mostly already tied to the schema by tests that
`Set` models; 21 were not, and one walker test now covers all of them. The
acceptance workflow ran `TF_ACC=1` against a cluster CI never provisions
(fixed to `workflow_dispatch`; a self-sufficient job is proposal §4.5).
Stranded action doc comments, default tfplugindocs templates for ephemeral
resources and actions, a dead goreleaser `-X`, and the copywrite template
note are fixed. The single `[Unreleased]` changelog carrying breaking changes
that never shipped is an open question (§5).

### 2.7 Performance

Network cost is dominated by two per-RPC patterns: every operation opens a
fresh connection (temp kubeconfig, new dynamic client, empty discovery
cache), and `ObjectClient.Catalog` lists every provider CRD with its full
OpenAPI schema (≈2.4 MiB on a kubeadm management cluster). For a refresh of
one cluster, three node groups and ten addons that is roughly 100 API
requests and 13 CRD lists per plan. The skeptic re-rated both as low-to-medium
efficiency items (nothing fails; the share of latency is unmeasured) and
split the fixes: the local halves are done (the catalog is listed once per
RPC in node groups and HelmChartProxy; it is listed through the dynamic
client with no second kubeconfig parse; core kinds such as Namespaces and the
kubeconfig Secret are read by fixed resource with no discovery), the
process-level cache is proposal §4.4. The `capi_cluster` Read was the
costliest RPC (four or five clients, the Cluster CRD read three times, a
full `clusterctl describe`, and a workload probe whose discovery ignored the
15 s budget): the probe is now bounded by fixed-resource reads and the mapper
is reset only on `NoMatch`; `GetClusterInfo` opens one `ObjectClient` for the
Cluster and its Secret; the description renders absolute times so a refresh
with no change rewrites nothing. Describe still goes through clusterctl
(§4.4).

### 2.8 Testing and CI

Coverage at the base: `capi` 54.4 %, `internal/capi` 75.2 %, `addons`
25.2 %. The engine is well covered where it matters (pivot, checkpoint and
resume, takeover, upgraders, golden manifests, `capi_object` end to end
through the provider server). The gaps were structural: five dependent
resources and the three actions called `objectClientFor` directly, bypassing
the seam `capi_object` has, so their CRUD, import and destructive helpers
(CRS prune, HelmChartProxy `force_delete`, node-group delete wait) were at
0 % (confirmed, re-rated medium; the seam is the second pass, the suites are
proposal §4.5); `capi_cluster` Create/Read/Delete and the kubeconfig
derivation ran only under `TF_ACC` (partially: the fakes were importable
after all; Read, Delete and `derivedKubeconfig` are now tested at the
resource level, Create is not). The acceptance workflow could never pass,
one unit test resolved GitHub "latest" over the network, one slept 15 s on a
hardcoded backoff, the Makefile omitted `-race`, and the kind bootstrapper
test talked to the host Docker daemon: all fixed. The SDK Helm client used
for bootstrap addons is still 0 % (§4.8).

## 3. Every finding

Severity is `reported → verified` (`—` where no skeptic ran). Status names
the commit that fixed it, the proposal section it is deferred to, or why it
was skipped. "Pass 2" items are being done by the second fix pass.

### schema-plan

| Item | Finding | Severity | Verdict | Status |
| --- | --- | --- | --- | --- |
| [0] | `capi_hardware` Read overwrites configured `adopted` with CAPT's provisioned marker | high → high | confirmed | fixed `590c379` (`HardwareNetboot`; import records the live value); step 3, the objects.go conflict message naming `force_conflicts`, skipped on instruction (§4.8) |
| [1] | Go duration normalisation in Read: perpetual diff on MHC and HelmChartProxy timeouts | high → medium | confirmed | fixed `1e1a62b` (`durationType` with `StringSemanticEquals`); import still stores the canonical form once |
| [2] | Whole `management.bootstrap` is RequiresReplace; self-managed exempt from protection | medium → medium | partially (exemption is design) | fixed `25d08ab` (`bootstrapRequiresReplace`: only `type`/`machine` while a bootstrap is in use); the optional "Update skips the workflow for a bootstrap-only diff" not done (§4.8) |
| [3] | `capi_cluster` Read refreshes only `status`/`ref`: no input drift detected | medium → medium | confirmed | deferred to §4.2 |
| [4] | `status`/`conditions` returned stale after an update that changes the object | medium → medium | confirmed (deliberate) | pass 2 (`status-observations`) |
| [5] | `wait` Optional+Computed with no default: planned unknown on every update | low | — (confirmed by a failing test) | fixed `25d08ab` (`defaultWaitValue()`) |
| [6] | Validators in Read/apply instead of on the attribute | low | — | fixed `25d08ab` (`boot.device`, `boot.attempts`, `control_plane_endpoint.port`, `capi_provider_components.type`) |
| [7] | `capi_object` Read never refreshes labels and annotations | low | — | fixed `4f3ce9b` (`readMetadata`, shared with `capi_hardware`) |

### state-models

| Item | Finding | Severity | Verdict | Status |
| --- | --- | --- | --- | --- |
| [0] | Read nulls `status.bootstrap_cluster`; a destroy then silently orphans the bootstrap | high → high | confirmed | fixed `14fe93f` (`setStatusWithFallback` keeps it while unpivoted; `bootstrapNameFrom` falls back to the checkpoint; a lost name is an error) |
| [1] | v4 upgrade records `control_plane.provider = "kubeadm"` with no map, planning a replacement | medium → none | **refuted** (v4 generated kubeadm; the value is the live truth) | no change |
| [2] | A delete error in `CollectRetiredTemplates` drops the rest of the retired list | medium → low | confirmed | fixed `4816727` (keeps iterating, `errors.Join`) |
| [3] | `null` in a dynamic spec dropped before the RFC 7396 merge | medium → low | confirmed | fixed `dbfac46` (`dynamicToPatch` for the merged specs; descriptions say which specs merge) |
| [4] | Private-state keys other than the checkpoint carry no version guard | low | — | fixed `87aca1b` (`checkPrivateVersion` on every record; `providers_adopted` is `{v, keys}`, legacy list still read) |
| [5] | `class.workers` unknown-attribute error lists five keys of seven | low | — | fixed `dbfac46` (`classWorkerKeyList`) |

### logging-diagnostics

| Item | Finding | Severity | Verdict | Status |
| --- | --- | --- | --- | --- |
| [0] | `capi_cluster` Read hides connection/read failures behind `tflog.Warn`, keeps stale state | medium → medium | confirmed | fixed `14fe93f` (errors; a warning only for an unfinished self-managed create so its resume can plan) |
| [1] | Engine logging bypasses tflog: stderr lines at DEBUG, no fields, warnings invisible | medium → medium | partially (create-path cleanup failure was already an event) | interim item 3 fixed `00f6e54` (`CleanupErr`, events, warning); interim items 1–2 (level prefixes, `tflog.Info` on phases/Update/Delete) open; the Logger is §4.1 |
| [2] | `diag.Diagnostics` formatted with `%v`: Go-struct text in diagnostics | medium → low | partially | fixed `53cc36c` (`diagsError`/`diagsText`) |
| [3] | No redaction layer: an ISO URL with userinfo reaches logs, events, `status.error`, `last_operation` | medium → low | partially (the attribute itself is plaintext) | fixed `7f23e3f` at the source; the optional Kairos `MediaBoot` event redaction skipped (§4.8); no generic scrub, per the verdict |
| [4] | Bootstrap cleanup failure after a create error only logged at DEBUG | medium → medium | confirmed | fixed `00f6e54`; item 3 (an `ErrBootstrapLeft` from `deleteSelfManaged` turned into a destroy warning) skipped: needs the resource Delete path (§4.8) |
| [5] | `rootSecrets` swallows a read error, `provider_secrets` stays empty | low | — | fixed `00f6e54` (same change as engine-robustness[3]) |
| [6] | `%w: %v` wrappers flatten error chains | low | — | partially fixed `e54fd55` (`waiter.go`, `installer.go`); `applier.go`, `mover.go`, `addons.go`, `bootstrap.go`, `info.go`, `kairos` and `isRetryableMoveError` open (§4.8) |
| [7] | Node-group topology import ignores the MachineDeployment list error | low | — | fixed `1e1a62b` |

### engine-robustness

| Item | Finding | Severity | Verdict | Status |
| --- | --- | --- | --- | --- |
| [0] | `KindCatalog.Resolve` picks the shortest kind: CAPD's `Dev*` wins over `Docker*` | high → high | confirmed | fixed `6caaf87` (kinds named after the provider first; Dev* CRDs in the fixture); the explicit `kind` override is §4.6 |
| [1] | `takeOverLive` dereferences nil when the re-read after a 409 fails | medium → low | confirmed | fixed `2978290` |
| [2] | `DynamicWaiter` loops ignore every non-NotFound error and burn the timeout | medium → medium | confirmed | fixed `e54fd55` (401/403 fail fast, last read error reported as `ReadFailed`) |
| [3] | `rootSecrets` swallows read errors after the pivot | medium → medium | confirmed | fixed `00f6e54` (3 attempts in 2 min, then a resumable failure at `moved`) |
| [4] | Workload admin kubeconfig at a fixed name-keyed temp path, never removed | medium → medium | partially (the same-name collision exists before the move too) | fixed `00f6e54` (`writeWorkloadKubeconfig`, private dir, removed with the run; kind removes its kubeconfig on Delete); namespace keying is §4.7 |
| [5] | Bootstrap cleanup after a failure runs on the exhausted context, reports only to stderr | medium → medium | partially | fixed `00f6e54` (`deleteBootstrap` on `context.WithoutCancel` + 2 min, events, `CleanupErr`) |
| [6] | Component customizations iterate Go maps into container args | low | — | fixed `09b93dd` |
| [7] | Four wait loops report their timeout as a plain error (`failed`, not `timed_out`) | low | — | fixed `e54fd55` (`MarkTimedOut`) |
| [8] | `pendingAddons` dereferences a nil list when the `HelmReleaseProxy` CRD is missing | low | — | fixed `e54fd55` |
| [9] | `DynamicApplier` rebuilds mapper, discovery and clients on every call | low | — | deferred to §4.4 |

### lifecycle-stability

| Item | Finding | Severity | Verdict | Status |
| --- | --- | --- | --- | --- |
| [0] | Read drops a self-managed cluster after a destroy that moved its objects to the bootstrap | high → high | confirmed | fixed `14fe93f` (Read keeps state with a warning when `MovedTo` is recorded) |
| [1] | Resumed self-managed deletion probes the workload API first | high → medium | confirmed | fixed `00f6e54` (`resumeDeleteFromBootstrap` decides on the checkpoint) |
| [2] | Unpinned provider versions resolve to GitHub "latest" on every init | medium → medium | confirmed | fixed `f6bcbf0` + `339de55` (`pinInstalledVersions`); passing the bootstrap's resolved versions to the workload init skipped (manager.go was off limits; §4.8). Not run live |
| [3] | Kind bootstrap kubeconfig in `os.TempDir()`, used without re-export | medium → medium | confirmed | fixed `14fe93f` (`KindBootstrapper.Kubeconfig`, `<user cache>/terraform-provider-capi/kind/`) |
| [4] | Kind node image derived from the workload `kubernetes_version` | medium → medium | confirmed | fixed `00f6e54`; the optional `management.bootstrap.kind.node_image` attribute is §4.8 |
| [5] | Import takeover silently skips managers at another API version | medium → low | partially | fixed `2978290` (second warning naming them; `TakeOverReport.Skipped`) |
| [6] | `on_failure = fail` deletes the bootstrap without deleting the Cluster | medium → medium | partially | fixed `00f6e54` (`releaseAppliedCluster`, bounded 5 min); the `on_failure` description still says "taints the resource" (§4.8) |
| [7] | A failed bootstrap deletion after the pivot is never retried; a stale kind cluster reused by name | low | — (confirmed by the fixer) | fixed `00f6e54` (kept for resume at `moved`; the reverse pivot replaces a stale bootstrap) |
| [8] | Redfish upload assumes a CD/DVD VirtualMedia member with `InsertMedia` | low | — | open, §4.8 |
| [9] | Checkpointed workload kubeconfig expires with its certificate | low | — | open, §4.8 |

### structure-conventions

| Item | Finding | Severity | Verdict | Status |
| --- | --- | --- | --- | --- |
| [0] | Create/Update lifecycle boilerplate duplicated across six resources | medium → low | partially (helpers already land fixes once) | step 1 (table-driven failed-update tests) pass 2; step 2 (helpers) §4.3 |
| [1] | `providerData` is an empty struct nobody reads; eleven `Configure` methods store it | medium → low | confirmed | pass 2 (`seams-and-cleanups`) |
| [2] | Acceptance workflow runs `TF_ACC=1` against a cluster CI never provisions | medium → low | confirmed | fixed `8df09ae` (`KUBE_CONFIG_PATH` gate, `workflow_dispatch`); the self-sufficient job is §4.5 |
| [3] | `action_helpers.go` holds thirteen stranded doc comments | medium → low | confirmed | fixed `ec9cdde`; revive's `exported` rule not enabled |
| [4] | 73 `*AttrTypes()` maps with no test tying them to the schema | medium → low | partially (52 were already tied by `Set` tests) | fixed `9bed777` (`TestAttrTypes_MatchSchemas`) |
| [5] | Core-kind GVK resolution duplicated nine times | low | — | pass 2 |
| [6] | `namespace/name` import-ID parsing copied into four `ImportState`s | low | — | pass 2 |
| [7] | `cluster_resource.go` (2,817 lines) mixes schema, validation, CRUD, connections; stranded comment | low | — | stranded comment and markers pass 2; the split is §4.3 |
| [8] | Ephemeral/action docs on the default template; bootstrap examples rendered nowhere | low | — | fixed `058b0d0` (`make generate` still to run) |
| [9] | Pre-release leftovers: changelog, goreleaser `-X`, copywrite note | low | — | goreleaser and copywrite fixed `46f24df`; the changelog is an open question (§5) |

### performance

| Item | Finding | Severity | Verdict | Status |
| --- | --- | --- | --- | --- |
| [0] | `capi_cluster` Read probes the workload cluster on every refresh, unbounded by its timeout | high → medium | partially (bounded at ~60 s by client-go, not unbounded; the re-check is design) | fixed `4816727` (`getCore` by fixed resource, mapper reset only on `NoMatch`); the optional `tflog.Warn` with elapsed time skipped |
| [1] | `KindCatalog` lists every provider CRD with full schemas on every operation, uncached | high → low | partially | step 1 resource side fixed `1e1a62b` (`clusterFacts.Catalog`, `caaphKinds`); the engine sub-items (reuse the loaded `rest.Config`, protobuf for the clientset) and step 2 (process cache) §4.4 |
| [2] | `capi_cluster` Read runs `clusterctl describe` on every refresh | medium → medium | partially (cost and state churn, not correctness) | steps 1 and 3 fixed `00f6e54` (one `ObjectClient`; absolute transition times); step 2 (`tree.Discovery` directly or an opt-in description) §4.4 |
| [3] | Every operation materialises a temp kubeconfig and re-runs discovery with a fresh mapper | medium → low | partially | step 1 fixed `4816727` (`Catalog` through the dynamic client); steps 2–3 (`RESTConfig` on `capi.Cluster`, per-provider cache) §4.4 |
| [4] | `GetClusterInfo` builds a clusterctl client just for endpoint/CA | low | — | fixed `00f6e54` |
| [5] | `status.description` re-rendered with relative durations | low | — | fixed `00f6e54` |
| [6] | Direct-mode node groups list the catalog two or three times per RPC | low | — (MHC half inaccurate: it listed once per RPC) | fixed `1e1a62b` |

### testing-ci

| Item | Finding | Severity | Verdict | Status |
| --- | --- | --- | --- | --- |
| [0] | Five dependent resources at 0 % CRUD/import coverage: they bypass `capi_object`'s client seam | high → medium | confirmed | step 1 (universal seam) pass 2 (`seams-and-cleanups`); step 2 (per-resource suites) §4.5 |
| [1] | Acceptance workflow runs with no management cluster, can never pass | high → medium | confirmed | option (b) fixed `8df09ae`; option (a) §4.5 |
| [2] | `capi_cluster` Create/Read/Delete and kubeconfig derivation untested at the resource level | medium → medium | partially (the fakes were importable: `clusterStub`) | fixed `14fe93f` (`cluster_read_test.go`: Read, Delete, `derivedKubeconfig`); Create still untested (§4.5) |
| [3] | Unit test resolves GitHub "latest" over the network | medium → medium | confirmed | fixed `09b93dd` (pinned URLs) |
| [4] | Move-retry test sleeps 15 s on a hardcoded backoff | medium → low | confirmed | fixed `00f6e54` (`Manager.retryBackoff`) |
| [5] | The engine clients that gate the pivot (`WaitForAddons`, pause/unpause) have no tests | medium → low | partially | waiter half fixed `e54fd55`; the applier seam skipped (§4.8) |
| [6] | Makefile `test` omits the `-race` CI runs with | low | — | fixed `46f24df` |
| [7] | Kind bootstrapper test talks to the host Docker daemon and asserts almost nothing | low | — | fixed `00f6e54` (`KIND_E2E=1` gate) |
| [8] | SDK Helm client used for bootstrap addons is 0 % covered | low | — | open, §4.8 |

## 4. Proposal

Each item: motivation, design, migration and compatibility, tests, effort
and risk. Suggested order is the order below, with §4.5 first if a second
audit is wanted before the refactors: it is the regression gate for §4.3
and §4.4.

### 4.1 Engine logging through a ctx-aware `capi.Logger` over tflog subsystems (`logging-diagnostics[1]`)

**Motivation.** The engine (`Manager`, both bootstrappers, `bmc`, `MediaBoot`,
`addons`) logs through ten `*log.Logger`s on `os.Stderr`, 126 `Printf` sites.
go-plugin forwards non-JSON stderr lines by prefix inference, and `[capi]`
or `[capi-tf]` match none of its `[INFO]`…`[ERROR]` cases, so every line
lands at DEBUG, unstructured, with no resource address, cluster name or
phase. `TF_LOG_PROVIDER=INFO` on a two-hour pivot shows nothing: no phase
transitions, no clusterctl init/move, no BMC boot attempts; two clusters
applying in parallel interleave indistinguishably. `last_operation` records
the outcome but not the progress.

**Design.**

- `internal/capi/log.go`: `type Logger interface { Debug(ctx, msg string,
  fields ...Field); Info(...); Warn(...) }` with `Field{Key string; Value any}`
  (or `map[string]any`), and `type nopLogger struct{}` as the default so the
  engine never nil-checks. Everything the engine logs already runs inside a
  ctx (every `Printf` site has one in scope or in its caller), so the method
  takes the ctx rather than the logger being bound per resource.
- `capi/engine_logger.go`: the one implementation, over
  `tflog.NewSubsystem(ctx, "engine", tflog.WithLevelFromEnv("TF_LOG_PROVIDER_CAPI_ENGINE"))`
  and `tflog.SubsystemInfo(ctx, "engine", msg, fields)`. Fields the resource
  side sets once per RPC with `tflog.SubsystemSetField`: `resource`
  (`capi_cluster.talos`), `cluster`, `namespace`; the engine adds `phase`,
  `bootstrap`, `attempt`, `provider`. Subsystems let a user turn the engine
  up to DEBUG without the framework's own DEBUG noise.
- Wiring: `NewManager(..., WithLogger(l))`; the bootstrappers, `bmc.New`,
  `MediaBoot`, `addons.NewInstaller` and `ISOFetcher` take a `Logger` where
  they take a `*log.Logger` today (`manager.go:155`, `coreos/bootstrapper.go:155`,
  `kairos/bootstrapper.go:144`, `bmc/bmc.go:143`, `bmc/mediaboot.go:169`,
  `addons/addons.go:63,178`, `capi/cluster_resource.go:1042`,
  `capi/hardware_resource.go:278`, `capi/kairos_bootstrap.go:29`). Each
  `Printf` becomes `Debug`/`Info`/`Warn`: the eight `"Warning: ..."` lines in
  `manager.go` map to `Warn`; phase advances, clusterctl init/upgrade/move,
  boot attempts, ISO build/serve/upload and addon installs to `Info`; the rest
  to `Debug`.
- Resource side: `tflog.Info` at the start of Update and Delete to match the
  existing Create line, and in the `OnPhase` callback
  (`cluster_resource.go`, `func(p capi.Phase) { phase = p }`) so phases are
  logged even before the Logger lands.
- The `Operation` events stay as they are; the Logger is for progress, the
  operation for the record. A `Warn` that is also an event is emitted once
  through a small helper so the two cannot drift.

Not recommended (per the verdict): an `io.Writer` adapter that feeds the
std loggers into `tflog.Debug`. It keeps DEBUG and needs a ctx the
once-per-Configure manager does not hold.

Interim step, independent of the above and small: build the std loggers
with `[INFO] [capi] ` / `[WARN] [capi] ` prefixes so go-plugin's inference
puts them at INFO/WARN today. Only worth doing if the Logger is more than a
release away.

**Migration and compatibility.** No schema or state change. Log output
changes shape (JSON fields instead of prefixed lines); nothing parses it.
The `hashicorp/go-hclog` dependency is already indirect through
terraform-plugin-log.

**Tests.** A `recordingLogger` in `internal/capi` (test file) replacing the
`bytes.Buffer` the manager tests use today; assertions that every phase
advance logs `Info` with `phase`, that a bootstrap delete failure logs `Warn`
and records the event, and that the nop logger is the default. On the
resource side, one test through the provider server with
`tflog` routed to a buffer (`tfsdklog.NewRootProviderLogger` with
`WithOutput`) asserting the `resource`/`cluster` fields and the Update/Delete
lines.

**Effort.** Large: ~130 call sites across six packages, mechanical but
touching every engine file; two to three days including tests.

**Risk.** Low on behaviour (logging only); medium on merge conflicts with
any concurrent engine work, so land it in one pass when the tree is quiet.
Log volume at INFO must stay readable: boot-attempt polling and wait loops
log at DEBUG.

### 4.2 `capi_cluster` input drift detection in Read (`schema-plan[3]`)

**Motivation.** `capi_cluster.Read` writes only `status` and `ref`;
`capi.ClusterResult` carries no input fields. An operator who edits
`spec.topology.version`, `controlPlane.replicas`, `spec.clusterNetwork` or a
topology variable out of band sees "No changes", and the next unrelated
apply re-applies the stale configured values with SSA `Force: true` and no
plan line: a silent control-plane rollback, which is exactly what the
rollout warning (`changedControlPlaneInputs`) was added to prevent, and it
cannot fire because it compares plan to state. `capi_machine_deployment`
(`drift`) and `capi_object` (`projectSubset`) already refresh inputs; the
import design spec lists this as its unimplemented Part 4.

**Design.** Mirror `machineDeploymentResource.drift`, not the import
readback: `ReadLiveCluster → Inputs` reads the ClusterClass and every
template and re-renders them (built to fail on any mismatch), far too heavy
and brittle for every refresh.

1. Engine: `ClusterResult` (or a new `LiveClusterInputs` returned beside it
   by `GetClusterInfo`, which now holds one `ObjectClient`) gains the cheap
   scalars read from the Cluster and the control-plane object:
   `KubernetesVersion` (`spec.topology.version`, else CP `spec.version`),
   `ControlPlaneReplicas` (`spec.topology.controlPlane.replicas`, else CP
   `spec.replicas`), `Network` (`spec.clusterNetwork` pods/services CIDRs,
   `serviceDomain`, `controlPlaneEndpoint`), `Variables`
   (`spec.topology.variables` as `map[string]any`). One extra GET for the
   control plane in direct mode; none in class mode.
2. Resource: `clusterResource.drift(ctx, data *clusterResourceModel, live)`
   called from Read after `setStatusWithFallback`, only when the Cluster was
   found and `status.phase == ready` (a resuming create's objects are not the
   truth yet). `kubernetes_version` and `control_plane.replicas` are
   overwritten when they differ. `network` and `variables` are overwritten
   only when `!sameInput(configured, live)` (`cluster_protection.go`: content
   comparison, so a tuple-vs-list difference does not plan) so configured
   spellings survive an equal value. A null configured `network` with live
   CAPI defaults stays null: compare only the keys the configuration set
   (`subsetEqual`).
3. Out of scope for this step: `machine_spec`, `infrastructure.spec`,
   `control_plane.spec`, `class.*`. They live on hash-named templates whose
   rotation is already a visible plan effect, and need the managed-fields
   projection the import spec describes.
4. Describe in the resource description which fields Read refreshes.

The control-plane rollout warning then fires for a drifted version or
replica count, which is the point.

**Migration and compatibility.** No schema change. Behaviour change: a
cluster edited out of band now plans an in-place update back to the
configuration; before, it planned nothing and the revert happened later
without a line. An imported cluster whose state was recorded from the live
object sees no difference.

**Tests.** Provider-server tests in `capi/cluster_read_test.go` with the
`clusterStub`: a live version/replica change plans an update and the rollout
warning; an equal-by-content network and variables value plans nothing; a
`null` configured network with CAPI defaults live plans nothing; phase
`moved` does not refresh. Engine: `TestManager_GetClusterInfo_Inputs` on the
fake object client for both direct and class shapes.

**Effort.** Large as a whole (engine type, Read, tests), two days; the
engine half is independent and small.

**Risk.** Medium: a false drift makes every plan dirty. The content
comparison and the `ready`-only gate are the guards; the talos example
(`.test`) plan after import is the acceptance check.

### 4.3 Shared Create/Update/Delete lifecycle helpers, and the `cluster_resource.go` split (`structure-conventions[0]` step 2, `[7]`)

**Motivation.** Six object resources (`capi_object`, `capi_hardware`,
`capi_machine_deployment`, `capi_machine_health_check`,
`capi_helm_chart_proxy`, `capi_cluster_resource_set`) repeat the same
~60-line Create/Update sequence: `startOperation` → `Timeouts.<Op>` →
`context.WithTimeout` → (Update: `takeOverAfterImport`, `defer
op.finishFailedUpdate`) → `apply` → `addTakeOverWarning` + `clearImportMarker`
→ `op.value` before `State.Set` → `keepPlannedObservations` after `State.Set`
→ `setIdentity`. Fixes inside the helpers land once; a fix to the sequence
needs six copies, and four of the six resources had no Update test at all
(pass 2 adds them). `cluster_resource.go` is 2,817 lines (920 of schema)
against 800–1,900 for the others; `cluster_resource_models.go` is 2,088.

**Design: helpers.** A new `capi/lifecycle.go` with generic functions,
landed only after the table-driven failed-update tests exist as the gate:

```go
type lifecycleModel interface {
    timeouts() timeouts.Value
    setLastOperation(types.Object)
}

func runCreate[M any](
    ctx context.Context,
    req resource.CreateRequest,
    resp *resource.CreateResponse,
    subject string,
    defaultTimeout time.Duration,
    data *M,                       // decoded from req.Plan by the caller
    apply func(ctx context.Context, data *M, diags *diag.Diagnostics),
    identity func(*M) any,
)

func runUpdate[M any](
    ctx context.Context,
    req resource.UpdateRequest,
    resp *resource.UpdateResponse,
    subject string,
    defaultTimeout time.Duration,
    data *M,
    apply func(ctx context.Context, data *M, req resource.UpdateRequest,
        takeOver *capi.TakeOverReport, diags *diag.Diagnostics),
    observations []string,
    identity func(*M) any,
)
```

The Update closure receives the request so hardware's prior-state
`deleteBMC`, the node group's `adoptImported` and CRS's prior model fit
inside it; the helper owns the operation, the timeout, the takeover marker,
`finishFailedUpdate`, `op.value`, `State.Set`, `keepPlannedObservations` and
identity. Delete gets a smaller `runDelete` (timeout + identity + the
common "already gone" handling). `capi_cluster` stays on its own path
(phases, resume, `plannedRef`, `provider_secrets`). Each resource's
Create/Update shrinks to the model, the subject, the closure and the
identity builder.

**Design: the split.** Along the existing section markers, no code change:

| New file | Content |
| --- | --- |
| `cluster_resource_schema.go` | `Schema`, `providerMapAttribute`, `addonsAttribute`, `providerNestedObject`, the bootstrap/coreos/kairos nested objects |
| `cluster_validation.go` | `ValidateConfig`, `validateClusterShape`, `validateManagementConnection`, `validateLifecycleConfig`, `validateManagementBootstrap`, `validateKairosBootstrap`, `validateAddonsModel` |
| `cluster_connection.go` | `managementKubeconfig`, `selfKubeconfig`, `derivedKubeconfig`, `externalConnection` (now in `cluster_management.go`) |
| `cluster_resource.go` | CRUD, `run`, `ModifyPlan`, private-state plumbing |
| `cluster_resource_types.go` | the `*AttrTypes()` maps out of `cluster_resource_models.go` |

Test files move with what they test. Section markers become one style.

**Migration and compatibility.** None user-visible. The helpers must
reproduce the ordering exactly: `op.value` before `State.Set`,
`keepPlannedObservations` after, `finishFailedUpdate` deferred before
`apply`. The split is a `git mv`-style change; do it in its own commit with
no edits so `git blame` follows.

**Tests.** The table-driven provider-server tests from pass 2 (for each of
the six: a failing client stub yields the prior state plus
`last_operation.outcome == "failed"`; a known planned `last_operation` comes
back as planned) are the regression gate, run unchanged before and after.
The existing `object_resource_test.go` and `machine_deployment_resource_test.go`
suites cover the success paths. No new tests for the split.

**Effort.** Helpers: large, one to two days once the gate exists. Split:
medium, half a day, but every other open change to `cluster_resource.go`
conflicts with it, so schedule it between other work.

**Risk.** Helpers medium (a subtle ordering regression shows as "inconsistent
result after apply" at apply time; the gate catches the failed-update and
planned-observation cases, §4.5 catches the rest). Split low.

### 4.4 Per-provider client/discovery cache and CRD catalog revalidation (`performance[1]` step 2, `performance[3]` steps 2–3, `performance[2]` step 2, `engine-robustness[9]`)

**Motivation.** Every dependent-resource RPC writes a temp kubeconfig,
parses it, builds a fresh dynamic client, discovery client and empty REST
mapper (≥ 2 discovery GETs), and lists every provider CRD with its OpenAPI
schema (≈ 2.4 MiB on kubeadm, more with CAPT/Talos/CAAPH). With Terraform's
parallelism of ten these land concurrently on the same API server. The
`DynamicApplier` repeats the pattern on every `Apply`/`Get`/`Pause`/`Unpause`
inside one create. `capi_cluster` Read still runs `clusterctl describe`
through a clusterctl client that re-reads the Cluster CRD for
`CheckCAPIContract`. Correctness is unaffected; the share of refresh latency
is unmeasured, so this is gated on a measurement.

**Design.**

1. `capi.Cluster` gains `RESTConfig *rest.Config`. `connectKubernetes` /
   `writeConnection` build it once from the in-memory `clientcmdapi.Config`
   (`clientcmd.NewDefaultClientConfig(cfg, &clientcmd.ConfigOverrides{}).ClientConfig()`);
   `NewObjectClient`, `WorkloadClient` and `CRDKindResolver.Kinds` use it when
   set and fall back to the file. The file stays for clusterctl
   (`installer.go`, `info.go`). The apiextensions clientset, where still used
   (the generator path), requests protobuf
   (`cfg.ContentType = "application/vnd.kubernetes.protobuf"`).
2. A per-provider-instance cache (`capi/client_cache.go`, held by the
   provider struct and handed to resources through `Configure` once
   `providerData` is reinstated with content) of `{dynamic.Interface,
   *restmapper.DeferredDiscoveryRESTMapper}` keyed by a fingerprint of the
   `rest.Config` (Host, CAData, CertData/KeyData/BearerToken, Impersonate;
   for `secrets` refs the root-secret fingerprint plus endpoint, with the
   derived certificate reused until near its TTL). A mutex guards the map;
   `resetMapper` stays per client and still resets on `NoMatch` only. The
   process is one `terraform` run, so there is no eviction beyond the TTL.
3. Catalog revalidation: `CRDKindResolver` caches the `KindCatalog` per
   fingerprint and revalidates per RPC with a metadata-only LIST
   (`k8s.io/client-go/metadata`, `PartialObjectMetadataList`, same label
   selector) comparing `(name, resourceVersion)`; the full CRDs are
   re-fetched only on a change, and the cache is cleared explicitly after
   `ClusterctlInstaller` Init/Upgrade/Delete, mirroring `resetMapper`.
4. `DynamicApplier` routes through the cached `ObjectClient`
   (`m.objects(cluster)`) instead of building its own clients and re-reading
   the Cluster CRD per call (`clusters()`).
5. Describe: build one controller-runtime client from the cached
   `rest.Config` and call `tree.Discovery` directly (already imported in
   `describe.go`), skipping `clusterctlclient.New` and `CheckCAPIContract`; or
   make `status.description` opt-in. The data source keeps describe.

**Migration and compatibility.** No schema change. A cached mapper can be
stale after a CRD is installed mid-run; `resetMapper` on `NoMatch` covers
it as today. A cached catalog is validated every RPC, so a provider upgrade
by another tool is seen on the next operation. Memory: one client per
distinct connection, small.

**Tests.** `countingResolver` and `fakeObjectClient(...).WithKindResolver`
already count CRD lists; add a test that two RPCs on the same connection
list metadata twice and full CRDs once, and that a changed resourceVersion
re-fetches. For the client cache, a test that two `objectClientFor` calls
with the same ref share the mapper and that a different CA does not. Before
starting: measure a plan of the talos example with `TF_LOG=TRACE`
request counts (or a counting transport) to confirm the CRD LIST and
discovery dominate; if object reads dominate instead, do only step 1 and 5.

**Effort.** Medium: steps 1 and 5 a day; steps 2–4 another day with tests.

**Risk.** Medium: shared clients across goroutines (Terraform runs resources
in parallel) must be safe; client-go's clients are, the memory mapper is
guarded. A fingerprint that misses a credential field would hand one
cluster's client to another: include every auth field of `rest.Config`, and
never key on attribute values.

### 4.5 Dependent-resource provider-server test suites, and a self-sufficient acceptance workflow with kind + CAPD (`testing-ci[0]` step 2, `testing-ci[1]` option (a), `testing-ci[2]`)

**Motivation.** Once the universal seam lands (pass 2), the five dependent
resources and the actions can be driven through the provider server with
the merging-SSA fake, as `capi_object` is. Their destructive paths (CRS
`prune` deleting previously applied objects on workload clusters,
HelmChartProxy `force_delete` stripping finalizers, the node-group delete
wait) currently ship on a green CI with 0 % coverage. The acceptance
workflow is `workflow_dispatch` only until it can stand up its own cluster.

**Design: suites.** One `<resource>_lifecycle_test.go` per resource, modelled
on `object_resource_test.go` and `cluster_read_test.go`, with
`fakeObjectClient` (`import_takeover_test.go`) and the kind fixtures:

- create then read plans no change (`planChange`/`wantCarried` from
  `observations_test.go`);
- Update returns exactly the planned observations, and a changed input
  returns the live status (after `status-observations` lands);
- Delete: CRS `prune` deletes the applied objects on the workload fake in
  reverse order and warns on `ErrNoKubeconfig`; HelmChartProxy `force_delete`
  strips finalizers only from orphaned releases and errors without the flag;
  node-group deletion waits for `status.replicas == 0` and a topology entry
  waits for the realised MD to vanish; `capi_object` Delete (0 % today);
- ImportState then plan is a no-op from the live object;
- `capi_cluster` Create for an external cluster through `clusterStub`
  (records `ref`, `status`, `last_operation`; the self-managed path stays
  with the engine tests).

Order: `capi_cluster_resource_set` (most destructive), `capi_helm_chart_proxy`,
`capi_machine_deployment`, `capi_hardware`, `capi_machine_health_check`,
the actions.

**Design: acceptance workflow.** `acctest.yaml` becomes self-sufficient:
`helm/kind-action` pinned by SHA with a kind config mounting
`/var/run/docker.sock` into the node (CAPD needs it), a pinned `clusterctl`,
`CLUSTER_TOPOLOGY=true clusterctl init --infrastructure docker`, wait for the
controller deployments, `export KUBE_CONFIG_PATH=$(kind get kubeconfig-path)`
(the gate `testAccPreCheck` already requires it), then `make testacc
TEST=./capi/` on the Terraform matrix. Add the CAPD-specific acceptance
tests the fake cannot reach: a direct docker/kubeadm `capi_cluster` with one
`capi_machine_deployment` and one `capi_machine_health_check`, import by ID
and by identity, destroy. Restore the `pull_request` trigger only once it
runs green three times; keep a `schedule:` run nightly either way. The
60-minute job timeout fits one CAPD cluster.

**Migration and compatibility.** None. CI minutes: one kind cluster per
matrix entry, ~15 minutes each.

**Tests.** This item is tests. The gate for the suites is coverage:
`go tool cover -func` on `capi/` with no `0.0%` Create/Update/Read/Delete/
ImportState line.

**Effort.** Suites: medium per resource, large in total (three to four
days). Workflow: medium, one day plus the runs to stabilise it.

**Risk.** Low for the suites. Medium for the workflow: CAPD on GitHub
runners is known to be flaky under load (docker-in-docker, image pulls);
pin the kind node image and `kindest/node` and retry the job once.

### 4.6 Optional explicit kind override for infrastructure, control-plane and node-group providers (`engine-robustness[0]` follow-up)

**Motivation.** `KindCatalog.Resolve` is a heuristic: kinds named after the
provider first (docker → `DockerCluster`, not CAPD's `DevCluster`), then the
shortest unique. It is right for every provider in the examples, but a
provider whose kinds do not all carry its name can flip (hetzner:
`HetznerBareMetalMachineTemplate` now beats `HCloudMachineTemplate`), a user
may want the non-prefixed kind (`DevCluster` for CAPD's in-memory backend),
and a future provider can add a kind that changes the answer under an
existing configuration.

**Design.** An optional `kind` string on `infrastructure`, `control_plane`,
and the node group's `infrastructure` and `bootstrap` objects (plus
`class.bootstrap`): when set, `Resolve` returns the CRD whose
`spec.names.kind` equals it among the provider's CRDs and errors if none
does; when unset, the heuristic. `RequiresReplace` on the cluster's
`infrastructure.kind` and `control_plane.kind` (the object kind cannot
change), in place on node groups (a template is re-rendered under a new hash
and the MD rolls, which is the existing behaviour for a spec change). The
resolved kind is recorded in private state (`templates` record for
templates; a new `kinds` record for the cluster objects) so that a later
heuristic change cannot re-render an existing cluster under another kind:
Read compares the recorded kind with what the heuristic now says and, when
they differ, keeps the recorded one and warns once naming the attribute to
set. Import records the live kind.

**Migration and compatibility.** Additive; existing states have no record
and keep the heuristic until their next apply records it. A v7 schema
bump is not needed (private state is unversioned by schema), but the
`templates` record's `v` increments.

**Tests.** `kinds_test.go`: explicit kind wins, unknown kind errors naming
the candidates; generator golden with `kind = "DevCluster"`; a Read test
that a recorded kind survives a heuristic flip with the warning; import
records the live kind.

**Effort.** Medium: a day.

**Risk.** Low. The recording changes nothing until the heuristic and the
record disagree.

### 4.7 Bootstrap artefacts keyed by namespace as well as name (`engine-robustness[4]` follow-up)

**Motivation.** The kind bootstrap cluster is named `<name>-bootstrap`
(`manager.go`), its kubeconfig
`<user cache>/terraform-provider-capi/kind/<name>-kubeconfig`, and the
checkpoint's `BootstrapRecord` carries the name. Two self-managed clusters
named `prod` in different namespaces (or two workspaces on one runner)
collide on the kind cluster before the move, and a resume or destroy of one
can find the other's bootstrap. The workload kubeconfig now lives in a
private temp dir, so it is out of this.

**Design.** Derive the bootstrap name from `<namespace>-<name>-bootstrap`
when the namespace is not `default` (kind names are DNS labels: lower-case,
≤ 63 characters, so hash the pair when the result is too long), carry it in
the checkpoint as today (`cp.Bootstrap.Name` is what a resume and a
destroy use; nothing re-derives it once recorded), key the kubeconfig
export by the same string, and have `foreignKind` compare the full name. The
CoreOS and Kairos bootstrappers are keyed by the machine, not the name, and
are unaffected. The reverse pivot at destroy creates `<same>-bootstrap` and
records it in `DeleteCheckpoint.MovedTo`.

**Migration and compatibility.** An unfinished create recorded under the old
name resumes under it (the checkpoint wins); a finished cluster has no
bootstrap. Only a cluster created before this change and destroyed after it
sees the new reverse-pivot name, which is fine. Document that the kind
cluster is named after namespace and name.

**Tests.** `TestManager_BootstrapName` (default namespace, another
namespace, a long pair); the checkpoint tests with a recorded name that
differs from the derived one; `foreignKind` with both.

**Effort.** Small to medium: half a day.

**Risk.** Low.

### 4.8 Smaller follow-ups the verdicts left open

Each is small; none needs a design. Grouped by where they live.

Resource side (`capi/`):

- `on_failure` description (`lifecycle-stability[6]`): replace "the apply
  fails, Terraform taints the resource, and the next apply replaces it" with
  the report's text: nothing is saved, the bootstrap is removed after the
  Cluster is deleted from it, a bootstrap that cannot be removed is a
  warning, the next apply creates from scratch.
- `objects.go` conflict message naming `force_conflicts`
  (`schema-plan[0]` step 3): pass the hint from the caller, or drop it for
  callers whose resource has no such attribute (`capi_hardware`).
- Update skips the workflow when the only diff is under
  `management.bootstrap` on a `ready` cluster (`schema-plan[2]` optional;
  the open "timeouts-only update" item).
- `management.bootstrap.kind = { node_image }` (`lifecycle-stability[4]`
  optional): create-only, wired through `managerFor` to
  `NewKindBootstrapperWithNodeImage`, for air-gapped registries. Remove
  `BootstrapOptions.KubernetesVersion` if nothing adopts it.
- `tflog.Warn` with elapsed time when the manages-itself probe fails
  (`performance[0]` optional).
- Interim logging items 1–2 (`logging-diagnostics[1]`) if §4.1 is far off.
- `.claude/CLAUDE.md` lines 2–3 and `.github/INSTRUCTIONS.md`,
  `.claude/DESIGN.md`, `README.md` still name `internal/provider/`; `make
  generate` for the nine schema files whose descriptions changed; the
  stale `talos-self-managed-workflow` guide template.

Engine (`internal/capi`):

- `deleteSelfManaged` returns an `ErrBootstrapLeft` the resource's Delete
  turns into a warning while still removing the resource
  (`logging-diagnostics[4]` item 3). Needs the resource Delete path, which
  is why it was skipped.
- The remaining `%w: %v` sites (`applier.go`, `mover.go`, `addons.go`,
  `bootstrap.go`, `info.go`, `kairos/bootstrapper.go`) and
  `isRetryableMoveError` checking `errors.Is(err, context.DeadlineExceeded)`,
  `net.Error.Timeout()`, `apierrors.IsServerTimeout/IsTooManyRequests` before
  its string fallback (`logging-diagnostics[6]`).
- Pass the bootstrap's resolved provider versions into the pivot's workload
  init (`lifecycle-stability[2]` optional) so the two inits cannot resolve
  different "latest" releases.
- Redact the Kairos `MediaBoot*` event ISO and `bmc.Image.URL` logs through
  the same helper (`logging-diagnostics[3]` optional).
- Checkpointed workload kubeconfig refresh (`lifecycle-stability[9]`): when
  `selfKubeconfig` succeeds through the checkpoint, re-read
  `<name>-kubeconfig` and write it back; warn when the certificate's
  `NotAfter` is within 30 days. Only matters for providers that create
  neither `<name>-ca` nor `<name>-talos`.
- BMC virtual-media capability probe in `validateCoreOSBootstrap`
  (`lifecycle-stability[8]`): fail before the ISO build naming the members
  and MediaTypes found; optionally allow `upload` with `serve` as a fallback
  on `ErrUnsupported`.
- Tests: the applier seam (`clientFor` on `DynamicApplier`;
  Pause/Unpause/Apply and the manager's Unpause-NotFound case,
  `testing-ci[5]`); an SDK-level `SDKHelmClient` test over
  `storage.Init(driver.NewMemory())` and a chart in `t.TempDir()`
  (`testing-ci[8]`); `capi_cluster` Create at the resource level (§4.5).
- Live checks the fixers asked for: a label change on a CAPT-provisioned
  Hardware (`590c379`: the fake SSA replaces slices wholesale, so real
  managedFields behaviour on the atomic `spec.interfaces` list is unproven);
  `pinInstalledVersions` with a `fetch_config.url` that embeds another tag
  (`f6bcbf0`); `KindBootstrapper.Kubeconfig` against a real kind
  (`KIND_E2E=1`); a `fail` create after the manifest on hardware
  (`releaseAppliedCluster` can take up to five minutes after the handover
  removed rufio).

## 5. Open questions for the owner

All nine were answered "approved as proposed" on 2026-11-10: the changelog
keeps its history until a first release; the `docker` resolution change
stays and §4.6 is implemented; Read errors on an unreachable management
cluster (the live-node warning stays as it is); the `providers_adopted`
format stays; the kind kubeconfig path stays; the five-minute
`releaseAppliedCluster` budget stays; the `control-plane` alias stays; the
bootstrap examples stay on the resource page; the §4.4 measurement was
waived (the cache does not depend on it, §1.5).

1. **Changelog shape** (`structure-conventions[9]`): the single
   `[Unreleased]` section carries breaking changes between schema versions
   that never shipped (v5 → v6 both unreleased). Cut a first release and
   collapse the breaking changes into "initial release", or keep the history
   until then?
2. **`docker` resolution change** (`6caaf87`): for hetzner-style providers the
   heuristic now prefers the provider-prefixed kind. Any live configuration
   on such a provider should be planned before upgrading; is §4.6 wanted
   before the next release so users can pin?
3. **Read now errors on an unreachable management cluster** (`14fe93f`): a
   plan with an expired kubeconfig fails on `capi_cluster` instead of
   printing "No changes", and an unpivoted live-node create warns on every
   plan. Acceptable, or should the live-node warning be softened?
4. **`providers_adopted` on-disk format** changed to `{v, keys}` (`87aca1b`);
   the legacy bare list is still read, but an older binary refuses the new
   form with "Unreadable checkpoint". Fine for a pre-release?
5. **Kind kubeconfig path** moved from `/tmp/kind-<name>-kubeconfig` to
   `~/.cache/terraform-provider-capi/kind/<name>-kubeconfig` (`14fe93f`).
   Anything outside the provider reading the old path?
6. **`releaseAppliedCluster` budget** (`00f6e54`): five minutes best effort on
   a `fail` create. Shorten for CI?
7. **`data.capi_provider_components.type`** accepts the `control-plane` alias
   in its validator because `providerTypeFromSchema` did. Keep the alias?
8. **Example rename** (`058b0d0`): the two bootstrap examples now render on
   the `capi_cluster` docs page (one is ~15 KB). Page or a guide?
9. **§4.4 gate**: who measures a talos-example plan's request mix before the
   cache work starts?
