# `capi_cluster` import: state from the live cluster, no replacement

Status: design, 2026-11-06. Parts 1 and 2 are implemented alongside this spec; parts 3 and 4
are not. Code references are to `be786af`.

## 1. Problem

Before this change, `ImportState` wrote `id`, `name`, `namespace` and
`status.phase = "ready"`, and Read only refreshes `status`. It fetches the whole Cluster
object and keeps just its conditions and endpoint. A probe driving the real protocol server
(ImportState, then PlanResourceChange with a typical configuration) showed:

| Configuration | First plan after import |
| --- | --- |
| direct (`infrastructure`, `control_plane.provider`) | **replace** on `infrastructure.provider` and `control_plane.provider` |
| topology (`class`) | **replace**: ModifyPlan reads a null `class` as a direct→topology switch |
| self-managed | **replace**, plus `management.self_managed` |
| anything else that differs from the near-empty state | in-place update, which runs the whole create workflow again |

ValidateConfig requires `class`, or `infrastructure` with `control_plane.provider`. Every
valid configuration therefore planned a destroy-and-recreate of the cluster it had just
imported. The framework's `RequiresReplace` treats a null state value as a change.

There were more hazards behind that:

- **The first update re-points the Cluster.** It server-side-applies the generated objects
  with `Force: true`. Their names are fixed: `<name>` for the infrastructure cluster,
  `<name>-control-plane` for the control plane, and `<name>-control-plane-<hash>` for its own
  machine template. CAPI v1.14's webhook only forbids *removing* `infrastructureRef` and
  `controlPlaneRef`, not changing them. A cluster built under other names would be pointed at
  new, empty objects.
- **Import succeeded against an unreachable management cluster**: Read keeps state on any
  error except not-found.
- **A self-managed cluster** imported through its own kubeconfig lands as
  `self_managed = false`, and `destroy` then deletes the Cluster object on the cluster itself.

## 2. Goals

1. Import writes the state that Create would have stored for the canonical configuration of
   the live cluster, so the first plan for that configuration has no changes to the cluster.
2. A gap in imported state never plans a replacement.
3. The first apply after an import refuses to re-point the Cluster at objects other than the
   ones it has.
4. Import fails when the cluster cannot be read.

Not in this change: self-managed import (§6, part 3), and the `bootstrap` replacement and
drift on Read (§6, part 4).

## 3. Reading the live cluster (part 1)

`capi.ReadLiveCluster(ctx, client, namespace, name)` reads three things through the provider
block's management connection:

- the Cluster, at the core contract version from the CRD catalog;
- in direct mode, the control-plane object `controlPlaneRef` names and the machine template
  its `machineTemplate` references.

`LiveCluster.Inputs()` maps them onto the resource's inputs:

| Attribute | Source | Canonical form |
| --- | --- | --- |
| `kubernetes_version` | `spec.topology.version`; direct: the control plane's `spec.version` | as is |
| `network.control_plane_endpoint` | `spec.controlPlaneEndpoint.{host,port}` | port as stored (the generator always writes it, default 6443) |
| `network.pods` / `services` | `spec.clusterNetwork.{pods,services}.cidrBlocks` | null when absent |
| `network.service_domain` | `spec.clusterNetwork.serviceDomain` | null when absent |
| `class` | v1beta2 `spec.topology.classRef.{name,namespace}`; legacy `class` / `classNamespace` | namespace is the **effective** one (the Cluster's when unset), as `capi_cluster_class.ref` exports it |
| `control_plane.replicas` | `spec.topology.controlPlane.replicas`; direct: the control plane's `spec.replicas` | null when absent |
| `infrastructure.provider` | the `infrastructureRef` kind, looked up through the CRD's `cluster.x-k8s.io/provider` label (`infrastructure-<name>`) | clusterctl provider name |
| `control_plane.provider` | the `controlPlaneRef` kind, the same way (`control-plane-<name>`) | clusterctl provider name |
| `control_plane.machine_spec` | the machine template's `spec.template.spec`, **only if** its name is `<name>-control-plane-<specHash>`, the generator's own name | dynamic object |
| `control_plane.infrastructure` | otherwise, the machine template ref | `api_group`, `api_version` (from the catalog, as `capi_machine_template` resolves it), `kind`, `name`, `namespace`: what `capi_machine_template.ref` exports |

Some attributes stay null because the cluster cannot say what the configuration was:

- `infrastructure.spec` and `control_plane.spec`: the live specs carry controller and
  defaulted fields, and an update only applies what the configuration sets.
- `manifests`, `inventory`, `management.providers` and `management.bootstrap`.
- `timeouts`. The configuration's `timeouts` shows as an in-place change after import (as with
  any framework resource).

`wait` gets its default (`["Available"]`), as Create stores it. `management` stays null, so a
configuration without it matches.

Some things are not represented at all: topology `variables`, `workers`, and `metadata`.
Server-side apply leaves fields owned by other managers alone. On the first update, the
provider's manager (`terraform-provider-capi`) co-owns the fields it applies with the values
they already have. Workers belong to `capi_machine_deployment`.

## 4. Import state and the replacement guards (part 1)

- `ImportState` connects to the management cluster, reads it, and sets the full model with
  `status.phase = "ready"`. Read fills the rest of `status`. A missing connection, a missing
  Cluster, or a reference to a kind no installed provider owns is an **import error**
  (goal 4).
- `infrastructure.provider` and `control_plane.provider` use `RequiresReplaceIf` that does not
  fire when the state value is null. A null state value with a set plan happens only on an
  import, or on a class→direct switch, and the class rule covers the switch.
- The ModifyPlan `class` rule fires only when state records a mode (`class` or
  `infrastructure` set). States imported before this change record neither, and are then
  updated rather than replaced.

## 5. The first update (part 2)

`ImportState` sets the private key `import` (`{"v":1}`). While it is present, Update does the
following before running the workflow:

1. Renders the cluster from the plan with the manager's generator
   (`Manager.RenderCluster`, the same options `CreateCluster` uses).
2. Reads the live objects again and compares them (`capi.CheckAdoption`):
   - topology: `classRef` name and effective namespace;
   - direct: `infrastructureRef` and `controlPlaneRef` (group, kind, name), and the control
     plane's machine template ref (group, kind, name).
3. On a mismatch it fails with every difference and both names. Nothing is applied. The fix is
   to name the live objects in the configuration (`control_plane.infrastructure`), or to
   remove the resource from state.

A successful update clears the key. Later updates are ordinary.

**Self-management** is detected at import: the management cluster and the Cluster's own
kubeconfig Secret reach the same `kube-system` namespace (same UID). The import then warns that
the cluster manages itself, that it is imported as externally managed, and that `destroy`
would delete the Cluster object on the cluster itself. Full support is part 3.

## 6. Remaining work

- **Part 3, self-managed import.** On detection, set `management.self_managed = true` and
  capture the root credential (`<name>-talos` or `<name>-ca`, as `rootSecrets` does) into
  `provider_secrets`, so that Read, Update and the reverse pivot on destroy reach the cluster
  without the provider block. `management.providers` from clusterctl's `Provider` objects:
  name and version only; `fetch_config` cannot be recovered.
- **Part 4.**
  - `management.bootstrap` replaces the cluster on any change (`RequiresReplace` on the
    object), which contradicts provider-design §4.4 ("create-only, never diffed"). It should
    replace only while a create is unfinished.
  - Read should check drift on the attributes state has set (`subsetEqual`), as the object
    resources do.
  - Recognising a provider-rendered machine template whose live spec carries CRD defaults
    means projecting the spec onto the `terraform-provider-capi` managed fields before hashing.
  - An Update whose plan differs only in `timeouts`/`wait` could skip the workflow.

## 7. Tests

- `internal/capi`:
  - `ReadLiveCluster`/`Inputs` on fake topology (v1beta2, legacy) and direct clusters
    (generator-named template → `machine_spec`, foreign template → ref, unknown kind →
    error);
  - `CheckAdoption` matches and mismatches;
  - `KindCatalog.ProviderOf`.
- `capi`:
  - the protocol-server probe as a regression test: an imported topology or direct state
    with its canonical configuration plans no replacement and no change to the cluster
    attributes;
  - a legacy imported state (`class` and `infrastructure` both null) plans no replacement;
  - the private `import` key is set on import and cleared on a successful update.
