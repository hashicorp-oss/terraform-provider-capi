# Cluster and Node Pools (v7) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Build design §12 steps 1–5: the two v6 bug fixes, the stack renderers, `capi_node_pool`, `capi_cluster` schema v7 and the scoped-token `ref`, so the talos example on `feat/talos-example-v7` plans against a real provider.

**Architecture:** The engine (`internal/capi`) gains a `Stack` interface with two implementations (`TinkerbellTalosStack`, already rendering the live class, and a new `DockerKubeadmStack`). A stack renders the cluster-owned objects; a pool renders its own worker class entry, templates, topology entry and machines. `capi_cluster` is rewritten in place to schema v7 (typed `stack`, intent-only state) and keeps v6's create/pivot/resume/delete engine. `capi_node_pool` is a new resource built from `capi_machine_deployment`'s topology code under its own field manager. `ref` carries a ServiceAccount token that every dependent connects with.

**Tech Stack:** Go 1.26, terraform-plugin-framework v1.19 (write-only attributes, `ResourceWithMoveState`), client-go dynamic client with server-side apply, Cluster API v1.14 (v1beta2 contract), CAPD for acceptance and proofs.

**Spec:** `docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md` (the design), with `docs/superpowers/specs/2026-12-03-cluster-and-node-pools-proofs.md` (the proofs) and `docs/superpowers/specs/2026-12-03-talos-example-v7-plan.md` (the example plan: build requirements B1–B5, rulings 1–15).

## Global Constraints

- Work on a new branch `feat/cluster-node-pools-build` from `feat/talos-example-v7`; never push; commit per task; no `Co-Authored-By`; check `git diff --cached` before each commit.
- Schema conventions of `.claude/CLAUDE.md` §1: nested attributes only, never blocks; no dynamic attribute inside a collection; the only dynamic attribute is `overrides` (design principle 2), so YAML values are strings.
- `machines` is Required or Optional, never Computed; `bmc.password_wo` is `WriteOnly` and re-sent when `credentials_version` changes (proofs §3).
- Intent-only state (design §6): `capi_cluster` stores configuration plus `id`, `endpoint`, `ca_certificate`, `phase`, `ref`, `provider_secrets`; `capi_node_pool` stores configuration plus `id`, `object_name`. No `status`, `conditions`, `manifest`, `last_operation` on either.
- Field managers: `capi_cluster` applies under `terraform-provider-capi`; a pool under `terraform-provider-capi/node-pool/<name>`.
- Kinds and API versions are discovered (`KindCatalog`), never hardcoded.
- No template rename on an existing cluster: recorded names are kept while the hash matches (`TemplateObject`, `Recorded`).
- `capi_cluster` never touches providers it was not given (`providers` absent on an imported cluster = no clusterctl call).
- Live talos: read-only `kubectl get` only; any write needs the owner's approval. Proof tests only against context `kind-capi-proof` (`checkProofContext`).
- `make fmt`; lint with `if ! rtk proxy golangci-lint run ./... ; then` (three known findings ignored); after any schema change, `.test` (`go install ./... && terraform validate`) with `GOBIN` in a scratch directory, never `~/go/bin`.
- `TestAttrTypes_MatchSchemas` registers every new `*AttrTypes()` map.

## Review Focus

1. **A machine moved between pools in one apply.** Terraform may run pool A's update (machine removed) after pool B's (machine added). Expected: the Hardware and its BMC Secret survive, owned by B. → Task 11 test `TestNodePool_DeleteSkipsHardwareAnotherPoolOwns`.
2. **The first v7 apply on a cluster whose worker entries only the cluster's manager owns** (talos, B1). Expected: the entries stay, the webhook is never asked to remove a used class. → Task 18 test `TestClusterApply_KeepsUnclaimedWorkerEntries`.
3. **A revoked token** (Secret deleted). Expected: every dependent fails with one error naming `<namespace>/<secret>` and saying to apply `capi_cluster` again, not a 401 per call. → Task 23 test `TestObjectClientFor_RevokedTokenNamesTheSecret`.
4. **Two clusters in one namespace on one management cluster.** Expected: their Roles, RoleBindings, ServiceAccounts and the CRD-read ClusterRole do not collide. → Task 22 test `TestTokenObjects_NamesAreClusterScoped`.
5. **The ephemeral kubeconfig before Cluster API has written `<name>-kubeconfig`.** Expected: an error naming the Secret and the cluster's phase, not a nil dereference. → Task 24 test `TestKubeconfigEphemeral_MissingSecretNamesIt`.

---

## Phase 1: the v6 bugs (design §12 step 1)

### Task 1: Delete Clusters with background propagation

**Files:**
- Modify: `internal/capi/applier.go:95-121` (`DynamicApplier.Delete`), `internal/capi/objects.go:395-410` (`ObjectClient.Delete`)
- Test: `internal/capi/applier_test.go`, `internal/capi/objects_test.go`

**Interfaces:** Produces: no signature change; both deletes send `PropagationPolicy: Background`.

- [ ] **Step 1: Write the failing tests** `TestDynamicApplier_DeleteUsesBackgroundPropagation` and `TestObjectClient_DeleteUsesBackgroundPropagation`: a `dynamicfake` reactor on `"delete"` records `action.(k8stesting.DeleteActionImpl).DeleteOptions.PropagationPolicy`; assert it equals `meta_v1.DeletePropagationBackground`.
- [ ] **Step 2: Run** `go test ./internal/capi -run 'DeleteUsesBackgroundPropagation'` — Expected: FAIL, got `Foreground`.
- [ ] **Step 3: Implement** — replace both `DeletePropagationForeground` with `DeletePropagationBackground`; fix the doc comment at `applier.go:95-99` (Cluster API orders its own deletion; foreground strands CAPD DockerMachines, proofs §6.1).
- [ ] **Step 4: Run** `go test ./internal/capi/...` — Expected: PASS.
- [ ] **Step 5: Commit** `fix: delete Clusters with background propagation`

### Task 2: A non-empty kubeadm default

**Files:**
- Modify: `internal/capi/generate.go:602` (`providerDefaults`)
- Modify: `internal/capi/testdata/golden/direct-docker-kubeadm.yaml`, `direct-legacy-v1beta1.yaml` (regenerated)
- Test: `internal/capi/generate_test.go` (`TestProviderDefaults`), new `internal/capi/kubeadm_default_proof_test.go`

- [ ] **Step 1: Write the failing test** — change `TestProviderDefaults`'s kubeadm expectation to
  `{"kubeadmConfigSpec": {"clusterConfiguration": {"apiServer": {"certSANs": ["localhost", "127.0.0.1", "0.0.0.0", "host.docker.internal"]}}}}` (CAPD quick-start's values).
- [ ] **Step 2: Run** `go test ./internal/capi -run TestProviderDefaults` — Expected: FAIL.
- [ ] **Step 3: Implement** the new default; regenerate goldens with `UPDATE_GOLDEN=1 go test ./internal/capi -run TestGenerate`.
- [ ] **Step 4: Write** `TestProof_KubeadmDefaultIsAccepted` (proof-gated, `checkProofContext`): render `direct-docker-kubeadm` and server-side-apply the KubeadmControlPlane with `DryRun: ["All"]`; assert no error. Run it with `CAPI_PROOF_KUBECONFIG` set — Expected: PASS (it fails today with `spec.kubeadmConfigSpec in body should have at least 1 properties`).
- [ ] **Step 5: Run** `go test ./internal/capi/...` — Expected: PASS. **Commit** `fix: render a kubeadmConfigSpec Cluster API v1.14 accepts`

---

## Phase 2: the stacks (design §12 step 2)

### Task 3: The Stack interface and the placeholder worker class

**Files:**
- Modify: `internal/capi/stack.go`, `internal/capi/stack_tinkerbell_talos.go`
- Test: `internal/capi/stack_tinkerbell_talos_test.go`

**Interfaces:**
- Produces (in `stack.go`):
  ```go
  const PlaceholderWorkerClass = "capi-placeholder"
  type PoolSpec struct {
      Class, Variant  string
      AllowDiscovered bool
      HealthCheck     HealthCheck
      Deletion        Deletion
  }
  type Stack interface {
      Options(c StackCluster, kinds *KindCatalog) (GenerateOptions, error) // includes the placeholder
      WorkerClass(c StackCluster, p PoolSpec) (WorkerClassSpec, error)
      PoolVariables(p PoolOverrides) ([]any, error) // topology entry variable overrides
  }
  type PoolOverrides struct{ TalosImage *TalosImage; ConfigPatches []string }
  ```
- `TinkerbellTalosPool` is replaced by `PoolSpec`.

- [ ] **Step 1: Write failing tests**
  - `TestTinkerbellTalosStack_RendersThePlaceholder`: `Options(...).Class.Workers` has exactly one key, `PlaceholderWorkerClass`, whose machine spec requires role `worker` and variant `capi-placeholder`.
  - Amend `TestTinkerbellTalosStack_RendersLiveClass`: the 10 live objects still match byte for byte; the extra rendered objects are exactly the placeholder's two templates and its ClusterClass entry.
  - `TestTinkerbellTalosStack_PoolVariables`: `{TalosImage: &img, ConfigPatches: ["a"]}` → `[{name: imageFactory, value: img.render()}, {name: workerStrategicPatches, value: ["a"]}]`; nil fields are left out.
- [ ] **Step 2: Run** `go test ./internal/capi -run TinkerbellTalosStack` — Expected: FAIL.
- [ ] **Step 3: Implement** the interface on `TinkerbellTalosStack`; the placeholder is `WorkerClass(c, PoolSpec{Class: PlaceholderWorkerClass, Variant: PlaceholderWorkerClass, HealthCheck: DefaultPoolHealthCheck(), Deletion: DefaultDeletion()})`. Update the `Options` doc comment (it is now applicable alone).
- [ ] **Step 4: Run** `go test ./internal/capi/...` — Expected: PASS. **Commit** `feat(engine): Stack interface and the placeholder worker class`

### Task 4: The install Task

**Files:**
- Create: `internal/capi/stack_install_task.go`
- Modify: `internal/capi/templates/tinkerbell-talos-install.yaml` (header: rendered by the provider, `${...}` filled by `renderInstallTask`; remove the "Until then nothing reads it" sentence)
- Test: `internal/capi/stack_install_task_test.go`

**Interfaces:**
- Produces: `type TinkerbellActions struct{ Repository, Tag string }`; field `TinkerbellTalosStack.Actions TinkerbellActions`; `func (s TinkerbellTalosStack) InstallTaskObject(c StackCluster) (unstructured.Unstructured, error)`.

- [ ] **Step 1: Write failing tests**
  - `TestInstallTask_FillsEveryVariable`: rendered object has `metadata.name == "<cluster>-install"` (or `s.InstallTask`), namespace, image fields carry `<repository>/<image>:<tag>`, and `KERNEL_ARGS` contains `talos.config={{ .metadata_url }}/nocloud/{{ .hardware.spec.instance.lookupID }}/user-data`; no `${` remains anywhere.
  - `TestInstallTask_MatchesLiveTalos`: with the talos fixture's actions values, the reboot action equals `{image: ghcr.io/jacobweinstock/waitdaemon:0.4.3, timeoutSeconds: 300, retries: 3, env.IMAGE: ghcr.io/jacobweinstock/waitdaemon:0.4.3, ...}` (adopted 2026-12-13).
  - `TestInstallTask_RefusesAnUnknownVariable`: a template containing `${other}` returns an error naming `other`.
- [ ] **Step 2: Run** `go test ./internal/capi -run InstallTask` — Expected: FAIL.
- [ ] **Step 3: Implement** with `//go:embed templates/tinkerbell-talos-install.yaml`; substitute exactly `name`, `namespace`, `actions_repository`, `actions_tag`, `talos_config_url` (`os.Expand` with an unknown-name error), then `yaml.Unmarshal`. Tinkerbell's own `{{ }}` stays verbatim.
- [ ] **Step 4: Run** — Expected: PASS. **Commit** `feat(engine): render the tinkerbell_talos install Task`

### Task 5: Machines: Hardware, BMC Secret, create-only network seed (B2)

**Files:**
- Create: `internal/capi/stack_machines.go`
- Test: `internal/capi/stack_machines_test.go`

**Interfaces:**
- Consumes: `HardwareObjects(namespace, clusterName string, m InventoryMachine, netboot HardwareNetboot)` (`inventory.go:133`).
- Produces:
  ```go
  type StackMachine struct {
      Name, MAC, IP, IPXEBinary, Disk, Arch, Variant, Role string // Role: "controlplane" | "worker"
      BMC *StackBMC
  }
  type StackBMC struct {
      Host string; Port int64; Protocol string // "redfish" | "intel_amt"
      InsecureTLS bool; BootMode, Username, Password string
  }
  type NetworkSeed struct {
      Prefix int64; Gateway string; Nameservers []string
      Routes []Route
  }
  type Route struct{ Destination, Gateway string }
  func MachineObjects(namespace, cluster string, m StackMachine, seed NetworkSeed, live *unstructured.Unstructured) ([]unstructured.Unstructured, error)
  ```

- [ ] **Step 1: Write failing tests**
  - `TestMachineObjects_NewHardwareCarriesTheSeed`: `live == nil` → the Hardware's network interface carries address `m.IP/prefix`, gateway, nameservers, and the routes; labels `tinkerbell.org/role` and `tinkerbell.org/variant`; a BMC Secret `<name>-bmc-auth` with username and password.
  - `TestMachineObjects_ExistingHardwareKeepsItsInterfaces` (B2): `live` with interfaces routing to `10.1.1.100/32` → the rendered Hardware has no `spec.networkInterfaces` (and no interfaces field of the live API version), so the apply never touches them.
  - `TestMachineObjects_IntelAMT`: `Protocol: "intel_amt"` renders the AMT provider options v6 rendered (copy the expectation from the v6 example's `hardware.tf` at `2708a42`).
  - `TestMachineObjects_NoPasswordNoSecretData`: `Password == ""` renders the Secret without `password`, so a write-only password not sent this apply is not blanked (the apply leaves the live key).
- [ ] **Step 2: Run** `go test ./internal/capi -run MachineObjects` — Expected: FAIL.
- [ ] **Step 3: Implement** by mapping onto `InventoryMachine` and `HardwareObjects` with `NetbootProvisioned` semantics as `capi_hardware` uses them (read `inventory.go` and `capi/hardware_resource.go` for the live-first rule).
- [ ] **Step 4: Run** — Expected: PASS. **Commit** `feat(engine): stack machines with a create-only network seed`

### Task 6: The Cilium CNI

**Files:**
- Create: `internal/capi/stack_cni.go`
- Test: `internal/capi/stack_cni_test.go`

**Interfaces:** Produces `type CiliumCNI struct{ Version, Repository, Values string }` (Values: YAML), field `TinkerbellTalosStack.CNI *CiliumCNI`, and `func (s TinkerbellTalosStack) CNIObject(c StackCluster) (*unstructured.Unstructured, error)` (nil when `CNI` is nil).

- [ ] **Step 1: Write failing tests**
  - `TestCiliumCNI_TalosValuesUnderTheUsers`: the HelmChartProxy `<cluster>-cilium` selects `cluster.x-k8s.io/cluster-name: <cluster>`, chart `cilium`, release `cilium` in `kube-system`, `options: {wait: true, timeout: 10m0s}`, and `valuesTemplate` decodes to the Talos values (`kubeProxyReplacement: true`, `k8sServiceHost: localhost`, `k8sServicePort: 7445`, `cgroup.autoMount.enabled: false`, `cgroup.hostRoot: /sys/fs/cgroup`, the two capability lists from `git show 2708a42:examples/talos-tinkerbell-cluster/cilium.tf`) merged by top-level key under the user's `Values`.
  - `TestCiliumCNI_NoReconcileStrategy`: the spec has no `reconcileStrategy` (CAAPH's webhook refuses this provider's `Continuous` on existing proxies; memory note talos-hcp-import-facts).
  - `TestCiliumCNI_RepositoryDefault`: empty `Repository` → `https://helm.cilium.io/`.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat(engine): Cilium as the tinkerbell_talos CNI`

### Task 7: The docker_kubeadm stack

**Files:**
- Create: `internal/capi/stack_docker_kubeadm.go`, golden `internal/capi/testdata/golden/stack-docker-kubeadm.yaml`
- Test: `internal/capi/stack_docker_kubeadm_test.go`, `internal/capi/stack_docker_kubeadm_proof_test.go`

**Interfaces:** Produces `type DockerKubeadmStack struct{ ControlPlane DockerKubeadmControlPlane }`, `type DockerKubeadmControlPlane struct{ Replicas int64; RolloutStrategy string; HealthCheck HealthCheck; Deletion Deletion }`, implementing `Stack` (`PoolVariables` returns nil).

- [ ] **Step 1: Write failing tests**
  - `TestDockerKubeadmStack_Golden`: `Options` rendered through `CatalogManifestGenerator.Render` matches the golden (ClusterClass with the placeholder, DockerClusterTemplate, KubeadmControlPlaneTemplate with Task 2's non-empty `kubeadmConfigSpec`, DockerMachineTemplates, KubeadmConfigTemplate).
  - `TestProof_DockerKubeadmStackIsAccepted` (proof-gated): server dry-run of every rendered object on `kind-capi-proof` — Expected: no error.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS; proof with `CAPI_PROOF_KUBECONFIG`). **Commit** `feat(engine): the docker_kubeadm stack`

---

## Phase 3: capi_node_pool (design §12 step 3)

### Task 8: Pool ownership hand-over (B1, design §10)

**Files:**
- Modify: `internal/capi/takeover.go`
- Test: `internal/capi/takeover_test.go`

**Interfaces:** Produces `func (c *ObjectClient) ReleaseEntry(ctx context.Context, gvk schema.GroupVersionKind, namespace, name, manager string, path fieldpath.Path) (bool, error)`: removes `path` from `manager`'s managedFields entry when another manager owns the same path; returns false (no change) otherwise. It is the explicit step that `ownManager` keeps takeover from doing.

- [ ] **Step 1: Write failing tests**
  - `TestReleaseEntry_DropsTheClusterManagerFromAPoolEntry`: a ClusterClass whose `spec.workers.machineDeployments[class=amd64]` is owned by `terraform-provider-capi` and `terraform-provider-capi/node-pool/amd64` → after `ReleaseEntry(..., "terraform-provider-capi", path)`, only the pool's manager owns it; other fields of `terraform-provider-capi` are unchanged.
  - `TestReleaseEntry_NeverOrphans`: the entry owned by `terraform-provider-capi` alone → returns false, managedFields unchanged.
- [ ] **Step 2–4:** run (FAIL), implement as a JSON patch with `resourceVersion` and the takeover's conflict retry (8 attempts), run (PASS). **Commit** `feat(engine): release a list entry another manager co-owns`

### Task 9: capi_node_pool schema, model, identity, validation

**Files:**
- Create: `capi/node_pool_resource.go` (type, `Metadata`, `Schema` v0, `ValidateConfig`, interface assertions), `capi/node_pool_models.go`, `capi/node_pool_types.go`
- Modify: `capi/provider.go` (register `NewNodePoolResource`), `capi/identity.go` (reuse `nodeGroupIdentitySchema`), `capi/attr_types_test.go`
- Test: `capi/node_pool_resource_test.go`

**Interfaces:**
- Produces: `nodePoolResourceModel` with tfsdk `id`, `cluster`, `name`, `class`, `variant`, `allow_discovered`, `machines`, `talos` (`{image, config_patches}`), `replicas`, `autoscaling` (`{min, max}`), `rollout` (`{strategy, max_surge, max_unavailable}`), `health_check`, `deletion`, `overrides`, `object_name`, `timeouts`; `machineAttribute()` and `bmcAttribute()` shared with Task 15 (in `capi/machines_schema.go`), `machineAttrTypes()`.
- Schema exactly as `docs/superpowers/proofs/talos-example-v7/schema_stub.go`'s `poolSchema` plus the design's rules: `cluster` uses Task 23's ref input attribute (until Task 23, the v6 `clusterRefInputAttribute`); `name`, `class` RequiresReplace; `class` defaults to `name` (ruling 3).

- [ ] **Step 1: Write failing tests**
  - `TestNodePoolSchema_StartsAndValidates`: the provider server starts with the resource (catches write-only/collection errors).
  - `TestNodePool_RefusesThePlaceholderName`: `class = "capi-placeholder"` → ValidateConfig error naming the attribute.
  - `TestNodePool_ReplicasAndAutoscalingExclusive`.
  - `TestAttrTypes_MatchSchemas` with the new maps registered.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). Run `.test`: `GOBIN=$SCRATCH/bin go install ./... && terraform validate`. **Commit** `feat: capi_node_pool schema`

### Task 10: Pool apply: class entry, templates, machines, topology entry

**Files:**
- Create: `capi/node_pool_render.go`, `capi/node_pool_apply.go`
- Test: `capi/node_pool_apply_test.go`

**Interfaces:**
- Consumes: `Stack.WorkerClass`, `Stack.PoolVariables` (Task 3), `MachineObjects` (Task 5), `ReleaseEntry` (Task 8), v6 `renderTopologyEntry`, `nodeGroupTemplates`, `readClusterFacts`.
- Produces: `func nodePoolFieldManager(name string) string` → `"terraform-provider-capi/node-pool/" + name`; in a new `internal/capi/stack_live.go`, `func StackFromLive(cluster, class, controlPlaneMachineTemplate *unstructured.Unstructured, kinds *KindCatalog) (Stack, StackCluster, error)`: the stack is chosen by the ClusterClass's infrastructure template kind (`Tinkerbell*` → `TinkerbellTalosStack`, `Docker*` → `DockerKubeadmStack`, anything else an error naming the kind); a talos stack takes `Addresses` from the control-plane machine template's `addressFromPool` and `InstallTask` from its `taskRef` (no annotation: the live talos class has none until its first v7 apply, and a pool imports before that); `func (r *nodePoolResource) apply(ctx, client *capi.ObjectClient, in nodePoolInputs, takeOver *capi.TakeOverReport) (objectName string, err error)`.
- A pool's `overrides` (RFC 7396, keys `machine_template`, `config_template`) merge last into its two templates (`capi.BuildSpec`).
- Order (design §5.3, create = reverse of delete): templates → ClusterClass worker class entry (a ClusterClass patch with one `spec.workers.machineDeployments` entry) → `ReleaseEntry` of `terraform-provider-capi` on that entry → Hardware and BMC Secrets → topology entry (with `PoolVariables` overrides and autoscaler annotations) → `ReleaseEntry` on the topology entry → wait for the MachineDeployment (`waitTopologyDeployment`).
- Every apply is unforced; with a takeover report, `conflictOnlyWithAppliers` retries with force (cluster-bootstrap's `terraform` manager).

- [ ] **Step 1: Write failing tests** (fake object client with the talos fixture's ClusterClass and Cluster, `fakeObjectClient(...).WithKindResolver`)
  - `TestNodePoolApply_OwnsOnlyItsEntries`: after apply, the class entry `amd64` and topology entry `amd64` are owned by `terraform-provider-capi/node-pool/amd64`; no other entry's owners changed.
  - `TestNodePoolApply_KeepsTheLiveTemplateNames`: recorded names `talos-workers-amd64-aa8364a9` are reused (no rename).
  - `TestNodePoolApply_OverridesReachTheTopologyEntry`: entry variables `imageFactory` and `workerStrategicPatches` equal `PoolVariables`.
  - `TestNodePoolApply_ReleasesTheClusterManager`: an entry co-owned with `terraform-provider-capi` ends owned by the pool alone.
  - `TestStackFromLive_TalosFixture`: the fixture yields a `TinkerbellTalosStack` with `Addresses.Name == "talos-nodes"`, `InstallTask == "talos-install"`; a `Foo*` infrastructure kind errors naming it.
  - `TestNodePoolApply_OverridesMergeLast`: `overrides = {machine_template = {spec = {template = {spec = {bootOptions = {bootMode = "iso"}}}}}}` changes only that key of the rendered template (and so its hash name).
- [ ] **Step 2–4:** run (FAIL), implement Create/Update/Read (Read refreshes only configuration-shaped inputs: replicas when not autoscaled, the entry's class, overrides; projected onto what the configuration set) on top of `runCreate`/`runUpdate` (`capi/lifecycle.go`) with no observations, run (PASS). **Commit** `feat: capi_node_pool apply`

### Task 11: Pool delete order and machine ownership

**Files:**
- Modify: `capi/node_pool_apply.go`
- Test: `capi/node_pool_delete_test.go`

- [ ] **Step 1: Write failing tests**
  - `TestNodePoolDelete_Order`: recorded call order is topology entry removal → `WaitForDeletion(MachineDeployment object_name)` → class entry removal → templates → Hardware/BMC Secrets.
  - `TestNodePool_DeleteSkipsHardwareAnotherPoolOwns` (Review Focus 1): a Hardware whose managedFields include `terraform-provider-capi/node-pool/b` is not deleted by pool `a`'s delete or by `a`'s update that dropped the machine; only `a`'s fields are released (`ReleaseEntry`-style subtract on the whole object).
  - `deleteViaServer` test that a delete with an unreachable cluster errors (never silently drops state).
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat: capi_node_pool delete order`

### Task 12: Pool import and takeover

**Files:**
- Create: `capi/node_pool_import.go`
- Test: `capi/node_pool_import_test.go`

**Interfaces:** ID `namespace/cluster/<entry>[@<context>]` (`parseNodeGroupImportID`); the model built records `class` from the entry, `variant`/`allow_discovered` from the worker template's hardware affinity, `machines` from the Hardware the affinity selects (no password, no `credentials_version`), `talos` from the entry's overrides, `replicas`/`autoscaling`, `rollout`, `timeouts` null; `markImported`.

- [ ] **Step 1: Write failing tests**
  - `TestNodePoolImport_TalosFixture`: importing `tinkerbell/talos/amd64-amd` from the fixture yields `class = "amd64_amd"`, `variant = "amd64-amd"`, `allow_discovered = false`, the fixture's machines; `amd64` yields `allow_discovered = true`.
  - `TestNodePoolImport_ThenUpdateTakesOver`: the first update applies with a takeover report and warns once naming manager `terraform`.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat: capi_node_pool import`

### Task 13: MoveState from capi_machine_deployment

**Files:**
- Create: `capi/node_pool_move.go`
- Test: `capi/node_pool_move_test.go`

**Interfaces:** `nodePoolResource` implements `resource.ResourceWithMoveState`; source type `capi_machine_deployment`, schema versions 1 and 2 (read `nodeGroupUpgraders`: the doc comment says 2, the schema says 1 — pin the real one in the test).

- [ ] **Step 1: Write failing test** `TestNodePoolMoveState_FromTopologyGroup`: a v1 topology-mode `capi_machine_deployment` state (cluster ref, name `amd64-amd`, class `amd64_amd`, replicas, autoscaling, rollout) moves to a pool state with the same identity and `object_name`, `machines` null (the next plan shows them added), private `import` marker set so the first update takes over `.../machine-deployment/<name>`'s entries (`ReleaseEntry`).
- [ ] **Step 2: Write failing test** `TestNodePoolMoveState_RefusesDirectMode`: a direct-mode group → diagnostic naming the remove-and-import path.
- [ ] **Step 3–4:** implement, run (PASS). **Commit** `feat: moved blocks from capi_machine_deployment to capi_node_pool`

### Task 14: A ref change that only rotates the token is record-only (B4)

**Files:**
- Modify: `capi/timeouts_only.go`
- Test: `capi/timeouts_only_test.go`

**Interfaces:** `timeoutsOnlyPlan` treats `cluster` as recordable when the planned `cluster.name` and `cluster.namespace` are known and equal to state, even with `token`, `endpoint` or `ca_certificate` unknown.

- [ ] **Step 1: Write failing test** `TestTimeoutsOnlyPlan_TokenRotationIsRecordOnly`: state ref `{name: talos, namespace: tinkerbell, token: "a"}`, plan ref with `token` unknown, everything else equal → plan is record-only, computed attributes carried over.
- [ ] **Step 2: Write failing test** `TestTimeoutsOnlyPlan_UnknownNameStillApplies`: `name` unknown → not record-only.
- [ ] **Step 3–4:** implement, run `go test ./capi -run TimeoutsOnly` (PASS). **Commit** `feat: record a rotated token without contacting the cluster`

---

## Phase 4: capi_cluster v7 (design §12 step 4)

### Task 15: Schema v7, model, refusal of older state

**Files:**
- Rewrite: `capi/cluster_resource_schema.go`, `capi/cluster_resource_models.go`, `capi/cluster_resource_types.go`
- Modify: `capi/cluster_resource_upgrade.go`, `capi/cluster_resource.go` (`UpgradeState`), `capi/attr_types_test.go`
- Delete: the v6-only model pieces (`classModel`, `inventoryModel`, `waitModel`, `statusModel`, `last_operation` use) once nothing references them
- Test: `capi/cluster_resource_schema_test.go`, `capi/cluster_resource_upgrade_test.go`

**Interfaces:**
- Produces `clusterResourceModel` (v7) with tfsdk: `id`, `name`, `namespace`, `kubernetes_version`, `stack` (`{tinkerbell_talos {talos {version, image, config_patches}, tinkerbell {address, actions}}, docker_kubeadm {}}`), `network` (`{endpoint, pods, services, nodes}`), `addresses` (`{pool, range}`), `cni` (`{cilium {version, repository, values}}`), `control_plane` (`{machines, replicas, rollout, health_check, deletion}`), `providers` (v6's six typed provider maps, ruling 4), `management` (`{cluster}`), `bootstrap` (`{on_failure, coreos {...}}`), `manifests`, `overrides` (Dynamic), `deletion_protection`, `timeouts`, `endpoint`, `ca_certificate`, `phase`, `ref`, `provider_secrets`. Shapes as the stub (`docs/superpowers/proofs/talos-example-v7/schema_stub.go` `clusterSchema`) except `providers`. Mutability per design §5.1.
- `upgradeV6JSON` and every earlier upgrader return the error: `capi_cluster %s/%s has schema-6 state; schema 7 renders a typed stack and cannot convert it. Remove it from state and import it: terraform state rm <address> && terraform import <address> %s/%s@<context>`.

- [ ] **Step 1: Write failing tests** `TestClusterSchemaV7_StartsAndValidates` (provider server start), `TestClusterUpgrade_V6Refuses` (message contains `terraform state rm` and the import ID), `TestAttrTypes_MatchSchemas`.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS); `.test` validate. **Commit** `feat!: capi_cluster schema 7`

### Task 16: Model to engine: stack options, machines, stack objects, seed-first pivot

**Files:**
- Modify: `capi/cluster_resource_models.go` (`buildCreateOptions`), `internal/capi/types.go` (`CreateClusterOptions`), `internal/capi/manager.go` (`CreateCluster`)
- Test: `capi/cluster_resource_models_test.go`, `internal/capi/manager_test.go`

**Interfaces:**
- Produces: `func stackFromModel(ctx context.Context, data *clusterResourceModel) (capi.Stack, capi.StackCluster, diag.Diagnostics)`; `CreateClusterOptions` gains `StackObjects [][]byte` (install Task, CNI proxy, the in-cluster IPAM pool; applied with and pruned like `ManagementManifests`) and `SeedMachine string`; control-plane machines become `Inventory`.
- `addresses.range = {start, end}` renders an `InClusterIPPool` `<cluster>-nodes` (`ipam.cluster.x-k8s.io`, kind from the catalog) with `addresses: ["<start>-<end>"]`, `prefix` and `gateway` from `network.nodes`, and the stack's `Addresses` names it; `addresses.pool` renders nothing.
- `overrides` (RFC 7396, keys `control_plane_template`, `machine_template`, `config_template`, `cluster_template`) merge last into the stack's templates (`capi.BuildSpec`), the placeholder's included.
- `management.cluster` (fleet mode) connects through that ref (Task 23; until then the v6 connection reader); absent = self-hosted. `docker_kubeadm` self-hosted creates through the kind bootstrapper; `bootstrap.coreos` is `tinkerbell_talos` only.
- Seed (ruling 5): the first control-plane machine by sorted name. With `SeedMachine` set, `CreateCluster` applies only the seed's machine objects before the move and the rest after it.

- [ ] **Step 1: Write failing tests**
  - `TestBuildCreateOptions_TalosExample`: from the example's planned values (copy from a stub plan JSON into `capi/testdata/v7/talos-plan.json`, values redacted where secret) → `Class.Workers` has the placeholder only, `TopologyVariables` equal the fixture's, 3 inventory machines, `StackObjects` = install Task (+ CNI when set).
  - `TestManager_CreateCluster_AppliesTheSeedFirst`: recorded applies show only the seed's Hardware before `move` and the other two after.
  - `TestStackObjects_AddressRangeRendersAPool` and `TestStackObjects_AddressPoolRendersNothing`.
  - `TestBuildCreateOptions_OverridesMergeLast`: a `control_plane_template` override changes only that key of the TalosControlPlaneTemplate.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat: capi_cluster renders through its stack`

### Task 17: Intent-only Read, data source growth

**Files:**
- Modify: `capi/cluster_resource.go` (`Read`, `ModifyPlan`), `capi/cluster_drift.go`, `capi/cluster_data_source.go`
- Delete: capi_cluster's use of `statusMovesOnUpdate`, `setStatusWithFallback`, `keepPlannedObservations`, `last_operation`
- Test: `capi/cluster_read_test.go`, `capi/cluster_data_source_test.go`

- [ ] **Step 1: Write failing tests**
  - `TestClusterRead_StoresNoObservation`: after Read on a cluster whose conditions changed, state equals the prior state except refreshed inputs.
  - `TestClusterRead_RefreshesInputsByContent`: a live `kubernetes_version` change shows in state; `network.nodes` is never refreshed (B2).
  - `TestClusterDataSource_ReportsConditionsMachinesPools`: conditions, description, each Machine's phase, each MachineDeployment's ready/desired replicas.
  - `TestClusterPlan_NoChangeIsEmpty` through the provider server: an apply then a plan with controller-written status changes → no diff.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat: capi_cluster keeps intent-only state`

### Task 18: The cluster's class apply keeps pool and unclaimed worker entries (B1)

**Files:**
- Create: `internal/capi/class_entries.go`
- Modify: the class apply path in `internal/capi/manager.go`
- Test: `internal/capi/class_entries_test.go`

**Interfaces:** `func KeptWorkerEntries(live *unstructured.Unstructured) ([]any, error)`: the live `spec.workers.machineDeployments` entries owned by `terraform-provider-capi` (exact manager) and by no `terraform-provider-capi/node-pool/*` manager; the cluster's ClusterClass apply includes them verbatim, never entries a pool owns (Update never writes a pool's entries, design §5.4).

- [ ] **Step 1: Write failing tests**
  - `TestClusterApply_KeepsUnclaimedWorkerEntries` (Review Focus 2): talos fixture ClusterClass with three entries owned only by `terraform-provider-capi` → the applied object contains the placeholder plus the three, byte-equal.
  - `TestClusterApply_LeavesPoolEntriesToPools`: an entry co-owned by `.../node-pool/amd64` is not in the applied object.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `fix: the first v7 apply keeps live worker classes`

### Task 19: Import as self-hosted into the typed stack (B5)

**Files:**
- Modify: `capi/cluster_import.go`, `internal/capi/adopt.go`, `internal/capi/adopt_class.go`
- Create: `internal/capi/adopt_stack.go`
- Test: `internal/capi/adopt_stack_test.go`, `capi/cluster_import_test.go`

**Interfaces:** `func (l *LiveCluster) TinkerbellTalosInputs(ctx context.Context, client *ObjectClient) (TinkerbellTalosStack, []StackMachine, error)` reads the five variables, the control-plane template (rollout, remediation), the class health check and deletion, the install Task's `actions` (repository/tag from its image fields), and the control planes' Hardware (no password, no seed). The re-render check covers the ClusterClass and templates only; the install Task and Hardware are not compared (B5, B2). An import always records no `management`, no `bootstrap`; `phase = ready`; the root credential is captured as `refreshRootCredential` does.

- [ ] **Step 1: Write failing tests**
  - `TestTinkerbellTalosInputs_LiveFixture`: from `testdata/live/talos/class.yaml` → version, image, patches count, `ipPool`, `RollingUpdate`, remediation disabled; re-rendering equals the live class except the placeholder (selectors `"*"`).
  - `TestClusterImport_IgnoresTaskDrift`: a live Task differing in its reboot action imports without error.
  - `TestClusterImport_FailsNamingTemplateKeys`: a live control-plane template with an extra key → error naming the template and key.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat: import a cluster into the tinkerbell_talos stack`

### Task 20: Validation moved into the provider

**Files:**
- Modify: `capi/cluster_validation.go`
- Test: `capi/cluster_validation_test.go`

- [ ] **Step 1: Write failing tests**, one per rule, asserting the attribute path in the diagnostic:
  - exactly one of `stack.tinkerbell_talos`, `stack.docker_kubeadm`;
  - `cni` required with `bootstrap` (ruling 1);
  - with `addresses.range`: every pinned `ip` inside it, `network.endpoint.host` outside it;
  - `bootstrap.coreos.machine.bmc` with credentials unless `boot.method = "manual"`;
  - `bootstrap.coreos.address != stack.tinkerbell_talos.tinkerbell.address`;
  - the bootstrap machine is not the seed (first control plane by sorted name; ruling 5);
  - `management` and `bootstrap` exclusive.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat: capi_cluster validates what the example used to`

### Task 21: Plan warnings for what intent-only state hides (B3, B5)

**Files:**
- Create: `capi/cluster_plan_warnings.go`
- Test: `capi/cluster_plan_warnings_test.go`

**Interfaces:** `func clusterPlanWarnings(ctx context.Context, client *capi.ObjectClient, rendered []unstructured.Unstructured, takeOver bool) diag.Diagnostics`, called from ModifyPlan when the cluster is reachable and an update is planned. One warning listing: objects to be created (placeholder, templates, token objects), ClusterClass fields that change (selectors), managers whose fields would be taken over, BMC Secrets whose password will be re-sent, and install Task fields owned by an Update manager (which the apply writes with force, B5).

- [ ] **Step 1: Write failing tests** `TestClusterPlanWarnings_TalosFirstApply` (fixture: lists the placeholder and its two templates, the `"*"` selectors, the token objects, manager `terraform` on the Secrets and topology entries) and `TestClusterPlanWarnings_NothingToSay` (rendered equals live → no warning).
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat: warn about object changes the plan cannot show`

---

## Phase 5: the scoped token (design §12 step 5)

### Task 22: Token objects

**Files:**
- Create: `internal/capi/token.go`
- Test: `internal/capi/token_test.go`, `internal/capi/token_proof_test.go`

**Interfaces:** `func TokenObjects(namespace, cluster string, stackKinds []schema.GroupVersionResource) []unstructured.Unstructured` → ServiceAccount `<cluster>-capi`, Secret `<cluster>-capi-token` (type `kubernetes.io/service-account-token`, annotation `kubernetes.io/service-account.name`, not listed in the SA's `secrets`), Role and RoleBinding `<cluster>-capi` (rules: proofs §4 list, Tinkerbell groups from the stack's kinds), ClusterRole and ClusterRoleBinding `capi-crd-read-<namespace>-<cluster>`; `func ReadToken(ctx, client *ObjectClient, namespace, cluster string) (token, caCert string, err error)` waits for the token controller to fill the Secret (bounded 2 min).

- [ ] **Step 1: Write failing tests** `TestTokenObjects_NamesAreClusterScoped` (Review Focus 4: two clusters in one namespace → disjoint names), `TestTokenObjects_RoleCoversTheStackKinds` (talos: `tinkerbell.org hardware`, `bmc.tinkerbell.org machines`, `tinkerbellmachinetemplates`, `talosconfigtemplates`, `ipam.cluster.x-k8s.io` read), `TestProof_TokenRunsAPool` (proof-gated: port of `TestProof_ScopedTokenRunsAPool` onto `TokenObjects`).
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat(engine): the cluster's scoped token`

### Task 23: ref = {name, namespace, endpoint, ca_certificate, token}

**Files:**
- Modify: `capi/cluster_ref.go`, `capi/cluster_ref_variants.go`, `capi/cluster_management.go` (`refValue`, `plannedRef`), `capi/cluster_resource.go` (create the token after the pivot / on the first update)
- Delete: the derived-certificate path (`connectionModel.derivesFor`, the derive branch of `connectionModel.open`, `selfKubeconfig`/`derivedKubeconfig` once Read uses the token or `provider_secrets` directly)
- Test: `capi/cluster_ref_test.go`, `capi/cluster_management_test.go`

**Interfaces:** `clusterRefAttrTypes()` → `name`, `namespace`, `endpoint`, `ca_certificate`, `token` (sensitive); `objectClientFor(ctx, ref types.Object)` builds a `rest.Config` from endpoint + CA + bearer token; `plannedRef` plans `name`, `namespace`, `endpoint`, `ca_certificate` known and `token` unknown only when the token does not exist yet (B4).

- [ ] **Step 1: Write failing tests** `TestPlannedRef_FirstApplyAfterImport` (token unknown, rest known), `TestObjectClientFor_UsesTheToken` (httptest API server sees `Authorization: Bearer <token>`), `TestObjectClientFor_RevokedTokenNamesTheSecret` (Review Focus 3: 401 → one diagnostic naming `<namespace>/<cluster>-capi-token` and "apply capi_cluster to recreate it").
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS); `.test` validate. **Commit** `feat!: ref carries a scoped token`

### Task 24: Ephemerals through the token

**Files:**
- Modify: `capi/kubeconfig_ephemeral.go`, `capi/cluster_secret_ephemeral.go`
- Test: `capi/kubeconfig_ephemeral_test.go`, `capi/cluster_secret_ephemeral_test.go`

- [ ] **Step 1: Write failing tests** `TestKubeconfigEphemeral_ReadsTheSecretThroughTheToken` (outputs `host`, `cluster_ca_certificate`, `client_certificate`, `client_key`, `token`, `kubeconfig` from `<name>-kubeconfig`), `TestKubeconfigEphemeral_MissingSecretNamesIt` (Review Focus 5), `TestClusterSecretEphemeral_ThroughTheToken`.
- [ ] **Step 2–4:** run (FAIL), implement, run (PASS). **Commit** `feat: ephemerals read through the scoped token`

### Task 25: End to end on CAPD

**Files:**
- Create: `capi/acceptance_v7_test.go` (`TestAccClusterAndPools`), `docs/superpowers/proofs/v7-capd/main.tf`
- Modify: `.github/workflows/acctest.yaml` only if the job needs a new env var

- [ ] **Step 1:** `TestAccClusterAndPools` (runs with `KUBE_CONFIG_PATH`). Test setup creates a ServiceAccount token on the management cluster with `TokenObjects` and passes it as `management = { cluster = { name, namespace, endpoint, ca_certificate, token } }`. The configuration: `capi_cluster` with `stack.docker_kubeadm`, two pools, `ephemeral.capi_kubeconfig` and a `helm_release` of a local chart. Steps: create; empty plan; remove one pool; a `moved` block from a `capi_machine_deployment` created by the previous provider release in a step of its own; destroy, which finishes (Task 1).
- [ ] **Step 2:** Run against `kind-capi-proof` — Expected: PASS, every intermediate plan empty where the test says so.
- [ ] **Step 3: Commit** `test: v7 end to end on CAPD`

### Task 26: The example against the real provider; docs

**Files:**
- Delete: `docs/superpowers/proofs/talos-example-v7/`
- Modify: `examples/talos-tinkerbell-cluster/README.md` (drop the "not built" notes and the stub), `.claude/CLAUDE.md` (v7 sections), `CHANGELOG.md` (`[Unreleased]`: ✨ capi_node_pool, stacks, token ref; ⚠️ schema 7, ref shape; 🐛 background delete, kubeadm default), `templates/` + `make generate`

- [ ] **Step 1:** With the provider built into `$SCRATCH/bin` and a dev override: in `examples/talos-tinkerbell-cluster`, `terraform validate` and `terraform test` — Expected: valid, 26 passed.
- [ ] **Step 2:** Read-only `terraform plan` against talos (`KUBE_CONFIG_PATH=~/.kube/config`, the owner's tfvars) — Expected: `4 to import, 0 to add, 4 to change, 0 to destroy`, the B3 warning listing the placeholder, token objects and takeovers; compare against the example plan doc §3 and record differences there. Delete the plan output (it holds machine configuration).
- [ ] **Step 3:** `make generate`, `make test`, lint gate — Expected: PASS. **Commit** `docs: v7`

The live talos apply is design §12 step 8 and needs the owner's approval; it is not part of this plan.
