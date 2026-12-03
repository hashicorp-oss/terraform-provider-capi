# Cluster and node pools: proofs (S1–S5) Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Prove or refute the five assumptions in spec §11 before any user-visible v7 change, and amend the spec where a proof fails.

**Architecture:** Each proof is a Go test that stays in the repository as a record of a fact:
- S3 is a framework test against a test-only resource.
- S1 renders the live talos ClusterClass from typed inputs, using a captured read-only fixture and the existing generator. This yields the first piece of the v7 engine, the `tinkerbell_talos` stack renderer.
- S1's CAPD half, S2 and S4 run against a local kind + CAPD management cluster named `capi-proof`, through `ObjectClient` under separate field managers.
- S5 is a Terraform configuration run by hand, with its results recorded.

The last task writes the results into a proofs report and amends the spec.

**Tech Stack:**
- Go 1.26.5;
- terraform-plugin-framework v1.19.0 and terraform-plugin-testing v1.15.0;
- Cluster API v1.14 (go.mod v1.14.0, clusterctl v1.14.3);
- kind v0.33.0;
- Terraform 1.15.9 locally, plus the latest 1.11 patch for S5;
- the hashicorp/helm provider 3.x.

**Spec:** `docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md` (§11 defines the proofs; §5.2, §5.3 and §7 are what they test).

## Global Constraints

- **No user-visible change:** proofs change no schema and need no CHANGELOG entry or `make generate`. The engine code added in Task 3 is unexported from the provider: nothing in `capi/` calls it yet.
- **Live talos is read only:** `kubectl --context admin@talos get` (in `~/.kube/config`) is the only command that may reach it. Nothing writes to talos, not even a dry run.
- **The proof cluster:**
  - kind cluster `capi-proof`, context `kind-capi-proof`;
  - its kubeconfig is `$SCRATCH/capi-proof.kubeconfig`, never merged into `~/.kube/config`;
  - `clustarr` and `clustarr-smoke` are other work and must never be touched.
- **`$SCRATCH`** is `/tmp/claude-1000/-home-appkins-src-hashicorp-oss-terraform-provider-capi/35c702b1-8764-4497-8c08-857e99c8803e/scratchpad`, or this session's scratchpad if that one is gone.
- **Secrets:**
  - Never print Secret data, a token, or the contents of `pivot.tfvars` or `terraform.auto.tfvars`.
  - Fixtures from talos carry no topology variable values.
- **Builds:** `go install` only with `GOBIN=$SCRATCH/bin`, and Terraform runs with a `dev_overrides` CLI config at `$SCRATCH/dev.tfrc`.
- **Proof-cluster versions:** match `.github/workflows/acctest.yaml`. That means clusterctl `v1.14.3`, kind `v0.33.0`, and the node image `kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5`.
- **Waits:** bounded. No single wait in a test exceeds 10 minutes; when watching by hand, check state every 2–3 minutes.
- **Lint and format:** `make fmt`; gate lint with `if ! rtk proxy golangci-lint run ./... ; then` (RTK hides the exit code).
- **Commits:**
  - on branch `feat/cluster-node-pools`;
  - no `Co-Authored-By` trailer;
  - run `git diff --cached --stat` before each commit.
- **Out of scope:** the §13 open questions stay open, since no proof depends on them.

## Review Focus

1. **A proof test aimed at the wrong cluster.**
   - **Risk:** `CAPI_PROOF_KUBECONFIG` names a kubeconfig whose current context is `admin@talos` or `kind-clustarr`.
   - **Expected:** every proof test refuses with a message naming the context, before any request.
   - **Pinned by:** `TestCheckProofContext` in Task 4.
2. **A fixture leaking live values.**
   - **Risk:** a Talos strategic patch, which may carry BGP or registry settings, ends up in a committed fixture.
   - **Expected:** every topology value in the fixture is `"redacted"`, and nothing in it is PEM.
   - **Pinned by:** `TestLiveTalosFixture_CarriesNoValues` in Task 2.
3. **Selector normalisation hiding a real difference.**
   - **Risk:** S1 compares the live class with the worker selectors rewritten to `"*"`. If the rewrite touched anything else, a real patch difference would pass.
   - **Pinned by:** `TestNormalizeWorkerSelectors_OnlyNames` in Task 3.
4. **A class with no worker classes.**
   - **Risk:** a v7 cluster is created before any pool exists, so its worker patches select `"*"` with nothing to match. The webhook must accept that, and the topology must reconcile.
   - **Pinned by:** step (a) of `TestProof_PoolsShareTheClusterClass` in Task 5, and `TestTinkerbellTalosStack_WorkerPatchesWithoutPools` in Task 3.
5. **A failed proof leaving CAPD containers or Clusters behind.**
   - **Expected:** the namespace's cleanup deletes the Clusters and waits for them to go.
   - **Pinned by:** the final check step in Tasks 4–6, `kubectl get clusters -A` showing none.

---

### Task 1: S3, a write-only attribute inside a map nested attribute

**Files:**
- Create: `capi/write_only_proof_test.go`

**Interfaces:**
- Produces: nothing later tasks use. The test is the record.

- [ ] **Step 1: Write the test resource and test**

The test-only resource is `proofWriteOnlyResource`, type name `capi_proof_write_only`.
- **Provider:** a test-only `proofProvider` with no configuration serves it alone, through `providerserver.NewProtocol6WithError(proofProvider{})`.
- **Schema:**
  - `machines` is a Required `MapNestedAttribute` of objects;
  - each object has `bmc`, a Required `SingleNestedAttribute` with:
    - `host`, a Required String;
    - `password_wo`, an Optional String with `WriteOnly: true` and `Sensitive: true`;
    - `credentials_version`, an Optional Int64.
- **Create and Update:** read `req.Config` and record each machine's `password_wo` in a package-level `proofSeenPasswords map[string]string` (guarded by a mutex), then set the state from the plan.

```go
func TestProof_WriteOnlyInsideMapNestedAttribute(t *testing.T) {
	resource.UnitTest(t, resource.TestCase{
		TerraformVersionChecks:   []tfversion.TerraformVersionCheck{tfversion.SkipBelow(tfversion.Version1_11_0)},
		ProtoV6ProviderFactories: map[string]func() (tfprotov6.ProviderServer, error){"capi": providerserver.NewProtocol6WithError(proofProvider{})},
		Steps: []resource.TestStep{
			{
				Config: proofWriteOnlyConfig("first", 1),
				Check:  func(*terraform.State) error { return expectSeen("a", "first") },
				ConfigStateChecks: []statecheck.StateCheck{statecheck.ExpectKnownValue(
					"capi_proof_write_only.p",
					tfjsonpath.New("machines").AtMapKey("a").AtMapKey("bmc").AtMapKey("password_wo"),
					knownvalue.Null(),
				)},
			},
			{
				Config: proofWriteOnlyConfig("second", 2), // a new credentials_version re-sends the password
				Check:  func(*terraform.State) error { return expectSeen("a", "second") },
			},
		},
	})
}
```

- [ ] **Step 2: Run it**

Run: `go test ./capi -run TestProof_WriteOnlyInsideMapNestedAttribute -v`. The outcome is the finding:
- **PASS:** S3 holds.
- **FAIL at provider start or schema validation:** write down the framework's diagnostic verbatim. Then replace the test with `TestProof_WriteOnlyInsideMapNestedAttributeIsRefused`, which asserts that diagnostic through `resource.UnitTest`'s `ExpectError` (a regexp of its first sentence). Record "S3 fails: `bmc.password` stays sensitive in state" for Task 8.

- [ ] **Step 3: Check that a plan never shows the value**

On the passing path, add `ConfigPlanChecks.PreApply: []plancheck.PlanCheck{plancheck.ExpectKnownValue("capi_proof_write_only.p", <the password_wo path>, knownvalue.Null())}` to step 2. Run it again and expect PASS.

- [ ] **Step 4: Format, lint, commit**

```bash
make fmt && if ! rtk proxy golangci-lint run ./capi/... ; then echo LINT FAILED; fi
git add capi/write_only_proof_test.go && git diff --cached --stat
git commit -m "Proof S3: a write-only attribute inside a map nested attribute"
```

---

### Task 2: S1 fixture, the live talos class captured read-only

**Files:**
- Create: `internal/capi/testdata/live/talos/class.yaml`. It holds JSON documents separated by `---`, read by `DecodeDocuments`, and opens with a comment naming the capture date and that values are redacted.
- Create: `internal/capi/stack_tinkerbell_talos_test.go` (fixture helpers and the two fixture tests).
- Modify: `internal/capi/testdata/crds/{core,capt,cacppt,cabpt}.yaml`, only if Step 4 finds that the live contract labels differ.

**Interfaces:**
- Produces, for Task 3:
  - `liveTalosFixture(t *testing.T) (*LiveCluster, []*unstructured.Unstructured)`, the fixture read through `readLiveCluster` on a fake client, plus its raw objects;
  - `talosLiveCatalog(t *testing.T) *KindCatalog`.

- [ ] **Step 1: Capture (read only)**

```bash
mkdir -p $SCRATCH/live && k() { kubectl --context admin@talos "$@"; }
k get clusters -A                                   # confirm talos/tinkerbell and its classRef
k -n tinkerbell get cluster talos -o json > $SCRATCH/live/cluster.json
k -n tinkerbell get clusterclass "$(jq -r .spec.topology.classRef.name $SCRATCH/live/cluster.json)" -o json > $SCRATCH/live/clusterclass.json
```

Then fetch every template the class references, one `k get <kind>.<group> <name> -o json` each, into `$SCRATCH/live/`. The references are:
- `spec.infrastructure.templateRef`;
- `spec.controlPlane.templateRef`;
- `spec.controlPlane.machineInfrastructure.templateRef`;
- each `spec.workers.machineDeployments[].{bootstrap,infrastructure}.templateRef`.

Expect 9 templates: the cluster template, the control-plane template and its machine template, plus a machine template and a config template for each of `amd64`, `amd64_amd` and `amd64_intel`.

- [ ] **Step 2: Strip and redact**

Apply this jq filter to every object:

```
del(.metadata.managedFields, .metadata.uid, .metadata.resourceVersion, .metadata.generation,
    .metadata.creationTimestamp, .metadata.ownerReferences, .metadata.finalizers,
    .metadata.annotations["kubectl.kubernetes.io/last-applied-configuration"], .status)
```

On the Cluster, also apply:

```
(.spec.topology.variables[]?.value) = "redacted"
| (.spec.topology.workers.machineDeployments[]?.variables.overrides[]?.value) = "redacted"
```

Write the objects to `class.yaml`.

- [ ] **Step 3: Scan, then ask before committing**

```bash
grep -nE -- '-----BEGIN|password|token' internal/capi/testdata/live/talos/class.yaml
```

Show the user the scan result as key names only, never values, along with the kind and name of each object. Commit only after the user says yes.

- [ ] **Step 4: Compare the live contract labels with the CRD fixtures**

```bash
for p in cluster-api infrastructure-tinkerbell control-plane-talos bootstrap-talos; do
  kubectl --context admin@talos get crd -l cluster.x-k8s.io/provider=$p \
    -o jsonpath='{range .items[*]}{.metadata.name} {.metadata.labels}{"\n"}{end}'
done
```

If the `cluster.x-k8s.io/v1beta2` label of a kind differs from `internal/capi/testdata/crds/*.yaml`, update that fixture's labels and versions, and keep its trimmed shape.

- [ ] **Step 5: Write the fixture tests**

```go
func TestLiveTalosFixture_Imports(t *testing.T) {
	live, _ := liveTalosFixture(t)
	in, err := live.Inputs()
	// err == nil; len(in.ClassSpec.Variables) == 5;
	// keys(in.ClassSpec.Workers) == [amd64 amd64_amd amd64_intel];
	// len(in.Recorded) == 9 (3 control-plane/cluster roles + 2 per worker class)
}

func TestLiveTalosFixture_CarriesNoValues(t *testing.T) {
	// every Cluster spec.topology.variables[].value and every override value == "redacted";
	// no document's JSON contains "-----BEGIN"
}
```

`liveTalosFixture` decodes the file and serves it through `newFakeObjectClient(t, runtimeObjects(objs)...)`, then calls `readLiveCluster(ctx, client, talosLiveCatalog(t), "tinkerbell", "talos")`. `talosLiveCatalog` is `NewKindCatalog(loadTestCRDs(t, "core.yaml", "capt.yaml", "cacppt.yaml", "cabpt.yaml"))`.

- [ ] **Step 6: Run**

Run: `go test ./internal/capi -run 'TestLiveTalosFixture' -v`. Expect PASS.
- If `Inputs()` refuses, for example because of an unexpressible class field, record the error verbatim for Task 8 and stop the S1 thread. That is itself an S1 finding.

- [ ] **Step 7: Commit, after the user's yes from Step 3**

```bash
git add internal/capi/testdata/live internal/capi/stack_tinkerbell_talos_test.go internal/capi/testdata/crds
git diff --cached --stat && git commit -m "Proof S1: the live talos ClusterClass as a redacted fixture"
```

---

### Task 3: S1 render, the `tinkerbell_talos` stack reproduces the live class

**Files:**
- Create:
  - `internal/capi/stack.go`: the typed pieces every stack shares;
  - `internal/capi/stack_tinkerbell_talos.go`: the stack and pool renderer.
- Test:
  - `internal/capi/stack_test.go`;
  - `internal/capi/stack_tinkerbell_talos_test.go` (extends Task 2).

**Interfaces:**
- Consumes: `liveTalosFixture`, `talosLiveCatalog` (Task 2); `GenerateOptions`, `ClassSpec`, `WorkerClassSpec`, `KindCatalog.Resolve`, `NewManifestGenerator`, `differingKeys` (existing).
- Produces, for the build plan:

```go
// stack.go
type HealthCheck struct {
	NodeStartupTimeout time.Duration
	UnhealthyTimeout   time.Duration // Ready=Unknown and Ready=False, each this long
	Remediation        Remediation
}
type Remediation struct {
	Enabled      bool
	MaxUnhealthy *int64 // remediate only while at most this many machines are unhealthy
	MaxInFlight  *int64
}
type Deletion struct{ DrainTimeout, VolumeDetachTimeout time.Duration }
type AddressPool struct{ APIGroup, Kind, Name string }
type StackCluster struct {
	Name, Namespace, KubernetesVersion string
	Network                            NetworkConfig
}
func (h HealthCheck) Render() map[string]any // ClusterClass healthCheck shape
func (d Deletion) Render() map[string]any    // ClusterClass deletion shape
func DefaultControlPlaneHealthCheck() HealthCheck // 30m, 30m, Remediation{Enabled: false}
func DefaultPoolHealthCheck() HealthCheck         // 30m, 30m, Remediation{Enabled: true, MaxUnhealthy: 1, MaxInFlight: 1}
func DefaultDeletion() Deletion                   // 10m drain, 5m volume detach

// stack_tinkerbell_talos.go
type TinkerbellTalosStack struct {
	Talos        TalosSettings
	InstallTask  string // "" = "<cluster>-install"
	Addresses    AddressPool
	ControlPlane TinkerbellTalosControlPlane
}
type TalosSettings struct {
	Version       string
	Image         TalosImage
	ConfigPatches []string
}
type TalosImage struct {
	Extensions, ExtraKernelArgs []string
	Overlay                     *TalosOverlay
	Bootloader                  string
}
type TalosOverlay struct{ Name, Image string }
type TinkerbellTalosControlPlane struct {
	Replicas        int64
	RolloutStrategy string // "OnDelete" | "RollingUpdate"
	HealthCheck     HealthCheck
	Deletion        Deletion
}
type TinkerbellTalosPool struct {
	Class           string
	Variant         string
	AllowDiscovered bool
	HealthCheck     HealthCheck
	Deletion        Deletion
}
func (s TinkerbellTalosStack) Options(c StackCluster, kinds *KindCatalog) (GenerateOptions, error)
func (s TinkerbellTalosStack) WorkerClass(c StackCluster, p TinkerbellTalosPool) WorkerClassSpec
```

- [ ] **Step 1: Write the render tests for the shared pieces (`stack_test.go`)**

```go
func TestHealthCheck_Render(t *testing.T) {
	// DefaultControlPlaneHealthCheck().Render() == {
	//   "checks": {"nodeStartupTimeoutSeconds": int64(1800), "unhealthyNodeConditions": [
	//     {"type": "Ready", "status": "Unknown", "timeoutSeconds": int64(1800)},
	//     {"type": "Ready", "status": "False",   "timeoutSeconds": int64(1800)}]},
	//   "remediation": {"triggerIf": {"unhealthyLessThanOrEqualTo": int64(0)}}}
	// DefaultPoolHealthCheck().Render() has the same checks and
	//   "remediation": {"triggerIf": {"unhealthyLessThanOrEqualTo": int64(1)}, "maxInFlight": int64(1)}
}
func TestDeletion_Render(t *testing.T) {
	// DefaultDeletion().Render() == {"nodeDrainTimeoutSeconds": int64(600), "nodeVolumeDetachTimeoutSeconds": int64(300)}
}
```

Rule: a disabled remediation renders `unhealthyLessThanOrEqualTo: 0` and no `maxInFlight`.

- [ ] **Step 2: Run them and see them fail**

Run: `go test ./internal/capi -run 'TestHealthCheck_Render|TestDeletion_Render'`. Expect FAIL (undefined).

- [ ] **Step 3: Implement `stack.go`**

- [ ] **Step 4: Run Step 2 again**

Expect PASS.

- [ ] **Step 5: Write the stack tests**

```go
// normalizeWorkerSelectors returns a copy of a ClusterClass with every
// spec.patches[].definitions[].selector.matchResources.machineDeploymentClass.names
// set to ["*"], and nothing else changed.
func TestNormalizeWorkerSelectors_OnlyNames(t *testing.T) {
	// a class with a worker definition (names [a b]) and a control-plane definition:
	// the worker names become ["*"], the control-plane definition and every jsonPatches entry are unchanged;
	// a second class differing only in a jsonPatches path still differs after normalisation
}

func TestTinkerbellTalosStack_WorkerPatchesWithoutPools(t *testing.T) {
	// Options with no WorkerClass added: patches talosVersion, imageFactory,
	// workerStrategicPatches and ipPool each carry a worker definition whose
	// machineDeploymentClass.names == ["*"]; strategicPatches carries none
}

func TestTinkerbellTalosStack_RendersLiveClass(t *testing.T) {
	live, objs := liveTalosFixture(t)
	in, _ := live.Inputs()
	c := StackCluster{Name: "talos", Namespace: "tinkerbell", KubernetesVersion: in.KubernetesVersion, Network: in.Network}
	stack := TinkerbellTalosStack{ /* literals; see below */ }
	opts, err := stack.Options(c, talosLiveCatalog(t))
	// for each of the three pools: opts.Class.Workers[p.Class] = stack.WorkerClass(c, p)
	opts.Recorded = in.Recorded
	// render with NewManifestGenerator(staticKindResolver{talosLiveCatalog(t)})
	// for every fixture object except the Cluster:
	//   a rendered object of the same kind AND name exists (no template renamed);
	//   canonical JSON (encoding/json, keys sorted) of its spec equals the live spec's,
	//   the live ClusterClass taken through normalizeWorkerSelectors;
	//   on a difference, t.Errorf naming kind/name and differingKeys(live, rendered)
	// and no rendered template is absent from the fixture
}
```

Where the literals come from:
- `Addresses` is `{"unifi.ipam.cluster.x-k8s.io", "IPPool", "talos-nodes"}`.
- `ControlPlane` is `{Replicas: 3, RolloutStrategy: <read off the live TalosControlPlaneTemplate>, DefaultControlPlaneHealthCheck(), DefaultDeletion()}`.
- Each pool's `Variant` and `AllowDiscovered` come from that class's live TinkerbellMachineTemplate `hardwareAffinity`, with `DefaultPoolHealthCheck()` and `DefaultDeletion()`.
- Take every literal from the fixture, never from `terraform.auto.tfvars`.
- Talos values affect only the Cluster's topology, so any valid literals do.

- [ ] **Step 6: Run them and see them fail**

Run: `go test ./internal/capi -run 'TestNormalizeWorkerSelectors|TestTinkerbellTalosStack'`. Expect FAIL (undefined).

- [ ] **Step 7: Implement `stack_tinkerbell_talos.go`**

What `Options` renders. The values are exactly those in `examples/talos-tinkerbell-cluster/class.tf`:
- **The five `ClassSpec.Variables`:** names, `required: true`, and schemas exactly as `class_variables` defines them.
- **`ClassSpec.Patches`:** one per variable, as `class_patches` defines them.
  - Worker definitions use `machineDeploymentClass.names: ["*"]` and are always present.
  - Each selector's `apiVersion` is `kinds.Resolve(...)`'s group/version for the template it selects: `ControlPlaneTemplate` of control-plane `talos`, `MachineTemplate` of infrastructure `tinkerbell`, `ConfigTemplate` of bootstrap `talos`.
- **`ControlPlane.Spec`:** `control_plane_spec` with `RolloutStrategy`.
- **`ControlPlane.TemplateSpec`:** `control_plane_machine_spec` with these parts:
  - `tasks`: `[{name: install, taskRef: {name: InstallTask, namespace}}]`;
  - `bootOptions.bootMode`: `netboot`;
  - `hardwareAffinity`: required on `tinkerbell.org/role: controlplane`;
  - `addressFromPool`: from `Addresses`.
- **`ClassSpec.ControlPlaneDeletion` and `ControlPlaneHealthCheck`:** from `Render()`.
- **`Variables`:** `{talosVersion, imageFactory (TalosImage as a map, empty fields left out), strategicPatches, workerStrategicPatches: [], ipPool: Addresses.Name}`.
- **Providers:** tinkerbell infrastructure, talos control plane, talos bootstrap.

`WorkerClass` renders `worker_classes`' entry:
- `hardwareAffinity`: required on `{role: worker, variant}`, the discovered term when `AllowDiscovered`, and preferred on role `worker` with weight 100;
- `BootstrapSpec`: `{generateType: worker}`;
- `Deletion` and `HealthCheck`: from `Render()`.

- [ ] **Step 8: Run Step 6 again**

Expect PASS.
- A failing difference is a finding, not something to tune away: record kind, name and keys for Task 8.
- The one expected risk is that pool affinity must stay variant-based to keep the live names. Record that either way, since the spec §2 pool says "labelled for this pool".

- [ ] **Step 9: Format, lint, commit**

```bash
make fmt && if ! rtk proxy golangci-lint run ./internal/capi/... ; then echo LINT FAILED; fi
git add internal/capi/stack.go internal/capi/stack_tinkerbell_talos.go internal/capi/stack_test.go internal/capi/stack_tinkerbell_talos_test.go
git diff --cached --stat && git commit -m "Proof S1: the tinkerbell_talos stack renders the live talos class"
```

---

## Proof cluster (setup for Tasks 4–7)

```bash
export S=$SCRATCH KC=$SCRATCH/capi-proof.kubeconfig
kind get clusters                                    # capi-proof must not exist yet; leave clustarr* alone
kind create cluster --name capi-proof --config .github/kind/capd.yaml \
  --image kindest/node:v1.37.0@sha256:a1ed56cfb0e7b93589bdf97c8cd566405a265939e3620fc4f5de89adff580ae5 \
  --kubeconfig $KC --wait 120s
curl -fsSL -o $S/bin/clusterctl https://github.com/kubernetes-sigs/cluster-api/releases/download/v1.14.3/clusterctl-linux-amd64 && chmod +x $S/bin/clusterctl
CLUSTER_TOPOLOGY=true KUBECONFIG=$KC $S/bin/clusterctl init --infrastructure docker --wait-providers
for d in capi-system/capi-controller-manager capi-kubeadm-bootstrap-system/capi-kubeadm-bootstrap-controller-manager \
         capi-kubeadm-control-plane-system/capi-kubeadm-control-plane-controller-manager capd-system/capd-controller-manager; do
  kubectl --kubeconfig $KC -n ${d%/*} rollout status deployment/${d#*/} --timeout=300s
done
export CAPI_PROOF_KUBECONFIG=$KC
```

Task 8 deletes it with `kind delete cluster --name capi-proof`, unless the user keeps it for the build.

---

### Task 4: S1 on CAPD, changing worker selectors to `"*"` rolls nothing

**Files:**
- Create:
  - `internal/capi/proof_env_test.go`: the guard and helpers shared by the proof tests;
  - `internal/capi/selector_proof_test.go`.

**Interfaces:**
- Produces, for Tasks 5–6:

```go
func checkProofContext(kubeconfigPath string) error // nil only when current-context == "kind-capi-proof"
func proofKubeconfig(t *testing.T) string            // skip when CAPI_PROOF_KUBECONFIG unset; t.Fatal on checkProofContext error
func proofClient(t *testing.T, cfg *rest.Config, manager string) *ObjectClient // NewObjectClient(&Cluster{RESTConfig: cfg}, manager)
func proofNamespace(t *testing.T, c *ObjectClient) string
	// creates "proof-" + 8 hex of sha256(t.Name()); t.Cleanup deletes every Cluster in it,
	// WaitForDeletion bounded 5m each, then the namespace
func proofDockerClass(t *testing.T, ns string, workers ...string) GenerateOptions
	// class mode, docker infrastructure + kubeadm control plane and bootstrap, KubernetesVersion "v1.37.0",
	// one ClassSpec variable "preCommands" (array of string) and one patch "preCommands" adding
	// /spec/template/spec/preKubeadmCommands to the KubeadmConfigTemplate of the worker classes
	// selected by machineDeploymentClass.names = workers; ClassSpec.Workers = one entry per name;
	// Variables {"preCommands": ["echo proof"]}; ControlPlane.Replicas 1
func proofRender(t *testing.T, opts GenerateOptions) []*unstructured.Unstructured
	// NewManifestGenerator(NewCRDKindResolver()).Render(ctx, &Cluster{KubeconfigPath: proofKubeconfig(t)}, opts), decoded
func topologyEntry(ns, cluster, name, class string, replicas int64, overrides map[string]any) *unstructured.Unstructured
	// the Cluster apply naming one spec.topology.workers.machineDeployments entry (shape: capi/machine_deployment_render.go:386-390)
```

- [ ] **Step 1: Write the guard test**

```go
func TestCheckProofContext(t *testing.T) {
	// kubeconfigs in t.TempDir() with current-context "admin@talos", "kind-clustarr",
	// "kind-capi-proof" and none: only "kind-capi-proof" returns nil; each error names the context found
}
```

- [ ] **Step 2: Run it and see it fail**

Run: `go test ./internal/capi -run TestCheckProofContext`. Expect FAIL (undefined).

- [ ] **Step 3: Implement `proof_env_test.go`**

- [ ] **Step 4: Run Step 2 again**

Expect PASS. Also run `go test ./internal/capi` with `CAPI_PROOF_KUBECONFIG` unset, and expect the proof tests to be SKIPPED.

- [ ] **Step 5: Write the selector proof**

```go
func TestProof_WorkerSelectorWildcardRollsNothing(t *testing.T) {
	// 1. apply proofRender(proofDockerClass(ns, "md-0")) under "proof/cluster",
	//    then topologyEntry(..., "md-0", "md-0", 0, nil) under "proof/pool/md-0"
	// 2. wait (≤10m) for the MachineDeployment labelled topology.cluster.x-k8s.io/deployment-name=md-0;
	//    its bootstrap template's spec.template.spec.preKubeadmCommands == ["echo proof"] (the patch applied)
	//    record: MD spec.template.spec.infrastructureRef.name, .bootstrap.configRef.name,
	//    the MachineSet names, the KCP's machineTemplate infrastructure ref name
	// 3. re-apply the ClusterClass with every worker selector names = ["*"] under "proof/cluster"
	// 4. wait (≤3m) for ClusterClass status.observedGeneration == metadata.generation, then 90s
	// 5. every recorded name is unchanged, no new MachineSet, and the bootstrap template still has ["echo proof"]
	// 6. positive control: change the Cluster's topology variable preCommands to ["echo changed"] under
	//    "proof/cluster"; within 3m the MD's bootstrap configRef name differs (the test can see a roll)
}
```

- [ ] **Step 6: Run against the proof cluster**

Run: `CAPI_PROOF_KUBECONFIG=$KC go test ./internal/capi -run TestProof_WorkerSelectorWildcardRollsNothing -v -timeout 30m`. Run it in the background and check it every 2–3 minutes.
- **Expected:** PASS. A roll in step 5 refutes S1's CAPD half; record it.
- **Finally:** `kubectl --kubeconfig $KC get clusters -A` shows none.

- [ ] **Step 7: Format, lint, commit**

```bash
make fmt && if ! rtk proxy golangci-lint run ./internal/capi/... ; then echo LINT FAILED; fi
git add internal/capi/proof_env_test.go internal/capi/selector_proof_test.go
git diff --cached --stat && git commit -m "Proof S1: a wildcard worker selector rolls no MachineDeployment"
```

---

### Task 5: S2, pools share one ClusterClass

**Files:**
- Create: `internal/capi/shared_class_proof_test.go`

**Interfaces:**
- Consumes: Task 4's helpers.
- Produces, for Task 6:

```go
func poolObjects(t *testing.T, opts GenerateOptions, class string) (entry map[string]any, templates []*unstructured.Unstructured)
	// renders opts with only this worker class and returns its spec.workers.machineDeployments entry and its two templates
func classEntryApply(ns, class string, entries ...map[string]any) *unstructured.Unstructured
	// a ClusterClass apply carrying only spec.workers.machineDeployments = entries ([] releases this manager's entry)
func addPool(t *testing.T, c *ObjectClient, opts GenerateOptions, ns, cluster, class string)    // templates → class entry → topology entry; waits for the MD (≤10m)
func removePool(t *testing.T, c *ObjectClient, opts GenerateOptions, ns, cluster, class string) // topology removal → WaitForDeletion of the MD (≤5m) → class entry [] → delete templates
```

`c` is a client under `"proof/pool/" + class`. The topology removal is shaped as `renderTopologyRemoval` is (`capi/machine_deployment_render.go:395`).

- [ ] **Step 1: Write the test**

```go
func TestProof_PoolsShareTheClusterClass(t *testing.T) {
	// a. "proof/cluster" applies proofDockerClass(ns) with NO workers (the "*" worker patch present)
	//    and a topology without workers: no error (the webhook accepts "*" with no worker class); the Cluster's
	//    TopologyReconciled condition becomes True (≤10m)
	// b. addPool md-a, addPool md-b, each under its own manager
	// c. "proof/cluster" re-applies the class (no workers): entries md-a and md-b are both still present
	// d. wrong order: "proof/pool/md-b" applies classEntryApply(ns, class) with no entries while md-b's
	//    topology entry exists -> error whose message contains "md-b" (validateRemovedMachineDeploymentClassesAreNotUsed)
	// e. removePool md-b: succeeds; md-a's entry and MD are untouched
	// f. hand-over (the §10 migration): "proof/cluster" applies the class WITH worker md-c (the v6 shape);
	//    "proof/pool/md-c" applies the identical entry without force: no conflict; "proof/cluster" re-applies
	//    without md-c: the entry stays, and its managedFields owners are exactly ["proof/pool/md-c"]
}
```

- [ ] **Step 2: Run against the proof cluster**

Run: `CAPI_PROOF_KUBECONFIG=$KC go test ./internal/capi -run TestProof_PoolsShareTheClusterClass -v -timeout 40m`. Run it in the background with bounded checks.
- **Expected:** PASS.
- **Any failing step is a finding:** record the step letter and the API server's message verbatim. A failure in (a) means a v7 cluster cannot be created before its first pool, and Task 8 must say so.
- **Finally:** `kubectl --kubeconfig $KC get clusters -A` shows none.

- [ ] **Step 3: Format, lint, commit**

```bash
make fmt && if ! rtk proxy golangci-lint run ./internal/capi/... ; then echo LINT FAILED; fi
git add internal/capi/shared_class_proof_test.go && git diff --cached --stat
git commit -m "Proof S2: pools own their entries of a shared ClusterClass"
```

---

### Task 6: S4, the scoped token is enough

**Files:**
- Create: `internal/capi/scoped_token_proof_test.go`

**Interfaces:**
- Consumes: Tasks 4–5 helpers.
- Produces, for Task 8 and the build plan:

```go
func poolRole(ns string) *unstructured.Unstructured // rbac.authorization.k8s.io/v1 Role "capi-pool"
func tokenConfig(t *testing.T, admin *ObjectClient, ns string) *rest.Config
	// creates ServiceAccount "capi-pool", Role + RoleBinding, and Secret "capi-pool-token"
	// (type kubernetes.io/service-account-token, annotation kubernetes.io/service-account.name: capi-pool);
	// waits (≤60s) for data.token; returns a rest.Config with the kind server, its CA and the token only
```

`poolRole` rules, as spec §7 states them. Verbs are `get, list, watch, create, patch, update, delete` unless noted.
- `cluster.x-k8s.io`:
  - `clusters` and `clusterclasses`: all verbs;
  - `machinedeployments`, `machinesets`, `machines` and `machinehealthchecks`: `get, list, watch`.
- `infrastructure.cluster.x-k8s.io`: `dockermachinetemplates`, `tinkerbellmachinetemplates`, `hardware`.
- `bootstrap.cluster.x-k8s.io`: `kubeadmconfigtemplates`, `talosconfigtemplates`.
- Core (`""`): `secrets`.
- `ipam.cluster.x-k8s.io`: `ipaddressclaims` and `ipaddresses`, `get, list, watch`.

- [ ] **Step 1: Write the test**

```go
func TestProof_ScopedTokenRunsAPool(t *testing.T) {
	// set up the cluster as Task 5 step (a) with the admin client
	// 1. namespaced Role only: run addPool md-t with proofClient(t, tokenConfig(...), "proof/pool/md-t");
	//    collect every Forbidden error (verb, group, resource) with t.Logf; do not fail on them
	// 2. if any were for customresourcedefinitions (the KindCatalog lists CRDs, which are cluster scoped),
	//    add ClusterRole "capi-pool-crd-read" (apiextensions.k8s.io customresourcedefinitions get/list/watch)
	//    and its binding, then repeat
	// 3. with the final rule set: addPool md-t and removePool md-t succeed;
	//    the token client can Get Secret "<cluster>-kubeconfig" (what ephemeral capi_kubeconfig reads)
	// 4. the ServiceAccount's .secrets does not list "capi-pool-token"
}
```

- [ ] **Step 2: Run against the proof cluster**

Run: `CAPI_PROOF_KUBECONFIG=$KC go test ./internal/capi -run TestProof_ScopedTokenRunsAPool -v -timeout 40m`.
- **Expected:** PASS.
- **Record for Task 8:** the logged denials of step 1, which are the exact difference between §7's Role and the rules needed.
- **Finally:** `kubectl --kubeconfig $KC get clusters -A` shows none.

- [ ] **Step 3: Check the cleaner against its source**

Read `pkg/controller/serviceaccount/legacy_serviceaccount_token_cleaner.go` of kubernetes/kubernetes at the tag of the proof cluster's kube version. Fetch it from GitHub's raw content, since it is public source and nothing private is sent. Write down the condition it uses to pick a Secret, and whether a Secret not listed in the ServiceAccount's `.secrets` can match. That answers "survives `LegacyServiceAccountTokenCleanUp`" for Task 8.

- [ ] **Step 4: Format, lint, commit**

```bash
make fmt && if ! rtk proxy golangci-lint run ./internal/capi/... ; then echo LINT FAILED; fi
git add internal/capi/scoped_token_proof_test.go && git diff --cached --stat
git commit -m "Proof S4: a pool's operations through a namespaced ServiceAccount token"
```

---

### Task 7: S5, what a single configuration can plan

**Files:**
- Create in `docs/superpowers/proofs/s5-single-configuration/`:
  - `main.tf`;
  - `chart/Chart.yaml`;
  - `chart/templates/configmap.yaml`;
  - `RESULTS.md`.

**Interfaces:**
- Produces: `RESULTS.md`, which Task 8 cites.

- [ ] **Step 1: Write the configuration**

`main.tf`:
- **Providers:** `required_providers` with `capi` (the dev override) and `hashicorp/helm`, pinned to the latest 3.x (look it up with the Terraform registry's `get_latest_provider_version` for hashicorp/helm).
- **`capi_cluster "proof"`:** `management.kubernetes.config_path = var.kubeconfig` (the proof cluster), with the docker configuration `capi/dependents_acc_test.go` uses for its `capi_cluster`.
- **`ephemeral "capi_kubeconfig" "proof"`:** `{ cluster = capi_cluster.proof.ref }`.
- **`provider "helm"`:** `kubernetes = { host, cluster_ca_certificate, client_certificate, client_key }` from the ephemeral.
- **`helm_release "proof"`:** `{ name = "proof", chart = "${path.module}/chart", wait = false }`.

The chart is one ConfigMap.

- [ ] **Step 2: Build and run on Terraform 1.15.9**

```bash
GOBIN=$SCRATCH/bin go install . && export TF_CLI_CONFIG_FILE=$SCRATCH/dev.tfrc
cd docs/superpowers/proofs/s5-single-configuration
terraform init && terraform plan -var kubeconfig=$KC -out $SCRATCH/s5.plan   # record: succeeds? what helm_release plans
terraform apply $SCRATCH/s5.plan                                             # applies only to the local proof cluster
terraform plan -var kubeconfig=$KC -detailed-exitcode                        # record: exit 0 (empty) or 2 (what)
terraform destroy -var kubeconfig=$KC -auto-approve                          # record: order and outcome
```

- [ ] **Step 3: Repeat on the latest Terraform 1.11 patch**

Download it from releases.hashicorp.com into `$SCRATCH/tf-1.11/` and run the same four commands.

- [ ] **Step 4: Write `RESULTS.md`**

Cover, for each Terraform version:
- each command's outcome and its key output lines, with no sensitive values;
- what the first plan did with `helm_release` while the cluster did not exist;
- whether one apply finished the job, or the second stage needs its own configuration (and how that configuration reads the cluster: `ref` from remote state or a data source).

- [ ] **Step 5: Commit**

```bash
git add docs/superpowers/proofs/s5-single-configuration && git diff --cached --stat
git commit -m "Proof S5: capi_cluster, the kubeconfig ephemeral and helm in one configuration"
```

---

### Task 8: Proofs report and spec amendments

**Files:**
- Create: `docs/superpowers/specs/2026-12-03-cluster-and-node-pools-proofs.md`
- Modify:
  - `docs/superpowers/specs/2026-12-03-cluster-and-node-pools-design.md`: §11 gains a Result column, plus each section a failed or adjusted proof changes;
  - `.claude/CLAUDE.md` §5 Tests: one line on the proof tests (`CAPI_PROOF_KUBECONFIG`, the `kind-capi-proof` guard, where the fixture came from).

**Interfaces:**
- Consumes: the results recorded in Tasks 1–7.

- [ ] **Step 1: Write the report**

One section per proof, each with:
- the question;
- pass or fail;
- the evidence (test name, commit, the verbatim message where one failed);
- the design consequence.

It must name:
- the Role from S4, and the ClusterRole if one was needed;
- whether pool affinity stays variant-based (S1);
- S3's outcome for `bmc.password`;
- S5's second stage.

- [ ] **Step 2: Amend the spec**

Change only what a proof decided, for example:
- §2's pool `machines` comment if affinity stays variant-based;
- §5.1's `bmc` if S3 failed;
- §7's Role if S4 needed more.

Every amendment cites the report section.

- [ ] **Step 3: Tear down**

Ask the user whether to keep `capi-proof` for the build. If they say no:

```bash
kind delete cluster --name capi-proof
```

- [ ] **Step 4: Run the whole suite without the proof cluster**

Run: `env -u CAPI_PROOF_KUBECONFIG make test`. Expect PASS with the CAPD proofs SKIPPED.

- [ ] **Step 5: Commit**

```bash
git add docs/superpowers/specs .claude/CLAUDE.md && git diff --cached --stat
git commit -m "Proofs S1-S5: results, and the spec amended where they decided"
```
