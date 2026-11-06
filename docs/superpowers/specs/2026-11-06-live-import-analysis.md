# Importing `tinkerbell/talos`: a live analysis

Status: analysis, 2026-11-06. It covers how each object of the running Talos-on-Tinkerbell
cluster would be imported into this provider so that the first plan is a no-op, with every
attribute it can hold filled from the live data.

Code references are to `865256d`. That commit is `be786af` plus `capi_cluster` import (spec
`2026-11-06-cluster-import-design.md`). The HCL counterpart of this cluster is
`examples/talos-tinkerbell-cluster`.

## Method

- **The cluster was only read.** Every call was `kubectl get` or `kubectl api-resources` on
  context `admin@talos`. The JSON dumps, with managedFields, are in the session scratchpad
  (`scratchpad/live/`). Secrets were saved as names and key names only.
- **`capi_cluster` was checked end to end on the live cluster**: `terraform plan` with an
  `import` block, through a local build (`dev_overrides`). A plan with import blocks performs
  ImportResourceState, ReadResource and PlanResourceChange, and all three only read.
- **Every other resource** was checked against its code paths. A Go test fed the live objects
  through the provider's own hashing, rendering and Read code (`capi/zz_live_import_test.go`
  in the analysis worktree `.claude/worktrees/agent-a5d522cbb2158b0ee`). No live plan was run
  for these.

## 1. Verdicts

| Live objects | Resource | Import ID | First plan today | After the fixes in §4 |
| --- | --- | --- | --- | --- |
| Cluster `talos` (topology, class `talos`) | `capi_cluster` | `tinkerbell/talos` | **no-op, verified live** (see §2) | – |
| ClusterClass `talos` | `capi_cluster_class` | `tinkerbell/talos` | update: the template refs change (cascade from the templates) | no-op once the HCL carries the 5 variables and 5 patches |
| TinkerbellClusterTemplate `talos` | `capi_machine_template` (`role = "cluster"`) | `tinkerbell/talos` | update: renamed `talos-9e458ff9` | no-op (fix 1) |
| TinkerbellMachineTemplates `talos-control-plane-b4208916`, `talos-workers-amd64{,-amd,-intel}-<hash>` | `capi_machine_template` | `tinkerbell/<object name>` | update: new revision name. Writing `name` as the logical name **replaces**, and the destroy fails because the template is referenced | no-op (fix 1) |
| TalosControlPlaneTemplate `talos-control-plane-6a6cbe77` | `capi_control_plane_template` | `tinkerbell/talos-control-plane-6a6cbe77` | update | no-op (fix 1) |
| TalosConfigTemplates `talos-workers-*-881530ab` (3) | `capi_bootstrap_template` | `tinkerbell/<object name>` | update | no-op (fix 1) |
| topology workers `amd64`, `amd64-amd`, `amd64-intel` | `capi_machine_deployment` | `tinkerbell/talos/<name>` | no-op **only if** the HCL omits `class.variables`, `autoscaling` and `rollout`, because import leaves them null | no-op with them (fix 2) |
| Hardware + rufio Machine + BMC Secret (8 nodes) | `capi_hardware` | `tinkerbell/<hardware>` | update, unavoidable | no-op (fix 3) |
| UniFi `Instance unifi` | `capi_object` | `Instance:tinkerbell/unifi` | **no-op** with the exact spec | – |
| UniFi `IPPool talos-nodes` | `capi_object` | `IPPool:tinkerbell/talos-nodes` | **no-op** without `labels` (import leaves them null) | – |
| HelmChartProxies (17) | `capi_helm_chart_proxy` | `tinkerbell/<name>` | **no-op** without `options`; with a configured `timeout` the plan never settles (see fix 5) | no-op with `options` (fix 5) |
| ClusterResourceSets (12) | `capi_cluster_resource_set` | `tinkerbell/<name>` | update: the content cannot be represented | no-op (fix 4) |
| MachineHealthChecks | `capi_machine_health_check` | – | none exist | – |
| Cluster API Operator providers (6) | `capi_provider` | – | **not importable, and import or refresh writes to the cluster** | fix 6 |

The rest has no resource:

- the Operator provider objects, and `unifi-credentials`, which needs the `kubernetes`
  provider;
- Secrets no resource can adopt under their live names: the CRS holders and the 8 BMC
  `<hardware>-auth` Secrets;
- the controller-made objects (topology clones, MachineDeployments and Machines,
  `TalosControlPlane talos-tmmq7`, `TinkerbellCluster talos-5lcwb`, IPAM claims,
  HelmReleaseProxies, ExtensionConfig).

## 2. `capi_cluster` (implemented and verified live)

Import reads `tinkerbell/talos` into:

```hcl
resource "capi_cluster" "talos" {
  name               = "talos"
  namespace          = "tinkerbell"
  kubernetes_version = "v1.37.0"
  class              = { name = "talos", namespace = "tinkerbell" }   # = capi_cluster_class.this.ref
  control_plane      = { replicas = 3 }
  network = {
    control_plane_endpoint = { host = "10.1.40.100", port = 6443 }
    pods                   = { cidr_blocks = ["10.42.0.0/16"] }
    services               = { cidr_blocks = ["10.43.0.0/16"] }
  }
  wait = { conditions = ["Available"] }
}
```

Live plans:

| Configuration | Plan |
| --- | --- |
| generated (`-generate-config-out`) | `1 to import, 0 to add, 0 to change, 0 to destroy` |
| the example module's `cluster.tf`, without `timeouts` | `1 to import, 0 to add, 0 to change, 0 to destroy` |
| the same with `timeouts = { create = "90m", update = "90m" }` | `1 to change`. `+ timeouts` is the only configured change; the computed attributes show as unknown because any update re-marks them |

Caveats:

- **It manages itself.** The provider block and the `talos-kubeconfig` Secret reach the same
  `kube-system` namespace, and the import warns. It is imported as externally managed, so
  `terraform destroy` would delete the Cluster object on itself. Self-managed import
  (cluster-import spec §6, part 3) is the prerequisite for letting this resource own the
  cluster's lifecycle.
- **It is paused.** `spec.paused = true` was set by `kubectl-patch` on 2026-11-05. Status shows
  a control-plane machine draining and the control-plane machines not up to date. The
  resource neither represents nor touches `paused`.
- **The topology `variables` (5) and `workers` (3) are owned by the `terraform` field manager**
  (cluster-bootstrap's server-side apply), and `capi_cluster` does not represent them.
  Applying leaves them alone, because SSA keeps other managers' fields.
- **The first apply** (for `timeouts`, say) runs the adoption check
  (`classRef` `talos` = `talos`) and then server-side applies the same values. That only adds
  `terraform-provider-capi` as a co-owner of `clusterNetwork`, `controlPlaneEndpoint` and
  `topology.{version,classRef,controlPlane}`.
- **Provider block:** `kubernetes.config_path` does not expand `~`. The example README's
  `config_path = "~/.kube/talos"` fails with `stat ~/.kube/talos: no such file or directory`.

## 3. The other resources in detail

### Templates (5 TinkerbellMachineTemplate/ClusterTemplate, 1 TalosControlPlaneTemplate, 3 TalosConfigTemplates)

cluster-bootstrap named revisions `<name>-<sha256(json(inner spec))[:8]>`. This provider hashes
the wrapped spec `{"template":{"spec": inner}}` (`template_resource.go:309`, `templateSpec`).

The Go test recomputed every name from the live specs:

- each suffix equals the hash of the inner spec, so **no field differs** and the server added
  no defaults;
- only the hash input differs (for example, `talos-control-plane-b4208916` would be planned as
  `…-f747b5b0`);
- `talos` has no suffix at all.

Import also keeps the whole object name as the logical `name` (`:926-929`). Every template
therefore plans a new revision, which then moves the class's refs.

The live inner specs are not the example's values: the `templateInline` strings run 5425 and
2446 characters. The HCL `spec` has to be the live spec verbatim.

### ClusterClass

Its refs equal the template refs, and its variables and patches round-trip unchanged (both
verified by the test). Read copies the live variables and patches back
(`cluster_class_resource.go:598-607`). The example declares none, so with it the plan never
converges; the HCL has to carry all five of each.

### Node groups

Import sets `class.variables`, `autoscaling` and `rollout` to null
(`machine_deployment_resource.go:1149-1170`), and Read never fills them. Rendering the faithful
values reproduces each live entry exactly (verified by the test).

The entries are owned by `terraform`. `capi_machine_deployment` applies with `force=true` under
its own manager, which makes it a co-owner. Removing an entry then cannot drop it while
`terraform` still owns it, so Delete waits for the MachineDeployment to vanish and times out.
That is inferred from SSA semantics.

### Hardware

- `readBMC` looks for `<hardware>-bmc-auth` (`internal/capi/inventory.go:159`). The live
  Secrets are `<hardware>-auth`, so the credentials import as null, and `bmc` cannot then be
  configured to match. Leaving `bmc` out instead makes the update delete the rufio Machine
  (`hardware_resource.go:550-561`).
- The cluster name is an *annotation* on the live objects; the code reads a label
  (`hardware_resource.go:319`).
- Read copies the IPAM-assigned IP into state whenever the configuration leaves it out
  (`:369-381`), a permanent diff even without an import. Read also overwrites `adopted`
  (`:421`).

### HelmChartProxies

Import leaves `options` null, and Read fills it only when it is configured. Separately, Read
rewrites `options.timeout` into Go's duration form (`helm_chart_proxy_resource.go:1130`): live
`"5m"` reads back as `"5m0s"`, so a configured `"5m"` differs forever. `release.values` has
to equal the live `valuesTemplate` byte for byte.

### ClusterResourceSets

Each live set references one Secret holding one key per document. `readHolders` reads only the
key `manifest.yaml` (`cluster_resource_set_resource.go:1266`), so state becomes
`secrets = [""]`. The HCL also has to set `strategy = "Reconcile"`, because the default
(`ApplyOnce`) requires replacement.

### Providers

- **There is no clusterctl inventory on this cluster.** The providers are Cluster API Operator
  objects: `CoreProvider/cluster-api` v1.14.4, `BootstrapProvider/talos` v0.10.1,
  `ControlPlaneProvider/talos` v0.11.0, `InfrastructureProvider/tinkerbell` v0.7.9,
  `AddonProvider/helm` v0.6.4 and `IPAMProvider/unifi` v0.4.1. The CRD
  `providers.clusterctl.cluster.x-k8s.io` does not exist.
- **`capi_provider` import and Read write to the cluster.** Both call `installedProviders`
  (`internal/capi/installer.go:43`), which runs `EnsureCustomResourceDefinitions` and so
  creates that CRD before the import then fails. **Keep `capi_provider` out of any plan
  against this cluster.**

## 4. Fixes, in order of value

1. **Templates.**
   - In ModifyPlan, keep the prior `object_name` and `revision` when `name`, `namespace` and
     `spec` are unchanged.
   - On import, strip a trailing `-<8 hex>` from an unlabelled object to get the logical
     name.
   - `converge`/`render` use the planned `object_name`; `Delete` and `collect` handle an
     unlabelled current revision.

   A prototype of the first two makes all 9 templates no-op, and a changed spec still gets a
   new revision. It is uncommitted in the analysis worktree. Hashing only the inner spec is
   the alternative: it reproduces 8 of the 9 names, but renames every revision this provider
   has already created.
2. **Node groups:** import and Read take `variables.overrides`, the autoscaler annotations,
   `rollout.strategy` and metadata from the topology entry.
3. **Hardware:**
   - `readBMC` follows the rufio Machine's `spec.connection.authSecretRef`;
   - the cluster name is read from the annotation as well as the label;
   - Read keeps configured-null addresses null;
   - Read does not overwrite `adopted`.
4. **ClusterResourceSets:** `readHolders` joins every data key of a holder, sorted, as one
   multi-document YAML.
5. **HelmChartProxies:** import seeds `options` from live; Read keeps the configured `timeout`
   string when the durations are equal.
6. **`capi_provider`:**
   - read paths check for the inventory CRD and return an empty list instead of creating it;
   - Operator-managed providers (the `operator.cluster.x-k8s.io` kinds) are new work.
7. **`capi_cluster` part 3 (self-managed import)**, before this resource may own the cluster's
   lifecycle, and part 4 (`bootstrap` replace, Read drift, the timeouts-only update).
8. **Provider block:** expand `~` in `kubernetes.config_path`.

## 5. Field ownership: the first real apply

cluster-bootstrap applied every user-declared object as field manager `terraform`. This
provider applies as `terraform-provider-capi` (one manager per node group). A plan does not
care. An apply that sets a value `terraform` owns differently either fails with a conflict
(`force=false` resources) or takes it over (`force=true`). A value this provider later stops
setting stays, because `terraform` still owns it.

Before the first apply that changes anything, managedFields should move from `terraform` to the
new managers: one rewrite per object, the `csaupgrade` pattern. That is a write, and belongs in
a deliberate migration step, not in import.

## 6. Runbook (after fixes 1–6)

1. Remove `capi_provider` from the configuration. The providers stay with the operator.
2. Write `import` blocks with the IDs in §1. Bring every value into the HCL from the live
   objects: template specs verbatim, all class variables and patches, the node-group
   variables, autoscaling and rollout, the HelmChartProxy values, CRS documents with
   `strategy = "Reconcile"`, and the hardware addresses and BMC `host:port`.
3. Leave `timeouts` out of the first plan, since it is configuration-only. Plan, expect
   `0 to change`, apply the imports, then add `timeouts`.
4. Migrate field ownership (§5) before any real change.
5. Leave `capi_cluster` out of destroy plans until self-managed import exists.

## 7. Verified and inferred

- **Verified:**
  - live: the object facts, managers and names from the dumps, and the `capi_cluster` plans
    in §2;
  - by test: the template hashes, the class ref/variable/patch round trip, the node-group
    rendering, and the template prototype's no-op;
  - in code: the hardware secret name and annotation, the HelmChartProxy timeout rewrite, the
    CRS key, and the `capi_provider` CRD write.
- **Inferred:** framework plan semantics for the resources not planned live, SSA co-ownership
  effects, and CAPI's handling of a ref change while the Cluster is paused.
