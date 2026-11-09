# `capi_cluster` as the root: implementation plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Make `capi_cluster` the root of every configuration: providers, the ClusterClass and its templates fold back into it (schema v6), it owns its management manifests for life, and every other resource, data source, action and the ephemeral kubeconfig reaches a cluster through `capi_cluster.<x>.ref`.

**Architecture:** A `cluster` reference object (`{name, namespace, connection}`) replaces the provider block's management connection; each operation opens its own connection from it (kubeconfig content, kubeconfig file/context, or a credential derived from root secrets). The engine's ClusterClass generator returns, restored from `f763ccf` and extended with variables, patches and recorded template names so live names survive. `capi_provider`, `capi_cluster_class` and the three template resources are deleted.

**Tech Stack:** Go, terraform-plugin-framework (+ framework-timeouts, framework-validators), client-go dynamic client, clusterctl library, Cluster API v1beta2 contract.

**Spec:** `docs/superpowers/specs/2026-11-09-cluster-root-design.md` (read it first; §4.2 lists the calls this plan implements).

## Global Constraints

- Branch: `revert-single` (already checked out). Commit after every task; messages end with `Co-Authored-By: Claude <noreply@anthropic.com>`.
- `capi_cluster` schema `Version: 6`. Every older version upgrades to 6 by raw-JSON rewrite (`cluster_resource_upgrade.go` style: `map[string]json.RawMessage`, every attribute present, `nullJSON` when unset).
- Template object names: `<base>-<SpecHash({"template":{"spec": spec}})>` (8 hex, `capi.SpecHash`), unless a recorded name for that role has the same hash. Bases: infrastructure ClusterTemplate `<cluster>`; ControlPlaneTemplate and control-plane MachineTemplate `<cluster>-control-plane`; worker class `<cluster>-<class>` (MachineTemplate and ConfigTemplate); direct-mode node group `<cluster>-<md name>`.
- Template roles (keys of recorded names): `cluster`, `control-plane`, `control-plane-machine`, `worker/<class>/machine`, `worker/<class>/bootstrap`; node group: `machine`, `bootstrap`.
- Private-state keys: `templates` (capi_cluster and capi_machine_deployment: `{"v":1,"current":{role:{name,hash}},"retired":[{kind,api_version,name}]}`), `providers_adopted` (capi_cluster: JSON list of `"<type>/<name>"`). Existing keys `create`, `delete`, `import` unchanged.
- Import IDs keep their current formats with an optional connection suffix `@<context>`: split at the **first** `@` (Kubernetes names never contain one; contexts like `admin@talos` do). The kubeconfig file is `$KUBE_CONFIG_PATH`, else `~/.kube/config`, with `~` expanded. No suffix means that file's current context.
- No `schema.DynamicAttribute` inside a List/Map/Set nested attribute. After every schema change: `go install ./... && (cd .test && terraform validate)`.
- Default field manager `terraform-provider-capi` (`capi.DefaultFieldManager`); node-group entries keep `terraform-provider-capi/machine-deployment/<name>`.
- Formatting `make fmt`; lint gate `if ! rtk proxy golangci-lint run ./... ; then echo LINT FAILED; fi` (three pre-existing findings ignored, CLAUDE.md §5); tests `go test ./...`.
- Conventions (`.claude/CLAUDE.md` §5): identity set beside every `resp.State.Set` and at the top of every Read; `timeouts` on every resource; validators on attributes; models built outside configuration set `Timeouts: timeoutsNullValue()`.
- User-facing text never tells anyone to configure a connection "in the provider block" after Task 5.

## Review Focus

Cases the spec implies that no task's main tests exercise; each has its pinning test added to the owning task.

1. **Imported dynamic values vs HCL:** `class.variables`, `class.patches`, `class.workers` and `variables` read from live JSON must equal what canonical HCL produces (integers vs floats, empty list vs null, nested objects) or the first plan after import is not a no-op. Pinned in Task 11 (`TestClusterResource_ImportThenPlan_ClassDynamicRoundTrip`).
2. **A dependent planned in the same apply as a new `capi_cluster`:** its `cluster` ref is unknown; ValidateConfig/ModifyPlan must neither error nor contact a cluster. Pinned in Task 3 (`TestDependents_PlanWithUnknownClusterRef`).
3. **`ref` stability:** an in-place `capi_cluster` change (replicas, version) must plan `ref` as its prior value, not unknown, or every dependent shows a diff. Pinned in Task 2 (`TestClusterResource_ModifyPlan_RefKeptAcrossInPlaceChange`).
4. **Pruning identity of namespace-less manifests:** a namespaced object written without `metadata.namespace` is applied into `default`; removing it must delete `default/<name>`, and a manifest that only gained an explicit `namespace: default` must not be pruned. Pinned in Task 7 (`TestManifestIdentities_DefaultNamespace`).
5. **Hands-off providers:** an external management cluster with no `management.providers` (talos: CAPI Operator, no clusterctl inventory) must see zero installer calls, `Installed` included, on create, update, read, delete and import. Pinned in Task 6 (`TestClusterResource_ExternalWithoutProviders_NeverTouchesInventory`).

---

### Task 1: The `cluster` reference and opening a connection from it

**Files:**
- Create: `capi/cluster_ref.go`, `capi/cluster_ref_test.go`
- Modify: `capi/connection.go` (extract the kubeconfig/kubernetes logic out of `capiProviderModel.connect`)

**Interfaces:**
- Produces:
  - `type clusterRefModel struct { Name, Namespace types.String; Connection types.Object }` (tfsdk `name`, `namespace`, `connection`)
  - `type connectionModel struct { Kubeconfig types.String; Kubernetes types.Object; Endpoint types.String; Secrets types.Map }` (tfsdk `kubeconfig`, `kubernetes`, `endpoint`, `secrets`; `Secrets` is a map of strings keyed `<secret>/<key>` as `capi.ParseRootSecrets` reads)
  - `func clusterRefAttrTypes() map[string]attr.Type`, `func connectionAttrTypes() map[string]attr.Type`
  - `func clusterRefInputAttribute(desc string) schema.SingleNestedAttribute`: Required; `name` Required, `namespace` Optional (default `"default"` at use), `connection` Required + Sensitive with all four children Optional (`kubeconfig` Sensitive, `kubernetes` = `kubernetesConfigSchema()`, `endpoint`, `secrets` Sensitive `MapAttribute{ElementType: types.StringType}`); plan modifier `clusterRefRequiresReplace()`
  - `func clusterRefComputedAttribute(desc string) schema.SingleNestedAttribute`: same shape, all Computed, `connection` Sensitive
  - `func clusterRefRequiresReplace() planmodifier.Object`: replace only when the known `name` or `namespace` differs between state and plan; a `connection` change is in place
  - `func readClusterRef(ctx context.Context, v types.Object) (clusterRefModel, connectionModel, diag.Diagnostics)`: errors `"cluster reference is not known yet"` when `v` or its connection is unknown
  - `func connectKubernetes(ctx context.Context, kubeconfig types.String, kubernetes types.Object) (*managementConnection, error)`: today's precedence minus the environment fallback (content, then host+credentials, then `config_path(s)`+context overrides); `config_path` expands `~`
  - `func (c connectionModel) open(ctx context.Context, clusterName string, ttl time.Duration) (*managementConnection, func(), error)`: `kubeconfig`/`kubernetes` via `connectKubernetes`; else `secrets`+`endpoint` via `capi.ParseRootSecrets(clusterName, …)` and `capi.DeriveKubeconfig(root, endpoint, clusterName, ttl, time.Now())` written to a private temp file; else `errors.New("cluster.connection names no cluster: set kubeconfig, kubernetes, or endpoint and secrets")`. The returned cleanup removes any temp file and is never nil.
  - `func objectClientFor(ctx context.Context, ref types.Object) (*capi.ObjectClient, clusterRefModel, func(), diag.Diagnostics)`: `readClusterRef` → `open(ctx, name, time.Hour)` → `capi.NewObjectClient(conn.Cluster, capi.DefaultFieldManager)`
  - `func splitImportConnection(id string) (rest string, conn connectionModel, err error)`: implements the Global Constraints rule; `conn.Kubernetes` holds `config_path` (absolute) and `config_context` (null when no suffix); the other three fields are null

- [ ] **Step 1: Write the failing tests** in `capi/cluster_ref_test.go`:
  - `TestConnectionOpen_Kubeconfig`: `connectionModel{Kubeconfig: twoContextKubeconfig}` opens; the file's current context is used.
  - `TestConnectionOpen_KubernetesContext`: `config_path` to a temp copy of `twoContextKubeconfig` with `config_context = "second"` → the written kubeconfig's current context server is the second cluster's.
  - `TestConnectionOpen_DerivedFromSecrets`: secrets from `testClusterCA(t)` laid out as `<name>-ca/tls.crt`, `<name>-ca/tls.key`, `endpoint = "https://10.0.0.1:6443"` → `capi.ParseKubeconfig` of the file gives server `https://10.0.0.1:6443` and a client certificate signed by the test CA; calling cleanup removes the file.
  - `TestConnectionOpen_Nothing`: all null → error containing `names no cluster`.
  - `TestReadClusterRef_Unknown`: `types.ObjectUnknown(clusterRefAttrTypes())` → diagnostic `cluster reference is not known yet`.
  - `TestClusterRefRequiresReplace`: name change → `RequiresReplace`; connection-only change → not.
  - `TestSplitImportConnection`: table over `"tinkerbell/talos"` (no suffix, context null, rest unchanged), `"tinkerbell/talos@admin@talos"` (rest `tinkerbell/talos`, context `admin@talos`), `"TinkerbellHardware:tinkerbell/nuc@ctx"` (rest `TinkerbellHardware:tinkerbell/nuc`), with `KUBE_CONFIG_PATH` set via `t.Setenv` and unset (falls back to `$HOME/.kube/config` with `HOME` set by `t.Setenv`).
  Move `twoContextKubeconfig`/`testClusterCA` into a shared `_test.go` helper file if they are not already visible.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./capi -run 'TestConnectionOpen|TestReadClusterRef|TestClusterRefRequiresReplace|TestSplitImportConnection'` · Expected: compile errors (undefined).
- [ ] **Step 3: Implement** the Produces list. `capiProviderModel.connect` becomes a thin call to `connectKubernetes` followed by the environment fallback (kept until Task 5 so the build stays green).
- [ ] **Step 4: Run the tests and the package.** Run: `go test ./capi` · Expected: PASS (`TestProviderConnect` still passes).
- [ ] **Step 5: Commit.** `git add capi/cluster_ref.go capi/cluster_ref_test.go capi/connection.go capi/*_test.go && git commit -m "Cluster reference: open a management connection from {name, namespace, connection}"`

---

### Task 2: `capi_cluster` names its own management cluster and exports `ref` (schema v6 begins)

**Files:**
- Modify: `capi/cluster_resource.go` (schema, ValidateConfig, ModifyPlan, `run`, `managementKubeconfig`, `derivedKubeconfig` message), `capi/cluster_resource_models.go` (`managementModel`, attr types, `clusterResourceModel.Ref`), `capi/cluster_import.go` (`importedCluster`, `liveClusterFor`, ImportState ID), `capi/cluster_resource_upgrade.go` (`upgradeV4JSON` chains to new `upgradeV5JSON`), `capi/cluster_resource.go:1875` (`UpgradeState` gains `5:`)
- Test: `capi/cluster_resource_models_test.go`, `capi/cluster_resource_upgrade_test.go`, `capi/cluster_import_test.go`, `capi/bootstrap_validation_test.go` (version assertions `5` → `6`)

**Interfaces:**
- Consumes: Task 1 (`clusterRefInputAttribute`, `clusterRefComputedAttribute`, `connectKubernetes`, `connectionModel.open`, `splitImportConnection`).
- Produces:
  - `management` gains `kubeconfig` (String, Optional, Sensitive), `kubernetes` (`kubernetesConfigSchema()`), `cluster` (`clusterRefInputAttribute` but Optional and without the replace modifier), `uninstall` (Bool, Optional+Computed, default false). None RequiresReplace.
  - top-level `ref` = `clusterRefComputedAttribute(...)`; model field `Ref types.Object` tfsdk `ref`.
  - `func (r *clusterResource) externalConnection(ctx context.Context, data *clusterResourceModel) (*managementConnection, func(), error)`: from `management.kubeconfig` | `management.kubernetes` | `management.cluster.connection` (opened with `management.cluster.name`).
  - `func refValue(ctx context.Context, data *clusterResourceModel) (types.Object, diag.Diagnostics)`: external → connection copied from whichever management field is set (for `management.cluster`, its `connection` verbatim); self-managed with `status.phase == ready` → `{endpoint: status.endpoint, secrets: provider_secrets flattened}`; any other phase → `types.ObjectNull`.
  - `func upgradeV5JSON(raw []byte) ([]byte, error)`: adds `management.kubeconfig|kubernetes|cluster` = null, `management.uninstall` = false (only when `management` is non-null), `ref` = null. (Task 9 extends it.)
- Rules:
  - ValidateConfig: at most one of `management.kubeconfig|kubernetes|cluster`; none of them with `self_managed = true`; with `self_managed` known false exactly one is required (`"management cluster required: set management.kubeconfig, management.kubernetes or management.cluster, or management.self_managed = true"`). Drop today's rule 7 (providers only with self-managed); keep rule 8 (bootstrap only with self-managed).
  - `run`: the `!selfManaged` branch uses `externalConnection` instead of `r.pd.management`; `managementKubeconfig` likewise. Read with no usable connection in state (v5 state upgraded) keeps state and warns `"No management connection recorded for cluster <ns>/<name>; the next apply records the one in the configuration."`.
  - ModifyPlan: when state is non-null and the plan's `name`, `namespace` and the three management connection fields equal state's and `self_managed` is false, or `self_managed` is true and `status.phase` is `ready`, set plan `ref` to state `ref`; otherwise leave it unknown. Every Create/Update/Read/ImportState stores `refValue`.
  - Import: `ImportState` runs `splitImportConnection(req.ID)`; the rest keeps `[namespace/]name` (still rejecting `:`); the connection is written to `management.kubernetes` and used by `importedCluster`/`liveClusterFor` (replace their `pd` parameter with a `connectionModel`).
  - Error text at `derivedKubeconfig` (`cluster_resource.go:1769`) becomes `"…; import it through its kubeconfig with an @<context> import ID"`.

- [ ] **Step 1: Write the failing tests:**
  - `TestClusterResource_Schema_V6Shape` (rename of `_V5Shape`): `Version == 6`; `management` has `kubeconfig`, `kubernetes`, `cluster`, `uninstall`; top-level `ref` is Computed with Sensitive `connection`.
  - `TestClusterResource_ValidateConfig_ManagementConnection`: table — none + `self_managed=false` → error text above; `kubeconfig`+`kubernetes` → error; `kubernetes` + `self_managed=true` → error; `cluster` alone → ok; `self_managed=true` alone → ok; `providers` with `kubernetes` → ok.
  - `TestClusterResource_ModifyPlan_RefKeptAcrossInPlaceChange` (Review Focus 3): state and plan differ only in `control_plane.replicas` → planned `ref` equals state `ref`; differ in `management.kubernetes.config_context` → planned `ref` unknown.
  - `TestRefValue`: external via `management.cluster` copies that ref's connection; self-managed `ready` with `provider_secrets` and `status.endpoint` → endpoint + flattened secrets; self-managed `paused` → null.
  - `TestUpgradeState_V5ToV6`: a v5 JSON with `management = {self_managed=false, providers=null, bootstrap=null}` decodes under the v6 schema with the new fields null/false and `ref` null; and `TestClusterResource_UpgradeState` loops `0..5`.
  - `TestClusterResource_ImportState_ConnectionSuffix`: `importViaServer` with ID `tinkerbell/talos@admin@talos` and `KUBE_CONFIG_PATH` set → state `management.kubernetes.config_context == "admin@talos"`, `config_path` absolute; the stubbed `importedCluster` received that connection.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./capi -run 'V6Shape|ManagementConnection|RefKept|TestRefValue|V5ToV6|UpgradeState$|ConnectionSuffix'` · Expected: FAIL.
- [ ] **Step 3: Implement** the Produces list and Rules.
- [ ] **Step 4: Run the package, then `.test`.** Run: `go test ./capi ./internal/capi && go install ./... && (cd .test && terraform validate)` · Expected: PASS; validate succeeds once `.test` sets `management.kubernetes` (update `.test` HCL as needed; it is gitignored).
- [ ] **Step 5: Commit.** `git commit -am "capi_cluster v6: management.kubeconfig/kubernetes/cluster/uninstall and an exported ref"`

---

### Task 3: Dependents take `cluster = capi_cluster.<x>.ref`

**Files:**
- Modify: `capi/object_resource.go`, `capi/helm_chart_proxy_resource.go`, `capi/cluster_resource_set_resource.go`, `capi/machine_deployment_resource.go` + `capi/machine_deployment_render.go`, `capi/machine_health_check_resource.go`, `capi/hardware_resource.go`, `capi/kubeconfig_ephemeral.go`, `capi/cluster_data_source.go`, `capi/action_helpers.go`, `capi/pause_action.go`, `capi/remediate_machine_action.go`, `capi/rollout_restart_action.go`, `capi/move_action.go`, `capi/object_engine.go` (`objectClient` callers), `capi/identity.go` (nothing structural; import IDs gain the suffix)
- Create: `capi/cluster_ref_upgrade.go` (shared raw-JSON upgrader)
- Test: each resource's `_test.go`, `capi/cluster_ref_test.go` (Review Focus 2)

**Interfaces:**
- Consumes: Task 1 (`clusterRefInputAttribute`, `objectClientFor`, `readClusterRef`, `splitImportConnection`, `connectionModel.open`).
- Produces:
  - `func upgradeClusterNameToRefJSON(raw []byte) ([]byte, error)`: rewrites a string `cluster` (or null) into `{"name": <string|null>, "namespace": <state "namespace" or null>, "connection": null}`; for `capi_object` (no prior `cluster`) adds `cluster = null`. Each resource below gets `Version: 1` and `UpgradeState` `0: rawJSONUpgrader(0, upgradeClusterNameToRefJSON)`.
  - Read in every dependent: a state whose `cluster.connection` is null (upgraded) keeps state and warns `"No connection recorded for <resource> <id>; the next apply records it."`
- Per resource (the attribute is always `cluster = clusterRefInputAttribute(...)`; every `r.pd.objectClient(ctx)` becomes `objectClientFor(ctx, data.Cluster)` with `defer cleanup()`):
  - `capi_object`: new Required `cluster`. Nothing else changes.
  - `capi_helm_chart_proxy`, `capi_cluster_resource_set`: `cluster` becomes Required (connection + the one-cluster selector from `cluster.name`); `cluster_selector` stays Optional and, when set, replaces the name selector (the ref then supplies only the connection). Remove the "exclusive" error; ValidateConfig no longer requires "exactly one". `WorkloadClient` calls are unchanged.
  - `capi_machine_deployment`, `capi_machine_health_check`: `namespace` becomes Computed (= `cluster.namespace`, default `"default"`); every use of the cluster name reads `cluster.name`. MD identity stays `ns/cluster/name` from those values.
  - `capi_hardware`: `cluster` Required; the `cluster.x-k8s.io/cluster-name` label value is `cluster.name`; `namespace` stays its own attribute (Hardware may live elsewhere than the Cluster).
  - ephemeral `capi_kubeconfig`: replace `cluster`, `namespace`, `secrets`, `endpoint` with `cluster` (ref). Open: connection has `secrets` → derive for `cluster.name` (today's derive path, `ttl` default 8h); otherwise read Secret `<name>-kubeconfig` in `cluster.namespace` through `connection.open`.
  - data `capi_cluster`: replace `name`, `namespace` with `cluster` (ref); computed outputs unchanged.
  - actions: `capi_pause`/`capi_resume` replace `cluster`+`namespace` with `cluster` (ref); `capi_remediate_machine` and `capi_rollout_restart` gain Required `cluster` (ref) and take `namespace` from it; `capi_move` replaces `from_kubeconfig` with Required `cluster` (ref) as the source (`to_kubeconfig` unchanged). Action schemas carry no `Sensitive` flags (framework action schema); use a variant `clusterRefActionAttribute(desc string)` built in `cluster_ref.go`.
  - Every `ImportState` here runs `splitImportConnection(req.ID)` first and writes the connection into `cluster.connection` (with `cluster.name` from the live object/ID, `cluster.namespace` from the ID).
  - `actionBase.pd` and every `pd` field stay for now (Task 5 removes them).

- [ ] **Step 1: Write the failing tests:**
  - `TestUpgradeClusterNameToRefJSON`: `{"cluster":"talos","namespace":"tinkerbell",…}` → `cluster == {"name":"talos","namespace":"tinkerbell","connection":null}`; absent → `null` object.
  - Per resource schema test (extend the existing `*_Schema` tests): `cluster` is a SingleNestedAttribute with `connection` Sensitive (actions: not Sensitive); MD/MHC `namespace` Computed.
  - `TestDependents_PlanWithUnknownClusterRef` (Review Focus 2): for each of the six resources, run ValidateConfig and (where implemented) ModifyPlan through `providerserver.NewProtocol6WithError(New("test")())` with `cluster` unknown → no error diagnostics and no network access (no connection is opened: assert by setting `KUBE_CONFIG_PATH` to a nonexistent file).
  - `TestHelmChartProxy_SelectorFromRef`: `cluster.name = "a"`, no selector → `spec.clusterSelector.matchLabels == {"cluster.x-k8s.io/cluster-name": "a"}`; with `cluster_selector = {env = "prod"}` → `{env: prod}`.
  - `TestKubeconfigEphemeral_DerivedFromRef`: ref with secrets+endpoint → derived kubeconfig, server = endpoint (adapt `TestKubeconfigEphemeral_DerivedOutlastsTheRun`).
  - `TestMachineDeployment_ImportWithConnectionSuffix`: `tinkerbell/talos/general@admin@talos` → `cluster.name == "talos"`, `cluster.connection.kubernetes.config_context == "admin@talos"`.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./capi` · Expected: FAIL (compile errors first).
- [ ] **Step 3: Implement** per resource as listed.
- [ ] **Step 4: Run the package and `.test`.** Run: `go test ./capi && go install ./... && (cd .test && terraform validate)` · Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -am "Dependents build from capi_cluster: cluster = <ref> on resources, data source, ephemeral and actions"`

---

### Task 4: Remove `capi_provider`, `capi_cluster_class` and the template resources

**Files:**
- Delete: `capi/provider_resource.go`, `capi/provider_resource_test.go`, `capi/cluster_class_resource.go`, `capi/cluster_class_resource_test.go`, `capi/template_resource.go`, `capi/template_resource_test.go`, `examples/resources/{capi_provider,capi_cluster_class,capi_machine_template,capi_control_plane_template,capi_bootstrap_template}/`
- Create: `capi/template_ref.go` (survivors), `capi/provider_adoption.go` (survivors for Task 6)
- Modify: `capi/provider.go` (registrations), `capi/identity_test.go`, `capi/cluster_resource_test.go` (acceptance HCL), `capi/cluster_import_test.go`, `internal/capi/objects_test.go` (`TestKindCatalog_ProvidersAndByKind` keeps the `ByKind` half), doc strings listed below

**Interfaces:**
- Produces (moved verbatim, same names): in `capi/template_ref.go`: `templateRefModel`, `templateRefAttrTypes()`, `templateRefValue()`, `templateRefSchema()`, `templateRefOptional()`, `templateSpec()`. In `capi/provider_adoption.go`: `type providerInstaller interface { Init; Upgrade; Uninstall; Installed }` (same methods as `provider_resource.go:49`), and the test double `fakeInstaller` moves to `capi/provider_adoption_test.go`.
- `classRefModel`/`classRefAttrTypes()` move into `capi/cluster_resource_models.go` (still used by the v5 `class` until Task 9).
- `internal/capi/references.go` keeps everything (`TemplateReferences` is used by Tasks 9 and 10).
- Doc strings that name removed resources: `cluster_resource.go:97,205,208,218,1009`, `machine_deployment_resource.go:261`, `provider_components_data_source.go:75`, `cluster_resource_upgrade.go:161` — reword to name `capi_cluster.class` / `management.providers`.

- [ ] **Step 1: Update the tests that enumerate resources** (`TestProvider_Resources` if present, `identity_test.go:36-45` schema list) to the reduced set: `capi_cluster`, `capi_object`, `capi_machine_deployment`, `capi_machine_health_check`, `capi_helm_chart_proxy`, `capi_cluster_resource_set`, `capi_hardware`.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./capi -run 'Identity|Resources'` · Expected: FAIL (removed resources still registered).
- [ ] **Step 3: Delete, move survivors, fix references.**
- [ ] **Step 4: Run everything.** Run: `go build ./... && go test ./... && go install ./... && (cd .test && terraform validate)` · Expected: PASS (`.test` must not use removed resources; drop them there).
- [ ] **Step 5: Commit.** `git add -A capi examples internal && git commit -m "Remove capi_provider, capi_cluster_class and the template resources"`

---

### Task 5: The provider block names no cluster

**Files:**
- Modify: `capi/provider.go` (empty schema, `capiProviderModel` removed, Configure passes a `*providerData{}` with no model), `capi/connection.go` (delete `providerData.management/managementOrDiag/connect/writeConnection`'s environment fallback and `errNoManagementConnection`; keep `managementConnection`, `connectKubernetes`, `writeConnection`), `capi/object_engine.go` (delete `providerData.objectClient`), every file still holding an unused `pd` (`go vet` will list them), `capi/provider_test.go`, `capi/connection_test.go`
- Grep gate: `grep -rn 'provider block' capi/ internal/` must only match comments describing the old layout in upgrade code.

**Interfaces:**
- Produces: `type providerData struct{}` (kept as the Configure payload so resources keep their Configure shape) — or remove Configure entirely from resources that only stored `pd`; choose one consistently and state it in the commit message.

- [ ] **Step 1: Write the failing test** `TestProviderSchema_NoConnection` (replaces `TestProviderSchema_ManagementConnection`): the provider schema has zero attributes.
- [ ] **Step 2: Run it to see it fail.** Run: `go test ./capi -run TestProviderSchema` · Expected: FAIL.
- [ ] **Step 3: Implement**; rewrite remaining user-facing strings (list in Task 3's map: `cluster_data_source.go:82`, `kubeconfig_ephemeral.go:68,88,195`, `move_action.go:50,54`, …) to name `cluster` / `management`.
- [ ] **Step 4: Run.** Run: `go vet ./... && go test ./... && go install ./... && (cd .test && terraform validate)` · Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -am "Provider block: no management connection"`

---

### Task 6: Providers on any management cluster, hands off when absent

**Files:**
- Modify: `capi/cluster_resource.go` (`run`, `Delete`, `ModifyPlan` warnings, `clusterResource` gains `installer providerInstaller` defaulting to `capi.NewClusterctlInstaller("")`), `capi/provider_lifecycle.go` (`providerChanges` unchanged; new helpers), `capi/provider_adoption.go`, `internal/capi/types.go` (`CreateClusterOptions.InitNoDefaults bool`; `DeleteClusterOptions.UninstallProviders bool` → `UninstallSet ProviderSet`), `internal/capi/manager.go` (`reconcileProviders` passes `NoDefaults: opts.InitNoDefaults`; delete path uninstalls exactly `UninstallSet` when non-empty instead of `All: true`)
- Test: `capi/provider_adoption_test.go`, `capi/cluster_resource_models_test.go`, `internal/capi/manager_test.go`

**Interfaces:**
- Consumes: Task 2 (`externalConnection`), Task 4 (`providerInstaller`, `fakeInstaller`).
- Produces:
  - `const privateKeyProvidersAdopted = "providers_adopted"`; `func loadAdoptedProviders(ctx context.Context, r privateReader) (map[string]bool, diag.Diagnostics)`; `func saveAdoptedProviders(ctx context.Context, w privateWriter, keys map[string]bool) diag.Diagnostics` (keys `"<type>/<name>"`).
  - `func externalProviderPlan(ctx context.Context, state, plan *clusterResourceModel) (skipInit bool, upgrade []capi.ProviderKey, removedWarnings []string, diags diag.Diagnostics)`: no entries in plan → `skipInit = true` and nothing else; otherwise `providerChanges` with `removed` discarded into warnings.
- Rules (external = `self_managed` false):
  - No `management.providers` entries: `SkipInit = true`; `installer.Installed` is never called; Delete never uninstalls.
  - Entries present, on create or when entries were added: before the first `Init`, call `Installed` once and record every listed provider already installed as adopted; `Init` with `InitNoDefaults = true`; `upgrade` as today.
  - An entry removed (any map): no `clusterctl delete`; ModifyPlan warns `"Provider <type>/<name> left installed: capi_cluster never removes providers from a management cluster it does not own."`
  - Destroy: `management.uninstall = true` → `UninstallSet` = state's listed providers minus adopted; otherwise empty.
  - Self-managed behaviour is unchanged (removal deletes, as v5).

- [ ] **Step 1: Write the failing tests:**
  - `TestClusterResource_ExternalWithoutProviders_NeverTouchesInventory` (Review Focus 5): drive Create, Read, Update (replicas change), Delete with `management.kubernetes` set, no providers, a `fakeInstaller` and a mock manager → `fake.inits`, `fake.upgrades`, `fake.uninstalls` empty and `Installed` call count 0.
  - `TestExternalProviderPlan`: table — no entries → `skipInit`; added `addon/helm` → not skip, upgrade empty; changed version → upgrade `[addon/helm]`; removed `ipam/in-cluster` → warning text above, nothing removed.
  - `TestClusterResource_ExternalAdoptsInstalled`: `fake.installed = [infrastructure/tinkerbell]`, config lists tinkerbell and helm → private `providers_adopted == ["infrastructure/tinkerbell"]`; `fake.initOpts[0].NoDefaults == true`.
  - `TestClusterResource_ExternalUninstallSkipsAdopted`: destroy with `uninstall = true`, adopted tinkerbell → `DeleteClusterOptions.UninstallSet` holds helm only.
  - `TestManager_DeleteUninstallsExactSet` (engine): `UninstallSet` non-empty → `MockInstaller.UninstallCalls[0].Opts == UninstallOptions{Providers: set}` (no `All`).
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./capi ./internal/capi -run 'NeverTouchesInventory|ExternalProviderPlan|ExternalAdopts|ExternalUninstall|DeleteUninstallsExactSet'` · Expected: FAIL.
- [ ] **Step 3: Implement** the Produces list and Rules.
- [ ] **Step 4: Run.** Run: `go test ./...` · Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -am "capi_cluster providers on any management cluster: adopt, never delete, hands off when absent"`

---

### Task 7: `capi_cluster` owns its management manifests for life

**Files:**
- Create: `internal/capi/manifest_identity.go`, `internal/capi/manifest_identity_test.go`
- Modify: `internal/capi/types.go` (`CreateClusterOptions.PreviousManagementManifests [][]byte`; `DeleteClusterOptions.ManagementManifests [][]byte`), `internal/capi/manager.go` (prune step; delete step), `capi/cluster_resource.go` (`run` fills previous from state; `Delete` fills manifests for external clusters), `capi/cluster_resource_models.go`
- Test: `internal/capi/manager_test.go`, `capi/cluster_resource_models_test.go`

**Interfaces:**
- Produces:
  - `type ObjectIdentity struct { APIVersion, Kind, Namespace, Name string }`
  - `func ManifestIdentities(docs [][]byte) ([]ObjectIdentity, error)`: decodes with `DecodeDocuments`; skips empty documents; an object without `metadata.namespace` gets `""` here (scope is unknown without discovery).
  - `func InventoryManifest(opts CreateClusterOptions, afterPivot bool) ([]byte, error)`: exported wrapper over today's `inventoryManifest(opts, opts.Namespace, afterPivot)`.
  - `func (m *Manager) pruneManagementObjects(ctx context.Context, cluster *Cluster, previous, current [][]byte) error`: deletes `identities(previous) − identities(current)` in reverse document order, through an `ObjectClient` on `cluster` (foreground delete, not-found ignored). Identity comparison is done **after** resolving scope through the client's REST mapper: a namespaced kind with empty namespace becomes `default`; a cluster-scoped kind drops the namespace.
  - Order in `CreateCluster`: apply inventory + manifests (as today) → `pruneManagementObjects(previous = PreviousManagementManifests, current = inventory + ManagementManifests)` → cluster objects. After a pivot, pruning runs against the cluster itself (in `finishPivot`, after the re-apply).
  - `DeleteCluster`, external path only: after the Cluster has vanished, delete `ManagementManifests` objects (reverse order) on the management cluster. Self-managed paths do not prune (the management cluster goes away).
  - In `capi/`: `previous` = the prior state's `manifests.management` docs plus `capi.InventoryManifest(buildCreateOptions(state), pivoted)`; empty on create.

- [ ] **Step 1: Write the failing tests:**
  - `TestManifestIdentities_MultiDoc`: one string with `---`-separated Hardware, an empty document and a comment-only document → two identities in order.
  - `TestManifestIdentities_DefaultNamespace` (Review Focus 4): through `pruneManagementObjects` with `newFakeObjectClient` holding `ConfigMap default/a` and `ConfigMap other/b`: previous = [`a` without namespace, `b` in `other`], current = [`a` with `namespace: default`] → only `other/b` is deleted.
  - `TestManager_PrunesRemovedManifests`: `CreateCluster` with previous [IPPool p1, IPPool p2] and current [p1] → delete of `p2` recorded; nothing deleted on create (no previous).
  - `TestManager_PrunesAfterPivot`: pivot options with previous/current differing → the delete targets the workload cluster.
  - `TestManager_DeleteExternalDeletesManifests`: external `DeleteCluster` with two manifests → deletes happen after the Cluster wait, in reverse order.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./internal/capi -run 'ManifestIdentities|Prunes|DeleteExternalDeletesManifests'` · Expected: FAIL.
- [ ] **Step 3: Implement.** The Manager gets the `ObjectClient` through a field `objects func(*Cluster) (*ObjectClient, error)` set by a new option `WithObjectClients(...)` (default `NewObjectClient(c, DefaultFieldManager)`), so tests inject `newFakeObjectClient`.
- [ ] **Step 4: Run.** Run: `go test ./...` · Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -am "capi_cluster owns manifests.management and inventory: prune removed objects, delete on destroy"`

---

### Task 8: Engine: the ClusterClass generator with recorded template names

**Files:**
- Create: `internal/capi/generate_clusterclass.go` (start from `git show f763ccf:internal/capi/generate_clusterclass.go`), `internal/capi/testdata/golden/clusterclass-tinkerbell-talos.yaml` (regenerated)
- Modify: `internal/capi/types.go`, `internal/capi/generate.go`, `internal/capi/interfaces.go` (`ManifestGenerator`), `internal/capi/manager.go` (`generateOptions`, `RenderCluster`, `ClusterResult.Templates`), `internal/capi/mock_test.go` (`MockManifestGenerator`), `internal/capi/generate_test.go`, `internal/capi/adopt.go` (`liveClass` reads into `ClassSpec.Name` only for now)

**Interfaces:**
- Produces (`internal/capi/types.go`):
  - `type RecordedTemplate struct { Name string \`json:"name"\`; Hash string \`json:"hash"\` }`
  - `type ClassSpec struct { Name string; BootstrapProvider string; Variables []any; Patches []any; Workers map[string]WorkerClassSpec }`
  - `type WorkerClassSpec struct { MachineSpec, BootstrapSpec map[string]any; FailureDomain string; Labels, Annotations map[string]string }`
  - `GenerateOptions.Class` becomes `*ClassSpec`; today's `*ClassRef` field is renamed `ClassRef` and keeps today's `topology()` path (renamed `topologyOnClassRef()`) until Task 9 deletes both; new `GenerateOptions.Variables map[string]any` (topology values) and `GenerateOptions.Recorded map[string]RecordedTemplate`. `CreateClusterOptions` gains the same three (`Class *ClassSpec`, `TopologyVariables map[string]any`, `Recorded map[string]RecordedTemplate`); delete `ClassRef` once nothing uses it (Task 9 removes the last user).
  - Role constants: `RoleClusterTemplate = "cluster"`, `RoleControlPlaneTemplate = "control-plane"`, `RoleControlPlaneMachine = "control-plane-machine"`; `func RoleWorkerMachine(class string) string`, `func RoleWorkerBootstrap(class string) string`.
  - `type Generated struct { Manifest []byte; Templates map[string]RecordedTemplate }`; `ManifestGenerator.Generate(ctx context.Context, mgmt *Cluster, opts GenerateOptions) (*Generated, error)`; `ClusterResult.Templates map[string]RecordedTemplate`.
  - `func TemplateObject(gvk schema.GroupVersionKind, namespace, base, cluster string, spec map[string]any, recorded RecordedTemplate) (unstructured.Unstructured, RecordedTemplate, error)`: wraps `{"template":{"spec": spec}}` (nil spec → `{}`), `hash = specHash(wrapped)`, name = `recorded.Name` when `recorded.Hash == hash` else `base + "-" + hash`; sets the cluster-name label. `manifestBuilder.templateObject` and the direct-mode control-plane machine template call it with role `RoleControlPlaneMachine`.
  - `func (b *manifestBuilder) clusterClass() ([]unstructured.Unstructured, error)` (replaces today's `topology()`): v1beta2 core contract only (error otherwise, as in `f763ccf`); requires `KubernetesVersion`; resolves infra `ClusterTemplate`/`MachineTemplate`, CP `ControlPlaneTemplate`, bootstrap `ConfigTemplate` for `ProviderKey{bootstrap, BootstrapProvider || ControlPlane.Provider}` (a missing kind errors `"bootstrap provider <name> serves no ConfigTemplate kind: set class.bootstrap.provider"`). Emits, in order: ClusterTemplate (`buildSpec(buildSpec(providerDefaults(infra), infra.ResourceConfig), Infrastructure.Spec)`), ControlPlaneTemplate (`… ControlPlane.Spec`), control-plane MachineTemplate (`ControlPlane.TemplateSpec`), per worker class sorted by name: MachineTemplate (`MachineSpec`) and ConfigTemplate (`buildSpec(providerDefaults(bootstrap), BootstrapSpec)`); then `ClusterClass <Class.Name || ClusterName>` with `templateRef`s, `workers.machineDeployments[{class, infrastructure, bootstrap, failureDomain?, metadata?}]`, `variables`, `patches` verbatim (omitted when nil); then the Cluster with `topology {classRef{name}, version, controlPlane{replicas}, variables: [{name, value}] sorted by name}` and no `workers`.
- Wiring: `Generate` dispatches `opts.Class != nil` → `clusterClass()`; the Manager copies `Generated.Templates` into `ClusterResult.Templates`; `RenderCluster` returns objects as today.

- [ ] **Step 1: Write the failing tests** (restore the `f763ccf` ones, adapted):
  - `TestGenerate_ClusterClass_TinkerbellTalos`: options with infra tinkerbell, CP talos, two worker classes `md-0`, `gpu`, `Variables = {"talosVersion": "v1.13"}`, one patch → matches golden `clusterclass-tinkerbell-talos.yaml`; the CP MachineTemplate is still named `acc-control-plane-06d80c2f` (same as `direct-own-cp-template.yaml`); the topology Cluster has `variables: [{name: talosVersion, value: v1.13}]` and no `workers`.
  - `TestGenerate_ClusterClass_RecordedNameKept`: `Recorded[RoleClusterTemplate] = {Name: "talos", Hash: <hash of the rendered spec>}` → the ClusterTemplate is named `talos` and the ClusterClass references `talos`; `Generated.Templates[RoleClusterTemplate] == {talos, hash}`.
  - `TestGenerate_ClusterClass_RecordedNameReplacedOnSpecChange`: same recorded entry, different spec → name `acc-<newhash>`.
  - `TestGenerate_ClusterClass_BootstrapDefaultsToControlPlane` and `…_MissingConfigTemplateKind` (error text above).
  - `TestGenerate_ClusterClass_RequiresKubernetesVersion`, `…_LegacyCoreFails`.
  - Existing `TestGenerate_Direct_*` updated for the `*Generated` return; `TestGenerate_Direct_OwnControlPlaneTemplate` additionally asserts `Templates[RoleControlPlaneMachine]`.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./internal/capi -run TestGenerate` · Expected: FAIL.
- [ ] **Step 3: Implement**; then `UPDATE_GOLDEN=1 go test ./internal/capi -run TestGenerate_ClusterClass_TinkerbellTalos` and review the golden diff by eye (templates, class, Cluster; names stable).
- [ ] **Step 4: Run.** Run: `go test ./internal/capi && go build ./...` · Expected: PASS (`capi/` compiles: the v5 `class` ref still flows through `ClassRef`).
- [ ] **Step 5: Commit.** `git commit -am "Engine: ClusterClass generator with variables, patches and recorded template names"`

---

### Task 9: `capi_cluster.class`, topology `variables`, recorded templates and revision GC

**Files:**
- Modify: `capi/cluster_resource.go` (schema `class`, `variables`; ValidateConfig; ModifyPlan class↔direct rule; `run` passes `Recorded` and saves `Templates`), `capi/cluster_resource_models.go` (`classModel`, extract → `*capi.ClassSpec`, `variables` → `map[string]any`), `capi/cluster_checkpoint.go` (load/save `templates`), `capi/cluster_resource_upgrade.go` (`upgradeV5JSON` handles `class`), `internal/capi/manager.go` (retire step)
- Create: `capi/cluster_templates.go` (private-state record + GC), `capi/cluster_templates_test.go`

**Interfaces:**
- Consumes: Task 8 (`ClassSpec`, `RecordedTemplate`, `ClusterResult.Templates`, role constants), `capi.TemplateReferences`.
- Produces:
  - Schema: `class` = SingleNested Optional `{ name String Optional; variables Dynamic Optional; patches Dynamic Optional; workers Dynamic Optional; bootstrap SingleNested Optional { provider String Optional } }`; top-level `variables` = Dynamic Optional. `class.workers` is an object keyed by class name whose values are objects with `machine_spec` (required), `bootstrap_spec` (required), optional `failure_domain`, `labels`, `annotations` — checked in ValidateConfig when known (`"class.workers.<k>: machine_spec and bootstrap_spec are required"`).
  - ValidateConfig with `class`: requires `kubernetes_version`, `infrastructure`, `control_plane.provider` and `control_plane.machine_spec`; forbids `control_plane.infrastructure` (a template ref). `variables` without `class` → error `"variables sets spec.topology.variables and needs class"`. Remove v5 rule 4 (class → only replicas).
  - ModifyPlan: class↔direct switch still replaces (presence of `class` vs not); `class.name` change replaces.
  - `type templateRecord struct { Version int \`json:"v"\`; Current map[string]capi.RecordedTemplate \`json:"current"\`; Retired []retiredTemplate \`json:"retired"\` }`, `type retiredTemplate struct { APIVersion, Kind, Name string }` (json `api_version`, `kind`, `name`); `func loadTemplateRecord(ctx context.Context, r privateReader) (*templateRecord, diag.Diagnostics)`; `func saveTemplateRecord(ctx context.Context, w privateWriter, rec *templateRecord) diag.Diagnostics`.
  - `func retire(prev, next map[string]capi.RecordedTemplate, kinds map[string]schema.GroupVersionKind) []retiredTemplate`: every role whose name changed (or disappeared) adds the old name.
  - `func collectRetired(ctx context.Context, client *capi.ObjectClient, namespace string, retired []retiredTemplate) ([]retiredTemplate, error)`: deletes each retired template not referenced (`TemplateReferences(...).Referrers(kind, name)` empty); returns those still referenced (kept for the next apply).
  - `upgradeV5JSON`: v5 `class` non-null → error `"capi_cluster <ns>/<name> uses ClusterClass <class ns>/<class name> by reference; schema 6 generates the class from the cluster's own specs. Remove it from state and import it: terraform state rm <address> && terraform import <address> <ns>/<name>@<context>"`; null → `class = null`, `variables = null`.

- [ ] **Step 1: Write the failing tests:**
  - `TestClusterResource_ValidateConfig_Class`: table — class without `kubernetes_version` → error; class with `control_plane.infrastructure` → error; `variables` without class → error; worker missing `bootstrap_spec` → error; full talos-shaped config → ok.
  - `TestBuildCreateOptions_Class`: talos-shaped model → `opts.Class.Workers["general"].MachineSpec` decoded; `opts.Class.BootstrapProvider == ""` (default applied in the engine); `opts.TopologyVariables["talosVersion"] == "v1.13"`; `opts.Recorded` from private state.
  - `TestRetire` and `TestCollectRetired` (fake object client with a MachineDeployment referencing `t-old` and an unreferenced `t-older`) → `t-older` deleted, `t-old` returned.
  - `TestClusterResource_Update_SavesTemplatesAndRetires`: mock manager returning `Templates` with a changed control-plane name → private `templates.current` updated, previous name in `retired`.
  - `TestUpgradeState_V5ClassRefRefused`: v5 JSON with `class = {name: talos, namespace: tinkerbell}` → error containing `state rm` and `@<context>`.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./capi -run 'ValidateConfig_Class|BuildCreateOptions_Class|Retire|SavesTemplates|V5ClassRefRefused'` · Expected: FAIL.
- [ ] **Step 3: Implement**; delete `capi.ClassRef`, `GenerateOptions.ClassRef`, `topologyOnClassRef()`, `classRefModel` and `extractClass`.
- [ ] **Step 4: Run.** Run: `go test ./... && go install ./... && (cd .test && terraform validate)` · Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -am "capi_cluster.class: generated ClusterClass, topology variables, recorded template names and revision GC"`

---

### Task 10: Direct-mode node groups render their own templates

**Files:**
- Modify: `capi/machine_deployment_resource.go` (schema: remove `template`; add `infrastructure`, `bootstrap`), `capi/machine_deployment_render.go` (`nodeGroupInputs`), `capi/cluster_templates.go` (reuse record/GC helpers)
- Test: `capi/machine_deployment_resource_test.go`

**Interfaces:**
- Consumes: Task 8 (`capi.TemplateObject`, `capi.RecordedTemplate`), Task 9 (`templateRecord`, `retire`, `collectRetired`).
- Produces:
  - Schema: `infrastructure = SingleNested Optional { provider String Required; spec Dynamic Optional }`, `bootstrap = SingleNested Optional { provider String Required; spec Dynamic Optional }`; both required in direct mode, both forbidden with `class` (ValidateConfig). MD `Version` goes from 1 (Task 3) to 2; the upgrader for 1 refuses a non-null `template` with `"…uses template refs; remove it from state and import it"` and otherwise nulls the new attributes.
  - `nodeGroupInputs` replaces `Infrastructure, Bootstrap *objectRef` with `InfrastructureProvider, BootstrapProvider string; InfrastructureSpec, BootstrapSpec map[string]any`.
  - `func (r *machineDeploymentResource) renderTemplates(ctx context.Context, client *capi.ObjectClient, in nodeGroupInputs, rec *templateRecord) (infra, boot unstructured.Unstructured, diags diag.Diagnostics)`: GVKs via `catalog.Resolve(ProviderKey{infrastructure, p}, "MachineTemplate")` / `(bootstrap, "ConfigTemplate")`; bootstrap spec = `capi.BuildSpec(capi.ProviderDefaults(key), BootstrapSpec)` (export both from `generate.go`); base `<cluster>-<md name>`; roles `machine`, `bootstrap`.
  - apply: templates applied before the MachineDeployment; record saved to private `templates`; retired collected after the MD apply. Delete: after the MD is gone, delete current and retired templates (ignore not-found).

- [ ] **Step 1: Write the failing tests:**
  - `TestMachineDeployment_ValidateConfig_DirectNeedsBoth`, `…_ClassForbidsSpecs`.
  - `TestMachineDeployment_RenderTemplates_Talos`: tinkerbell + talos with `bootstrap.spec = {talosVersion = "v1.13"}` → ConfigTemplate spec has `generateType: worker` (provider default) and `talosVersion`; names `talos-general-<hash>`; MachineDeployment refs point at them.
  - `TestMachineDeployment_SpecChangeRetiresOldTemplate`: second render with a changed machine spec → new name, old one in `retired`.
  - `TestUpgradeMachineDeployment_V1TemplateRefused`.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./capi -run MachineDeployment` · Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run.** Run: `go test ./... && go install ./... && (cd .test && terraform validate)` · Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -am "capi_machine_deployment direct mode: infrastructure and bootstrap specs rendered into its own templates"`

---

### Task 11: Import adopts a live ClusterClass and its templates

**Files:**
- Modify: `internal/capi/adopt.go` (`LiveCluster`, `readLiveCluster`, `Inputs`, `CheckAdoption`), `internal/capi/adopt_test.go`, `capi/cluster_import.go` (`importedModel`, ImportState writes private `templates`), `capi/cluster_import_test.go`

**Interfaces:**
- Consumes: Task 8 (`ClassSpec`, `RecordedTemplate`, roles, `TemplateObject`, the generator), Task 9 (`templateRecord`, `saveTemplateRecord`).
- Produces:
  - `LiveCluster` gains `Class *unstructured.Unstructured` and `Templates map[string]*unstructured.Unstructured` (by role). `readLiveCluster` in topology mode reads the ClusterClass named by `classRef` (namespace defaulting to the Cluster's) and every template it references (`infrastructure`, `controlPlane`, `controlPlane.machineInfrastructure`, each worker's `infrastructure`/`bootstrap`).
  - `ClusterInputs` gains `Class *ClassSpec`, `TopologyVariables map[string]any`, `InfrastructureSpec, ControlPlaneSpec map[string]any`, `Recorded map[string]RecordedTemplate`; topology `Inputs()` fills `Infrastructure`/`ControlPlane` provider names from the template kinds (`catalog.ProviderOf`), the three specs from each template's `spec.template.spec`, `Class` (name only when it differs from the cluster's; variables, patches, workers with failure domain/metadata), `BootstrapProvider` only when it differs from the CP provider, and `TopologyVariables` from `spec.topology.variables`.
  - Refusals (import fails, message names the object): legacy (`v1beta1`) class shape; a template in another namespace; worker classes on more than one infrastructure provider or bootstrap provider; `spec.controlPlane.metadata` present; any template for which `render(imported inputs)` differs from the live `spec.template.spec` (message lists the differing top-level keys: adopting it would roll machines).
  - `Recorded[role] = {Name: live name, Hash: SpecHash(wrapped rendered spec)}` for every role; ImportState saves it as private `templates` (`retired` empty).
  - `CheckAdoption` (topology): compares the rendered ClusterClass's template refs and class name with the live class, in addition to today's checks.
  - `importedModel` writes `class`, `variables`, `infrastructure.spec`, `control_plane.{provider, spec, machine_spec}` as dynamic values from the inputs (`dynamicFromGo`-style helper in `object_engine.go`: integral numbers as `types.Number` of int64, lists as tuples, maps as objects).

- [ ] **Step 1: Write the failing tests:**
  - `TestReadLiveCluster_TopologyReadsClassAndTemplates`: fake client holding a talos-shaped Cluster, ClusterClass `talos` (2 variables, 1 patch, worker `general`) and five templates, where the ClusterTemplate is named `talos` and the others `<base>-<inner-spec hash>` → `Inputs().Recorded` has the five live names; `Inputs().Class.Workers["general"].BootstrapSpec` equals the live spec.
  - `TestLiveCluster_InputsRefusesRollingTemplate`: the TalosConfigTemplate lacks `generateType` (which the provider default would add) → error naming the template and `generateType`.
  - `TestLiveCluster_InputsRefusesMixedProviders`, `…_ControlPlaneMetadata`, `…_ForeignNamespace`.
  - `TestCheckAdoption_TopologyTemplateRefs`: rendered class referencing a different control-plane template name than live → error.
  - `TestClusterResource_ImportThenPlan_Class` (`importThenPlan` + `assertNoOp`): canonical config for the fixture plans no change; private `templates.current` holds the live names.
  - `TestClusterResource_ImportThenPlan_ClassDynamicRoundTrip` (Review Focus 1): variables containing an integer (`3`), a float (`0.5`), an empty list, a nested object and a list of objects, written in HCL form via `configValue` → `assertNoOp`.
- [ ] **Step 2: Run them to see them fail.** Run: `go test ./internal/capi ./capi -run 'ReadLiveCluster_Topology|InputsRefuses|TopologyTemplateRefs|ImportThenPlan_Class'` · Expected: FAIL.
- [ ] **Step 3: Implement.**
- [ ] **Step 4: Run.** Run: `go test ./...` · Expected: PASS.
- [ ] **Step 5: Commit.** `git commit -am "Import adopts a live ClusterClass and its templates under their live names"`

---

### Task 12: Examples, generated docs, CLAUDE.md, CHANGELOG

**Files:**
- Modify: `examples/resources/*` (every remaining resource takes `cluster = capi_cluster.<x>.ref`; `capi_cluster/resource.tf` shows external + self-managed + class; `import.sh`/`import-by-identity.tf` show `@<context>`), `examples/ephemeral-resources/`, `examples/data-sources/`, `examples/actions/`, `examples/provider/` (empty provider block), `examples/talos-tinkerbell-cluster/` (`class.tf` → `capi_cluster.class` with the five class variables kept as `class.variables`/`variables`; `ipam.tf`'s `capi_object`s and `cilium.tf`'s proxy → `manifests.management` YAML; `capi_hardware` only for nodes outside the seed; tests updated), `templates/`, `README.md`, `.claude/CLAUDE.md` (§2–§4 rewritten for v6: resource table, `capi_cluster` attributes, schema-version row `6`), `CHANGELOG.md` (`[Unreleased]` ⚠️ Breaking Changes: removed resources, provider block, `cluster` refs, MD `template` → specs; ✨ Features: class, manifest ownership, management.cluster, import adopting classes), `docs/` via `make generate`
- Test: `examples/talos-tinkerbell-cluster/tests/cluster.tftest.hcl`

- [ ] **Step 1: Port `examples/talos-tinkerbell-cluster/tests/cluster.tftest.hcl` first** so its runs assert the new shape (e.g. `capi_cluster.this.class.workers` keys equal the worker groups; `manifests.management` contains the IPPool and, with `var.cilium`, the HelmChartProxy; `capi_machine_deployment.worker[*].cluster` is the cluster's `ref`).
- [ ] **Step 2: Run it to see it fail.** Run: `(cd examples/talos-tinkerbell-cluster && terraform init -backend=false >/dev/null && terraform test)` · Expected: FAIL.
- [ ] **Step 3: Port the examples, `templates/`, README, CLAUDE.md, CHANGELOG; run `go generate ./...` at the root (memory: restore any `docs/guides` it deletes).**
- [ ] **Step 4: Verify everything.** Run: `make fmt && go test ./... && go install ./... && (cd .test && terraform validate) && (cd examples/talos-tinkerbell-cluster && terraform fmt -check -recursive && terraform test) && terraform fmt -check -recursive examples && git status --short docs` and the lint gate · Expected: all pass; `docs/` diff matches the schema changes only; remove `examples/talos-tinkerbell-cluster/.terraform*` afterwards.
- [ ] **Step 5: Commit.** `git add -A && git commit -m "Examples, docs and CLAUDE.md for capi_cluster as the root (schema v6)"`
