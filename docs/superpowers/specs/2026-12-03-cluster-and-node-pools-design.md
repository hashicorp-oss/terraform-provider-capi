# Cluster and node pools: one resource per cluster, shaped like a cloud provider

Status: design, 2026-12-03, branch `feat/talos-example-current-shape` (working tree on
`524b55c`). Supersedes the resource layout of `2026-11-09-cluster-root-design.md`. Kept from
it: `capi_cluster` is the root and depends on nothing, dependents take its `ref`, the
self-managed pivot with phases, resume and the private-state checkpoint, and import that
plans no change and rolls nothing.

## 1. Why

The goal is a provider that makes a bare-metal Cluster API cluster as simple to stand up and
run as `aws_eks_cluster` or `google_container_cluster`: one resource is one working cluster,
the cluster manages itself, and the user writes what they want rather than Cluster API's
objects.

### 1.1 Where the current design stands

- **Churn.** Six schema versions in two months, and the resource layout has flipped three
  times: split resources (v2–v4), a dozen EKS-shaped resources (v5, 2026-11-05), folded back
  into the cluster (v6, 2026-11-09).
- **Surface.** `capi_cluster` declares 144 attributes, 10 of them untyped dynamic values. The
  talos example needs about 2,400 lines of HCL, including a hand-written ClusterClass whose
  patches name JSON paths inside `TalosControlPlaneTemplate`, and 11 preconditions that
  encode rules a cloud API would enforce.
- **Where the code goes** (non-test lines, provider `capi/` 24.2k, engine `internal/` 17.8k):

  | Concern | Lines |
  | --- | --- |
  | Keeping Terraform's plan in step with what controllers do: observation carry-over, record-only updates, type churn, field takeover, ownership on import, drift projection, state upgraders | ~5,300 |
  | Bootstrap and pivot: live node, ISO, BMC, checkpoints | ~6,300 |
  | Five generic custom-resource resources: `capi_object`, `capi_cluster_resource_set`, `capi_helm_chart_proxy`, `capi_machine_health_check`, `capi_hardware` | ~7,400 |
  | Connection and `ref` plumbing | ~1,800 |

### 1.2 Why every split folded back

A cloud provider sits on a control API that exists before anything in the configuration.
For a self-hosted bare-metal cluster the control API (the Cluster API controllers) is the
thing being created. A resource that talks to it cannot exist before the cluster, and the
cluster cannot come up without some of those resources, so each split hit a cycle and
folded back.

The cycle only covers what the first control plane needs to become Ready and pivot. The
earlier splits followed Cluster API object kinds (Hardware, health checks, ClusterClass,
templates, providers); every kind had some instances needed on day 0, so the whole kind was
pulled back in. This design splits by time instead:

| Needed before the first control plane is Ready (day 0) | Can come after (day 2) |
| --- | --- |
| Provider versions | Worker pools, their machines and health checks |
| Control-plane machines and their BMC credentials | Addons beyond the CNI |
| Endpoint, pod and service ranges, the node network | Namespaces, workloads, RBAC |
| The control planes' OS configuration | |
| The CNI | |
| Where node addresses come from | |
| How a new cluster is bootstrapped | |

That is EKS's shape: subnets and a role at create, node groups and addons afterwards.

### 1.3 The design flaws this addresses

1. **Resources mirror Cluster API's object graph, not a product.** Inputs are raw specs in
   dynamic attributes: no plan-time validation, no documentation, type churn between lists
   and tuples, and a user who must know Cluster API, CAPT and CACPPT internals.
2. **Splits by object kind** instead of by lifecycle (§1.2).
3. **Terraform state mirrors controller state.** Every resource stores `status`,
   `conditions`, `manifest` and `last_operation`, which change without the configuration
   changing. Each fix built for that (§1.1) is correct; together they treat one design
   choice.
4. **Modes multiply.** Self-managed, external or managed by another cluster; kind, Kairos or
   CoreOS bootstrap; ClusterClass or direct objects; Hardware through `inventory`,
   `capi_hardware` or `capi_object`; create or import. Plan, Read and Delete branch on
   several at once.
5. **The product lives in the example.** VIP placement, address ranges, one DHCP responder
   during the pivot and a CNI for a pivot are HCL preconditions every user must rediscover.
6. **Credentials sprawl.** `ref.connection` copies the cluster's root CA key into every
   dependent's state.

## 2. The layout

```hcl
provider "capi" {}

resource "capi_cluster" "talos" {
  name               = "talos"
  namespace          = "tinkerbell"
  kubernetes_version = var.kubernetes_version

  # A stack is a supported combination of providers with a typed schema. The provider
  # renders the ClusterClass, its variables and patches, and the control plane's templates.
  stack = {
    tinkerbell_talos = {
      talos = {
        version        = var.talos_version
        image          = var.image_factory                                       # Image Factory schematic
        config_patches = concat(local.control_plane_patches, local.bgp_patches)  # control planes
      }
      tinkerbell = { address = var.tinkerbell_ip, actions = var.actions }
    }
  }

  network = {
    endpoint = { host = var.virtual_ip, port = 6443 }
    pods     = [var.pod_cidr]
    services = [var.service_cidr]
    nodes = {
      prefix      = 24
      gateway     = var.gateway_ip
      nameservers = var.nameservers
      routes      = [{ destination = "${var.virtual_ip}/32", gateway = var.gateway_ip }]
    }
  }

  # Node addresses: an external IPAM pool (its objects in manifests), or a range the
  # provider renders as an in-cluster IPAM pool.
  addresses = { pool = { api_group = "unifi.ipam.cluster.x-k8s.io", kind = "IPPool", name = "talos-nodes" } }

  cni = { cilium = { version = var.cilium.version, values = var.cilium.values } }

  control_plane = {
    machines     = local.control_plane_machines # name => { mac, ip, disk, arch, bmc }
    rollout      = { strategy = "RollingUpdate" } # the live class (proofs §1)
    health_check = { remediation = { enabled = false } }
  }

  # Create only: the disposable live node a new cluster pivots from. Ignored by import.
  bootstrap = { coreos = { machine = local.bootstrap_machine, upload = true } }

  # Environment objects the cluster needs before its machines, owned for its life.
  manifests = {
    management = [yamlencode(local.unifi_instance), yamlencode(local.ip_pool)]
    secrets    = [yamlencode(local.unifi_credentials)]
  }

  deletion_protection = true
}

resource "capi_node_pool" "workers" {
  for_each = local.pools

  cluster  = capi_cluster.talos.ref
  name     = each.key
  machines = each.value.machines # Hardware and a BMC Secret each; the pool selects them by role
                                 # and variant, with allow_discovered (proofs §1)
  talos    = { image = each.value.image, config_patches = each.value.patches }
  replicas = each.value.replicas # or autoscaling = { min, max }
  rollout  = { strategy = "RollingUpdate", max_surge = 0, max_unavailable = 1 }
}

# Everything that is not Cluster API goes to the helm and kubernetes providers. helm_release
# can sit in this configuration (proofs §5); kubernetes_manifest needs a second stage (§9).
ephemeral "capi_kubeconfig" "admin" {
  cluster = capi_cluster.talos.ref
}
```

| Resource | Status | Note |
| --- | --- | --- |
| `capi_cluster` | reshaped (schema v7) | typed stack, day-0 inputs, intent-only state |
| `capi_node_pool` | new | replaces `capi_machine_deployment`; owns its worker class, machines and health check |
| ephemeral `capi_kubeconfig`, `capi_cluster_secret` | kept | read through the scoped credential (§7) |
| data `capi_cluster` | kept, grows | conditions, machine phases, pool replica counts (§6) |
| data `capi_provider_components`, the actions | kept | |
| `capi_machine_deployment` | replaced | `moved` into `capi_node_pool` (§10) |
| `capi_object`, `capi_cluster_resource_set`, `capi_helm_chart_proxy`, `capi_machine_health_check`, `capi_hardware` | deprecated, then removed | §9 |

## 3. Goals, non-goals, anti-goals

### Goals

1. One `capi_cluster` stands up a self-managed cluster from nothing in one apply, and is
   that cluster for the rest of its life.
2. For a supported stack, a user writes no Cluster API object: no ClusterClass, patch,
   template or selector.
3. A plan after an apply that changed nothing is empty, whatever the controllers did since.
4. Worker pools are added, changed and removed without touching `capi_cluster`.
5. The live talos cluster imports into the new layout with no template renamed and no
   machine rolled.

### Non-goals

- Supporting every Cluster API provider through typed stacks. Two stacks are in scope:
  `tinkerbell_talos` (bare metal) and `docker_kubeadm` (CAPD, for tests). Others come later
  as stacks.
- Hosted control planes (Kamaji, k0smotron): a possible later managed tier.
- Kubernetes objects that are not Cluster API's: they belong to the kubernetes and helm
  providers.
- The recovery path (§8) is designed here only in outline.

### Anti-goals

These make the design a failure even if it works.

- A resource or provider-block setting that must exist before `capi_cluster`.
- A migration or upgrade that renames a template on an existing cluster and so rolls its
  machines.
- `capi_cluster` touching providers it was not given (talos runs Cluster API Operator
  providers).
- An expiring credential, or the cluster's root key, in any state but `capi_cluster`'s.
- An observation (a condition, a replica count, a rendered manifest) in a resource's state.

## 4. Principles

Every resource follows these. They replace the case-by-case fixes in §1.1.

1. **Intent-only state.** A resource's state is its configuration plus a few stable
   identifiers (§6). Read refreshes inputs, projected onto what the configuration sets, and
   never writes an observation into state. Observations go to the data source and to
   diagnostics.
2. **Typed inputs, generated objects, one escape hatch.** A stack's attributes are typed,
   validated and documented. The only dynamic attribute is `overrides`: RFC 7396 merge
   patches keyed by the role of a generated object (`control_plane_template`,
   `machine_template`, `config_template`, `cluster_template`), applied last.
3. **Split by lifecycle, own by field manager.** A resource exists only if it has its own
   create and delete moments. Where it writes into an object another resource also writes,
   it owns only its own keyed entries, under its own field manager (§5.3).
4. **Compose with functions, not resources.** Anything without a lifecycle of its own, such
   as a machine definition or a Talos patch set, is a provider function or data source whose
   value a resource consumes. The provider's function list is empty today.
5. **Opinions live in the provider.** Rules about the inputs are attribute validators and
   ValidateConfig checks, not preconditions in a module (§5.5).
6. **One scoped credential.** Only `capi_cluster` holds root material. `ref` carries the
   endpoint, the CA certificate and a revocable token (§7).
7. **Create-only is explicit.** Attributes that only matter at create (`bootstrap`) are
   documented as such; changing them later records the value and does nothing, as
   `tuningOnlyUpdate` does today.

## 5. `capi_cluster` (schema v7)

### 5.1 Attributes

| Attribute | Mutability | Notes |
| --- | --- | --- |
| `name`, `namespace` | replace | identity |
| `kubernetes_version` | in place | rolls the control plane, then every pool |
| `stack` | the variant replaces; its attributes in place | exactly one of `tinkerbell_talos`, `docker_kubeadm` |
| `network` | `endpoint`, `pods`, `services` replace; `nodes` in place | `nodes` renders each machine's network seed |
| `addresses` | in place | `pool` (a reference) or `range` (in-cluster IPAM, rendered) |
| `cni` | in place | rendered as the stack's CNI install; required (§5.5) |
| `control_plane` | `machines` and `health_check` in place; `replicas` derived from `machines` unless set | `machines` = name → `{mac, ip, disk, arch, variant, bmc}` |
| `providers` | in place | versions per role; absent on a created cluster = the stack's pinned versions; absent on an imported one = never touched |
| `management` | replace | absent = self-hosted; `{ cluster = <ref> }` = managed by another cluster |
| `bootstrap` | create only | `coreos` only (Kairos and kind-on-bare-metal removed); `docker_kubeadm` uses kind |
| `manifests.management`, `manifests.secrets` | in place | unchanged from v6: environment objects, owned for life |
| `overrides` | in place | §4 item 2 |
| `deletion_protection`, `timeouts` | in place | unchanged from v6 |
| `id`, `endpoint`, `ca_certificate`, `phase`, `ref` | computed | §6; `phase` drives resume |
| `provider_secrets` | computed, sensitive | root material, this resource only |

`bmc` is `{host, port, protocol, insecure_tls, boot_mode, username, password_wo,
credentials_version}`: the password is write-only and re-sent when `credentials_version`
changes, which is Terraform 1.11's pattern for secrets. Proof S3 passed: the framework
accepts a write-only attribute inside a map nested attribute as long as that attribute is
not Computed, so `machines` is Required or Optional, never Optional+Computed (proofs §3).

### 5.2 What `tinkerbell_talos` renders

- The ClusterClass with the five variables the live class defines (`talosVersion`,
  `imageFactory`, `strategicPatches`, `workerStrategicPatches`, `ipPool`), their schemas,
  and one patch per variable. Worker selectors use `machineDeploymentClass.names = ["*"]`,
  so the class's patches never name a pool (§5.3).
- One placeholder worker class on the stack's worker templates, which no topology entry
  uses. It keeps the `"*"` selectors valid with no pool (§5.3, proofs §2). Amended
  2026-12-14: the class carries it only while it has no other worker class (§5.3).
- The `TinkerbellClusterTemplate`, the `TalosControlPlaneTemplate` (the example's
  `control_plane_spec`: rollout, CACPPT remediation defaults) and the control plane's
  `TinkerbellMachineTemplate` (install Task by reference, netboot, hardware affinity on the
  control-plane role, `addressFromPool`).
- The install Task (`templates/task-talos-install.yaml` today), the control planes' Hardware
  and BMC Secrets with their network seed, and the topology `Cluster`.
- The CNI: for Cilium, a `HelmChartProxy` with the Talos-required values the example keeps
  in `cilium.tf` (kube-proxy replacement on 7445, cgroup, capabilities), merged under the
  user's `values`. The stack adds CAAPH to the providers.
- The control plane's health check and machine deletion bounds, typed
  (`health_check = { node_startup_timeout, unhealthy_timeout, remediation = { enabled,
  max_in_flight } }`, `deletion = { drain_timeout, volume_detach_timeout }`), with defaults
  equal to the example's values.

Kinds are still discovered (`KindCatalog`); the stack names roles, not versions. The
generator, hash naming, template rotation and cleanup of replaced templates are reused
unchanged.

### 5.3 What is shared with node pools

Checked against the live CRDs on talos (Cluster API v1.14.4) and the v1.14.0 source:

| Field | List type | Who owns it |
| --- | --- | --- |
| ClusterClass `spec.workers.machineDeployments` | map keyed by `class` | each pool its own entry; the placeholder `capi_cluster` or the last pool's delete, only while no other entry exists |
| ClusterClass `spec.variables`, `spec.patches` | atomic | `capi_cluster` only |
| Cluster `spec.topology.workers.machineDeployments` | map keyed by `name` | each pool its own entry |
| Cluster `spec.topology.variables` | map keyed by `name` | `capi_cluster` |

- Because `patches` is atomic, a pool cannot add a patch. Patch selectors match worker
  classes by name, and v1.14's `matchesSelector`
  (`core/reconcilers/topology/cluster/patches/inline/json_patch_generator.go`) accepts `"*"`,
  `prefix*` and `*suffix`. The stack's worker patches select `"*"`, and a pool's values reach
  its templates through its topology entry's variable overrides, as the example's
  `imageFactory` and `workerStrategicPatches` overrides do today.
- The same webhook (`validateSelectors`) refuses a selector name, `"*"` included, that
  matches no worker class. A class with no worker class therefore cannot carry the worker
  patches, and the last pool could not remove its entry while they remain. `capi_cluster`
  renders one placeholder worker class that no topology entry uses, and `capi_node_pool`
  refuses its name (proofs §2). Amended 2026-12-14: the placeholder is on the class only
  while it has no other worker class. `capi_cluster` leaves it out (entry and templates)
  when the live class holds another worker class, so an imported class with worker classes
  of its own, as on talos, never gets one; a pool's apply removes it (a JSON patch that
  tests the entry's index, whichever manager applied it) with the templates nothing else
  uses; the last pool's delete swaps its own entry for the placeholder in one apply.
- The ClusterClass webhook (`validateRemovedMachineDeploymentClassesAreNotUsed`) refuses to
  remove a worker class a Cluster still uses. A pool deletes its topology entry, waits for
  the MachineDeployment to go, then removes its class entry and its templates. It creates in
  the reverse order.

### 5.4 Lifecycle

- **Create**: as v6. A self-hosted cluster pivots from a CoreOS live node; a cluster with
  `management.cluster` is created on that cluster. Phases, `on_failure`, the checkpoint and
  resume are unchanged.
- **Update**: renders and applies the cluster-owned objects. It never writes a pool's entries.
- **Delete**: as v6, including the reverse pivot.
- **Import**: `namespace/name@<context>`. A cluster that holds its own Cluster object imports
  as self-hosted (no `management`, no `bootstrap`); there is no "imported as external" case.
  The import captures the root credential directly, as Read does today in
  `refreshRootCredential`. It reads the live class into the stack's typed attributes and
  fails, naming the template and keys, if a re-render differs. That check exists today in
  `adopt_class.go`.

### 5.5 Validation that moves out of the example

| Precondition today | Becomes |
| --- | --- |
| Pinned addresses inside the node range | ValidateConfig, with `addresses.range` |
| VIP outside the node range | ValidateConfig, with `addresses.range` |
| A CNI for a pivot | `cni` required |
| Bootstrap machine has BMC credentials unless `manual` | ValidateConfig on `bootstrap.coreos` |
| Exactly one ISO delivery (`upload` or `serve`) | already `validateCoreOSDelivery` |
| Bootstrap address differs from the Tinkerbell address | ValidateConfig |
| Bootstrap machine is not the first control plane | ValidateConfig |

The BGP rules (router-id ordering, the VIP outside the load-balancer ranges) stay in the
example: BGP is the example's Talos configuration, not a stack input.

## 6. State and observations

| Resource | Stored | No longer stored |
| --- | --- | --- |
| `capi_cluster` | configuration; `id`, `endpoint`, `ca_certificate`, `phase` (`ready` once done; a non-terminal phase plans the resume), `ref`, `provider_secrets` | `status.conditions`, `status.description`, `status.bootstrap_cluster` (private state), `last_operation` |
| `capi_node_pool` | configuration; `id`, `object_name` (the MachineDeployment's name, stable once created) | `status`, replica counts, `manifest`, `last_operation` |

- Data source `capi_cluster` returns the conditions, the description, each machine's phase
  and each pool's replica counts.
- A failed operation reports what it saw (failing conditions, machine phases, the timeout
  that applied) in its error, as the waits already do. `last_operation` goes.
- What this removes: `useStateForUnknownUnlessChanged` and `keepPlannedObservations` (no
  observation left to carry), the per-resource `objectObservations` lists, and the
  status-shaped plan noise. `keepPriorContent` stays only for `overrides`.

## 7. Credentials and `ref`

`ref = { name, namespace, endpoint, ca_certificate, token }`, `token` sensitive.

- **`endpoint`** is the API of the cluster that holds this cluster's objects: itself when
  self-hosted, the managing cluster otherwise.
- **`token`** is a long-lived ServiceAccount token Secret (`kubernetes.io/service-account-token`)
  that `capi_cluster` creates on that cluster after the pivot. It is bound to a Role in the
  cluster's namespace over the kinds the stack renders, plus Secrets and IP address claims.
  Outside that namespace the token can only read CustomResourceDefinitions, through a
  ClusterRole, because the kind catalog discovers kinds from them. The ServiceAccount does
  not list the Secret, so `LegacyServiceAccountTokenCleanUp` never touches it. Proofs §4
  lists the rules and which of them CAPD exercised; the Tinkerbell, IPAM and health-check
  rules are proven only by the build's talos tests.
- **Revoking** means deleting the Secret. Rotation is a planned change of `ref`, which
  dependents record without contacting anything (`timeouts_only.go`).
- **Root material** (`<name>-talos` bundle or `<name>-ca`) stays in `capi_cluster`'s
  `provider_secrets` only.
- **Ephemeral `capi_kubeconfig`** reads the `<name>-kubeconfig` Secret Cluster API writes,
  through the token, as `clusterctl get kubeconfig` does. The path that derives a
  certificate from root secrets in `ref` is removed.

## 8. Self-hosting and recovery

One resource is one cluster because the cluster runs its own controllers after the pivot.
The cost: when its control plane is broken, the controllers that would repair it run on it.
Before 1.0 the provider needs a recovery path:

- etcd snapshots to a destination outside the cluster (Talos provides them);
- a re-seed that reuses the bootstrap machinery to stand up a temporary management plane,
  restore, and adopt the machines.

Considered and set aside:

- **A management plane only during each apply.** Health checks, the autoscaler and rolling
  upgrades need controllers between applies.
- **Adopting a seed node instead of pivoting.** Rejected on 2026-11-04 because CABPT rewrites
  the adopted node at the first control-plane change. Still holds.
- **A shared management cluster.** Kept as `management = { cluster = <ref> }` for fleets; not
  the default.

## 9. What leaves the provider

| Removed | Replacement |
| --- | --- |
| `capi_machine_deployment` | `capi_node_pool` (`moved`, §10) |
| `capi_machine_health_check` | `health_check` on `control_plane` and on each pool, rendered into the ClusterClass |
| `capi_hardware` | `machines` on `control_plane` and on each pool |
| `capi_object` | `manifests` for day-0 objects; `kubernetes_manifest` for the rest |
| `capi_cluster_resource_set`, `capi_helm_chart_proxy` | `cni` for the CNI; `helm_release` and `kubernetes_manifest` through `capi_kubeconfig` for other addons |
| Kairos bootstrap, kind on bare metal | CoreOS bootstrap |
| Direct mode (no ClusterClass) | every stack renders a ClusterClass |

**Why not a cluster-only provider** (only `capi_cluster` plus the kubernetes provider):

- `kubernetes_manifest` needs the API server and the CRDs at plan time. With the cluster
  created in the same run its provider configuration is unknown, and the kubernetes
  provider's documentation says not to create the cluster in the same configuration.
  Day-0 objects have to stay in `capi_cluster` either way, and other Kubernetes objects need
  a second stage. This design accepts that for non-Cluster-API objects, as EKS users do.
  `helm_release` does not need it: configured from `capi_kubeconfig`, it plans against an
  unknown cluster and installs in the same apply on Terraform 1.11 and 1.15 (proofs §5).
- A pool is one entry in the Cluster's topology list plus one entry in the ClusterClass.
  `kubernetes_manifest` owns whole objects and deletes the object when it is destroyed. A
  cluster-only provider would therefore need pools and machines inline in `capi_cluster`:
  - every pool or machine change is a diff on the cluster;
  - modules cannot own pools;
  - one pool's mistake shares a plan with the control plane.

**Why `capi_object` goes even though it can plan before the cluster exists:** that is its
only advantage over `kubernetes_manifest`, and day-0 objects already have `manifests`. Kept
as a generic resource, it reintroduces the import and takeover cases §1.1 counts. (Open
question 3.)

## 10. Migration

- **Deprecation release.** It ships `capi_node_pool` and `capi_cluster` v7 alongside the
  deprecated types, so `removed` blocks can still decode their state. The next release
  deletes the types.
- **`capi_machine_deployment` → `capi_node_pool`.** A `moved` block works through
  `ResourceWithMoveState` (framework v1.19, Terraform 1.8+). The pool's field manager
  `terraform-provider-capi/node-pool/<name>` takes over the topology entry from
  `.../machine-deployment/<name>`, and its worker class entry from `capi_cluster`'s manager.
- **Ownership order.** Server-side apply deletes a field when no manager owns it any more.
  So the new owner applies first, co-owning the entry, and the old owner stops sending it
  after. This covers the worker class entries (pool, then cluster), the Hardware (pool or
  cluster, then the `capi_object` state is dropped) and the BMC Secrets (`machines`, then
  `manifests.secrets` without them). Takeover never strips this provider's own managers, so
  the step that drops a superseded `terraform-provider-capi[/...]` entry is explicit.
- **`capi_cluster` v6 → v7.** No mechanical upgrader: a generic `class` cannot be mapped onto
  a typed stack. The v7 upgrader refuses v6 state and names the path, as v6 does for a v5
  class reference: `terraform state rm`, then the import block. When the typed configuration
  renders the live class (§11 S1), import plans one change: it adds the placeholder worker
  class and its two templates (§5.2). Amended 2026-12-14: not when the live class has
  worker classes of its own (§5.3); the import then adds no worker class. That rolls no running pool on CAPD (proofs §2, step f2).
- **The live talos cluster.**
  - Every write against it is planned and shown first and needs the owner's approval.
  - Switching the worker patch selectors from three names to `"*"` changes the ClusterClass
    but no rendered template, so nothing should roll. §11 S1 proves that on CAPD before
    talos.
  - talos's providers stay with Cluster API Operator (`providers` absent).
- **Out of scope:** `~/src/tfc/cluster` moves on its own branch afterwards.

## 11. Proofs before the build

Each spike either passes or changes this design before any user-visible change.

| | Question | Pass | Result (proofs report) |
| --- | --- | --- | --- |
| S1 | Can `tinkerbell_talos` render the live talos class? | From a typed configuration, the renderer produces the live ClusterClass's variables and patches (selectors aside) and every template the import compares, byte for byte. On CAPD, changing worker selectors from names to `"*"` rolls no MachineDeployment. | Pass (§1). Pools keep variant-based affinity. |
| S2 | Can pools share one ClusterClass? | On the acceptance kind + CAPD cluster, two field managers each add and remove a worker class while the class is in use. Ordering per §5.3 passes the webhook, and an apply by `capi_cluster` leaves both entries in place. | Pass (§2), with a finding: the `"*"` patches need a worker class, hence the placeholder (§5.2, §5.3). |
| S3 | Write-only credentials in a map nested attribute | `password_wo` inside `machines` passes provider start (`.test`: `go install` + `terraform validate`) and reaches Create and Update through `req.Config`. Otherwise `bmc.password` stays sensitive in state. | Pass (§3). `machines` is never Computed. |
| S4 | Is the scoped token enough? | Every pool operation succeeds with the Role of §7. The token Secret survives `LegacyServiceAccountTokenCleanUp` (it is created by hand, not generated). | Pass (§4) with a CRD-read ClusterRole beside the Role (§7). |
| S5 | What can a single configuration plan? | `capi_cluster` + ephemeral `capi_kubeconfig` + `helm_release` in one configuration: record what the first apply plans on Terraform 1.11, and document the second stage. | Pass (§5): one apply on 1.11 and 1.15; the second stage is for `kubernetes_manifest` (§9). |

## 12. Build order

1. S1–S5 (done: `2026-12-03-cluster-and-node-pools-proofs.md`). First fix the two provider
   bugs they found (proofs §6): delete a Cluster with background propagation, and never
   render an empty `kubeadmConfigSpec`.
2. Engine: the stack renderer for `tinkerbell_talos` and `docker_kubeadm`, producing the
   existing `Generated` objects; typed health check, deletion and rollout.
3. `capi_node_pool`: worker class and topology entry under its manager, machines, health
   check, delete ordering, `MoveState` from `capi_machine_deployment`.
4. `capi_cluster` v7: typed schema, intent-only state, validation from §5.5, import as
   self-hosted, the v6 refusal.
5. `ref` with the scoped token; `capi_kubeconfig` and `capi_cluster_secret` through it.
6. Deprecation release: the five generic resources, `capi_machine_deployment`, Kairos,
   direct mode.
7. The talos example rewritten. `class.tf`, `hardware.tf`, `cilium.tf`'s Talos values and the
   install Task move into the provider; `bgp.tf` and the Talos machine configuration stay as
   patches.
8. The live talos migration, with approvals (§10).
9. Removal release; `.claude/CLAUDE.md` and the docs rewritten for v7.

## 13. Open questions for the owner

1. **Talos defaults.** Should the stack carry the example's machine-configuration opinions
   (local-path user volume, workload isolation, filesystem trim, Talos API access
   namespaces) as defaults, or leave them as user patches?
2. **`last_operation`.** Approved in the 2026-11-10 audit; this design removes it from state
   (§6). Agree?
3. **`capi_object`.** Keep it as an advanced escape hatch, or remove it as §9 proposes?
4. **The CNI through CAAPH.** CAAPH is how the CNI follows the pivot today, but it adds a
   provider and a controller. Alternatively the provider installs the CNI with Helm on the
   final cluster after the move.
5. **Fleet mode in v7.** Keep `management = { cluster = <ref> }`, or defer it to a later
   release?
6. **Recovery.** Where should etcd snapshots go, and is the re-seed required for the first
   release or only for 1.0?
7. **`docker_kubeadm`.** For CAPD tests only, or also a bare-metal kubeadm stack later?
