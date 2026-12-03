# Cluster and node pools: proof results (S1–S5)

The design (`2026-12-03-cluster-and-node-pools-design.md`, §11) set five proofs to run
before the build. This report gives each one's result, its evidence and what it changes in
the design. Plan: `docs/superpowers/plans/2026-12-03-cluster-and-node-pools-proofs.md`.

Environment: Terraform 1.15.9 and 1.11.4, terraform-plugin-framework v1.19.0. The proofs ran
on a kind cluster `capi-proof` (Kubernetes v1.37.0, docker socket mounted, etcd
`--unsafe-no-fsync`) with Cluster API v1.14.4 and CAPD, installed by clusterctl v1.14.3.
Live talos was only read, with `kubectl get`.

| | Question | Result | Design change |
| --- | --- | --- | --- |
| S1 | Can `tinkerbell_talos` render the live talos class? | **Pass** | Pools keep variant-based affinity; the example's control-plane rollout is `RollingUpdate` |
| S2 | Can pools share one ClusterClass? | **Pass, with a finding** | `capi_cluster` renders a placeholder worker class |
| S3 | Write-only credentials in a map nested attribute | **Pass** | `machines` is never Computed |
| S4 | Is the scoped token enough? | **Pass, with one addition** | A read-only ClusterRole on CRDs beside the Role |
| S5 | What can a single configuration plan? | **Pass**: one apply on 1.11 and 1.15 | `helm_release` can share the cluster's configuration; the second stage is for `kubernetes_manifest` |

Two existing provider bugs surfaced along the way. They are outside the proofs, but the
build plan has to fix them (§6).

## 1. S1: the stack renders the live class

**Question.** Can a typed `tinkerbell_talos` configuration reproduce the live talos
ClusterClass and its templates, so that import plans no change? And does rewriting the
worker selectors from names to `"*"` roll anything?

**Result: pass.**

- **Render** (`TestTinkerbellTalosStack_RendersLiveClass`, commit `1e9c24c`).
  `TinkerbellTalosStack` with three `TinkerbellTalosPool`s renders all 10 live objects byte
  for byte, under their live names: the ClusterClass, with worker selectors normalised to
  `"*"`, and its 9 templates. The fixture is the live class and its templates, captured
  read-only on 2026-12-03 with values redacted (`internal/capi/testdata/live/talos/`, commit
  `9e6020f`). `TestLiveTalosFixture_CarriesNoValues` keeps it value-free.
- **CAPD** (`TestProof_WorkerSelectorWildcardRollsNothing`, commit `8edf5e9`). A class whose
  worker patch names `md-0` is rewritten to select `"*"`. md-0's infrastructure and bootstrap
  templates, its MachineSets and the control plane's machine template are unchanged 90 s
  after the class is reconciled. A variable change afterwards rotates md-0's bootstrap
  template, which shows the test can see a roll.

**Design consequences.**

- **Pool affinity stays variant-based.** The live worker templates select Hardware by role
  and `variant`, and `amd64` also accepts auto-discovered boards. When the test's pool
  affinity was changed, the template was rendered as `talos-amd64-amd-94a0de68` instead of
  its live name, and a new template name rolls every machine in the pool. So `capi_node_pool` renders the variant affinity, with an `allow_discovered`
  setting.
- **The live control-plane rollout is `RollingUpdate`**, not `OnDelete` as the design's §2
  example had it. The live install Task is `talos-install`, and the TinkerbellClusterTemplate
  spec is empty.
- **Live template names are cluster-bootstrap's**, for example
  `talos-workers-amd64-881530ab`, `talos-control-plane-8884ddc1` and ClusterTemplate
  `talos`. Import keeps them through the recorded names (`Recorded`), and the generator
  keeps a recorded name while the hash matches.

## 2. S2: pools share one ClusterClass

**Question.** Can each pool own its own entry in the ClusterClass's worker classes and in the
Cluster's topology, under its own field manager, while `capi_cluster` applies the rest of the
class?

**Result: pass, with a finding** (`TestProof_PoolsShareTheClusterClass`, commit `757fde4`).

| Step | What happened |
| --- | --- |
| a | A class with no worker class and a worker patch selecting `"*"` is **refused** (below). The same cluster without its worker patch is accepted and reaches `TopologyReconciled`. |
| b | Two pools, `md-a` and `md-b`, each add their templates, their worker class entry and their topology entry under `proof/pool/<name>`. |
| c | `capi_cluster`'s apply, now with the `"*"` patch and still no workers, leaves both entries in place. |
| d | Removing `md-b`'s worker class while its topology entry exists is refused: `MachineDeploymentClass "md-b" cannot be deleted because it is used by Cluster "proof"`. |
| e | The order in §5.3 (topology entry, wait for the MachineDeployment to go, class entry, templates) removes md-b and leaves md-a alone. |
| f | Hand-over (§10): the cluster owns md-c's entry, the pool applies the same entry without force, and the cluster lets go. md-c's entry is then owned by `proof/pool/md-c` alone. |
| f2 | The cluster adds a placeholder worker class while md-a runs, and the ClusterClass is reconciled. After 90 s, md-a's infrastructure and bootstrap templates and the control plane's machine template are unchanged, and md-a has no new MachineSet. The placeholder is then removed again. |
| g | Once md-a's topology entry and MachineDeployment are gone, removing md-a's class entry (the last worker class) is **refused** while the `"*"` patch remains. |
| h | With a placeholder worker class rendered by the cluster, md-a's entry goes, the class keeps the placeholder alone, and the Cluster reaches `TopologyReconciled`. |

The refusal in (a) and (g):

```
admission webhook "validation.clusterclass.cluster.x-k8s.io" denied the request:
ClusterClass.cluster.x-k8s.io "proof" is invalid:
spec.patches[0].definitions[0].selector.matchResources.machineDeploymentClass.names[0]:
Invalid value: "*": selector is enabled but matches neither the bootstrap ref nor the
infrastructure ref of a MachineDeployment class
```

The webhook requires every `machineDeploymentClass.names` entry, `"*"` included, to match at
least one worker class whose template kind fits (`validateSelectors` in cluster-api v1.14.0,
`core/webhooks/admission/patch_validation.go`). `spec.patches` is atomic, so a pool cannot
bring the patch with it.

**Design consequence.** `capi_cluster` renders one placeholder worker class of its own. Its
templates are the stack's worker templates, and no topology entry uses it, so it has no
machines. The `"*"` patches then always have a match. A cluster can be created before its
first pool, and its last pool can be removed. `capi_node_pool` refuses the placeholder's
name. Importing the live talos cluster therefore plans one change: the placeholder entry and
its two templates. Step (f2) shows on CAPD that adding it rolls no running pool. The talos
migration plan shows that change before any apply (design §10).

## 3. S3: a write-only password inside `machines`

**Question.** Does the framework accept `password_wo` (write-only) inside a map nested
attribute, and does Create and Update receive it?

**Result: pass** (`TestProof_WriteOnlyInsideMapNestedAttribute`, commit `f7b7898`, Terraform
1.15.9, framework v1.19.0). A test resource with `machines` (map nested) → `bmc` →
`password_wo` + `credentials_version`:

- starts, and Create reads the password from `req.Config`;
- the state and the plan hold null for `password_wo`;
- a `credentials_version` change plans an update that receives the new password;
- a password change alone plans nothing.

**Design consequence.** `bmc.password_wo` stays as §5.1 has it. The framework refuses a
write-only child under a map nested attribute that is Computed, or that is write-only
without all its children being write-only
(`resource/schema/map_nested_attribute.go:317-321`). So `machines` is Required or Optional,
never Optional+Computed.

## 4. S4: the scoped token

**Question.** Does a ServiceAccount token bound to §7's namespaced Role run every pool
operation, and does the token survive `LegacyServiceAccountTokenCleanUp`?

**Result: pass, with one addition** (`TestProof_ScopedTokenRunsAPool`, commit `369c8bc`).

With the Role alone, one operation in six was denied, and the test asserts exactly that
denial. It deletes any CRD-read binding a failed run left behind before it starts, since
such a binding would otherwise hide the denial on a re-run:

```
customresourcedefinitions.apiextensions.k8s.io is forbidden: User
"system:serviceaccount:<ns>:capi-pool" cannot list resource "customresourcedefinitions"
in API group "apiextensions.k8s.io" at the cluster scope
```

That denial is the kind catalog, which discovers kinds from CRDs (`KindCatalog`). The pool's
templates, its worker class entry, its topology entry, the MachineDeployment list and the
`<cluster>-kubeconfig` Secret all went through the Role. With the ClusterRole below added,
the token ran a whole pool lifecycle (remove, add, remove).

The rules, split by what CAPD exercised. Verbs are `get, list, watch, create, patch, update,
delete` unless noted.

- **Exercised by the token on CAPD** (Role `capi-pool`, in the cluster's namespace):
  - `cluster.x-k8s.io`: `clusters` and `clusterclasses`; `machinedeployments` with
    `get, list, watch`;
  - `infrastructure.cluster.x-k8s.io`: `dockermachinetemplates`;
  - `bootstrap.cluster.x-k8s.io`: `kubeadmconfigtemplates`;
  - core: `secrets`.
- **Exercised, cluster scoped** (ClusterRole `capi-pool-crd-read-<namespace>`, bound to
  the same ServiceAccount): `apiextensions.k8s.io` `customresourcedefinitions` with `get,
  list, watch`. The name carries the namespace so that two clusters on one management
  cluster do not share it.
- **In the Role but not exercised on CAPD**, so unproven until the build's talos tests:
  - `cluster.x-k8s.io` `machinesets`, `machines` and `machinehealthchecks` with `get, list,
    watch`;
  - `infrastructure.cluster.x-k8s.io` `tinkerbellmachinetemplates`;
  - `bootstrap.cluster.x-k8s.io` `talosconfigtemplates`;
  - `tinkerbell.org` `hardware`;
  - `bmc.tinkerbell.org` `machines` (rufio);
  - `ipam.cluster.x-k8s.io` `ipaddressclaims` and `ipaddresses` with `get, list, watch`.

  `TestPoolRole_CoversTheInventoryKinds` pins the Tinkerbell groups against the kinds the
  inventory renders (`internal/capi/inventory.go`). An earlier version of the Role put
  `hardware` in `infrastructure.cluster.x-k8s.io`, where no Hardware lives.

**The token survives the cleaner.** The token Secret is created by hand
(`kubernetes.io/service-account-token`, annotated with the ServiceAccount's name), so the
ServiceAccount's `.secrets` does not list it; the test checks that. Kubernetes v1.37.0's
cleaner skips any token Secret its ServiceAccount does not list ("can't determine if this is
an auto-generated token", `pkg/controller/serviceaccount/legacy_serviceaccount_token_cleaner.go`,
the `hasSecretReference` check at line 171). It never labels or deletes such a Secret.

**Design consequence.** §7 gains the CRD-read ClusterRole. It is the token's only
cluster-scoped permission, it reads schemas only, and nothing in it reaches another
namespace's objects.

## 5. S5: one configuration

**Question.** Can one configuration hold `capi_cluster`, the ephemeral `capi_kubeconfig` and
a `helm_release` that installs into the new cluster? What does the first plan do on
Terraform 1.11, and when is a second stage needed?

**Result: pass on Terraform 1.11.4 and 1.15.9**
(`docs/superpowers/proofs/s5-single-configuration/`, `RESULTS.md`, commit `8e425e3`).

- **First plan.** Both versions log `ephemeral.capi_kubeconfig.proof: Configuration unknown,
  deferring...` and plan both resources. `helm_release` is a plain create from the local
  chart, with only `id` and `metadata` unknown. Nothing contacts the workload cluster at
  plan time.
- **One apply finishes the job.** `capi_cluster` is created (1m15s on 1.11, 2m6s on 1.15),
  then the ephemeral opens and Helm installs (0s). The release's ConfigMap is on the
  workload cluster.
- **The next plan is empty** (`-detailed-exitcode` 0) on both versions. The ephemeral opens
  during that plan, and the refresh goes through it.
- **Destroy removes the release before the cluster.** The cluster's own deletion then hangs
  on the foreground-delete bug (§6) on both versions. On 1.15 it hit its 15 m bound:
  `cluster was not deleted within timeout: default/s5 still exists after 14m59.99910424s`.
  On 1.11 the stranded machine was released by hand, and the destroy finished.

**Design consequence.** §9's second stage is not needed for `helm_release`: it can live in
the cluster's configuration, configured from `capi_kubeconfig`. Not tested here:
`kubernetes_manifest`, which needs the API server and its CRDs at plan time, so it stays in
a second configuration as the kubernetes provider advises. That configuration reads the
cluster through `capi_cluster`'s `ref`, from remote state or a data source. The design's §2
example and §9 are amended to match.

## 6. Provider bugs found along the way

These exist in the current provider (v6). Neither one blocks a proof; the build plan fixes
both.

1. **A Cluster is deleted with foreground propagation.** `applier.Delete`
   (`internal/capi/applier.go:116`, capi_cluster's destroy) and `ObjectClient.Delete`
   (`internal/capi/objects.go:405`) do this.
   - **What happens:** the garbage collector then deletes the infrastructure cluster at the
     same time as the machines, instead of in the order Cluster API's own deletion follows.
     On CAPD, a DockerMachine whose DockerCluster has gone logs `DockerCluster is not
     available yet` and never removes its finalizer, so the Cluster stays `Deleting` for
     good.
   - **Where it was seen:** in the proof cleanup, stuck for more than 13 minutes, including
     after a CAPD restart, and in S5's `terraform destroy` (§5).
   - **Fix:** delete the Cluster with background propagation, and wait for it to go as
     today. The proof cleanup already does this and finishes in under a minute.
2. **Direct-mode kubeadm control planes render `kubeadmConfigSpec: {}`**
   (`providerDefaults`, `internal/capi/generate.go:602`).
   - **What happens:** Cluster API v1.14's KubeadmControlPlane CRD refuses it with
     `spec.kubeadmConfigSpec in body should have at least 1 properties`.
   - **Who hits it:** the acceptance test's `capi_cluster` (`capi/cluster_resource_test.go:68`)
     has this shape, and so did S5's first apply. The failed create left the Cluster, the
     DockerCluster and the DockerMachineTemplate on the management cluster with nothing in
     state; the next apply converged on them.
   - **For v7:** direct mode goes (§9), but `docker_kubeadm` must render a non-empty
     `kubeadmConfigSpec`.
