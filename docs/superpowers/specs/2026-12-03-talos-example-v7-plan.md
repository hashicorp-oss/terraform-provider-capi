# The talos example on v7: what it assumes, and the plan it should produce

Date: 2026-12-03. Branch `feat/talos-example-v7` (from `feat/cluster-node-pools`
at `2708a42`). Design: `2026-12-03-cluster-and-node-pools-design.md` (here "the
design"), proofs: `2026-12-03-cluster-and-node-pools-proofs.md`.

`examples/talos-tinkerbell-cluster` is rewritten for `capi_cluster` v7 and
`capi_node_pool` (design §12, step 7), ahead of the build. v7 does not exist
yet, so this records three things: the v7 surface the example assumes, where
that surface differs from the design or the design is silent (with a ruling
for each), and the plan the example should produce against the live talos
cluster, derived and checked as far as possible without v7.

## 1. What was checked, and how

| Check | How | Result |
| --- | --- | --- |
| The configuration is valid v7 | `terraform validate` against a schema-only stub of the surface below (`docs/superpowers/proofs/talos-example-v7/`, removed once the build existed; §3.1 has the run against it) | pass |
| The module tests | `terraform test`, mocked `capi` (stub schema) and `helm` | 26/26 pass |
| The tests can fail | `an_intel_amt_bmc_speaks_amt` and `rejects_a_worker_no_pool_claims` run against a broken protocol mapping and an always-true precondition | both failed; files restored |
| Plans without imports | `terraform plan -refresh=false` with talos's tfvars, `import_existing = false`; again with `pivot.tfvars` | 4 to add (`capi_cluster.this`, pools `amd64`, `amd64_amd`, `amd64_intel`) in both; every precondition passes |
| The credentials module takes the v7 `ref` | a root calling `modules/cluster-credentials` with `capi_cluster.this.ref`, configuring `kubernetes` from its outputs | valid |
| What the example passes equals the live objects | planned values (stub plan JSON) against read-only `kubectl get` of talos, 2026-12-03 | §4 |
| The live class has not moved since the fixture | live ClusterClass, its 9 templates and the Cluster against `internal/capi/testdata/live/talos/` (2026-12-03 capture) | equal (values redacted in the fixture) |
| Field managers on talos | `kubectl get --show-managed-fields`, manager names and field paths only | §5 |

The stub cannot import, so the import plan itself (§3) is derived, not run.

## 2. The v7 surface the example assumes

Everything below is what `cluster.tf`, `locals.tf` and `bootstrap.tf` set; the
stub has exactly this.

- `capi_cluster`:
  - `name`, `namespace`, `kubernetes_version`;
  - `stack.tinkerbell_talos`:
    - `talos { version, image { extensions, extra_kernel_args, overlay { name, image }, bootloader }, config_patches }`;
    - `tinkerbell { address, actions { repository, tag } }`;
  - `network { endpoint { host, port }, pods, services, nodes { prefix, gateway, nameservers, routes [{ destination, gateway }] } }`;
  - `addresses.pool { api_group, kind, name }`;
  - `cni.cilium { version, repository, values }`, where `values` is a YAML string;
  - `control_plane { machines, replicas, rollout { strategy }, health_check { node_startup_timeout, unhealthy_timeout, remediation { enabled, max_unhealthy, max_in_flight } }, deletion { drain_timeout, volume_detach_timeout } }`;
  - `providers`;
  - `management.cluster`;
  - `bootstrap`:
    - `on_failure`;
    - `coreos { machine (a machine plus name), address, iso { url, sha256, output }, upload, serve { listen, url }, boot { method, device, timeout, attempts }, ignition, workloads [{ namespace, selector }] }`;
  - `manifests { management, secrets }`, `overrides`, `deletion_protection`, `timeouts`;
  - computed: `id`, `endpoint`, `ca_certificate`, `phase`, `ref { name, namespace, endpoint, ca_certificate, token }` and `provider_secrets`.
- A machine is `{ mac, ip, ipxe_binary, disk, arch, variant, bmc }`.
  - `bmc` is `{ host, port, protocol, insecure_tls, boot_mode, username, password_wo, credentials_version }`.
  - `protocol` is `redfish` or `intel_amt`.
  - `password_wo` is write-only.
- `capi_node_pool`:
  - `cluster`, `name`, `class`, `variant`, `allow_discovered`, `machines`;
  - `talos { image, config_patches }`;
  - `replicas` or `autoscaling { min, max }`;
  - `rollout { strategy, max_surge, max_unavailable }`, `health_check`, `deletion`, `overrides`, `timeouts`;
  - computed `id`, `object_name`.
- Ephemeral `capi_kubeconfig`: `cluster` returns `host`, `cluster_ca_certificate`, `client_certificate`, `client_key`, `token` and `kubeconfig`. Ephemeral `capi_cluster_secret`: `cluster` and `purpose` return `name`, `type` and `data`.

## 3. The expected first plan against talos

With v7 built, `KUBE_CONFIG_PATH=~/.kube/config terraform plan` in the example
(root module, talos's tfvars, `import_existing = true`) should show:

```text
capi_cluster.this: Preparing import... [id=tinkerbell/talos@admin@talos]
capi_node_pool.worker["amd64"]: Preparing import... [id=tinkerbell/talos/amd64@admin@talos]
capi_node_pool.worker["amd64_amd"]: Preparing import... [id=tinkerbell/talos/amd64-amd@admin@talos]
capi_node_pool.worker["amd64_intel"]: Preparing import... [id=tinkerbell/talos/amd64-intel@admin@talos]

Plan: 4 to import, 0 to add, 4 to change, 0 to destroy.
```

**`capi_cluster.this`, updated in place.** The import reads the inputs the
live objects carry:

- `stack`;
- `kubernetes_version`;
- `network` without `nodes`;
- `addresses`;
- `control_plane`, including each machine without its password.

The plan shows only what the import cannot read:

- `ref` is known after apply, because the token is created by the first apply (§6, B4).
- `manifests` and `timeouts` are configuration-only, as in v6.
- `deletion_protection` goes from null to true.
- `network.nodes`: the seed is create-only and is not read back (B2), so this change writes nothing to existing Hardware.
- Each control-plane machine's `bmc.credentials_version` goes from null to 1. Its `password_wo` is in no plan.

It also warns about what intent-only state cannot show (B3).

**Each pool, updated in place**, for the same reasons:

- `cluster` takes the new `ref`;
- `timeouts`;
- each machine's `bmc.credentials_version`.

Every other value matches what the import reads (§4).

**What the first apply writes**, in dependency order:

1. `capi_cluster.this`:
   - The ClusterClass:
     - the placeholder worker class and its two templates (design §5.2);
     - the worker patch selectors go from three names to `"*"`;
     - the three live worker class entries are kept (B1).
   - The templates are re-applied under their recorded names, so nothing rotates.
   - The install Task, with the values it has live (B5).
   - The control planes' Hardware and BMC Secrets.
   - The Cluster's topology fields.
   - The UniFi Secret, the IPAM instance and the pool.
   - The token's ServiceAccount, Secret, Role and RoleBinding, and the CRD-read ClusterRole (design §7).
2. Each pool:
   - It co-owns its worker class entry, then drops `terraform-provider-capi` from it.
   - Its templates, under their recorded names.
   - Its topology entry, taken over from `terraform`.
   - Its machines' Hardware and BMC Secrets.
   - `talos-b8-ae-ed-7e-3f-6e`'s BMC host is corrected to `10.0.147.7` (B6).

No template is renamed and no machine rolls. The selector change and the
placeholder rolled nothing on CAPD (proofs §1, §2 f2). On talos the claim rests
on the renderer matching the live templates byte for byte (S1), which
the build's talos test repeats before this apply runs.

### 3.1 The plan, run against the build (2026-12-13)

Run read-only (`terraform plan`, no `-out` kept) from a copy of the example
against the v7 build on `feat/cluster-node-pools-build`, with talos's tfvars
and `KUBE_CONFIG_PATH=~/.kube/config`. `terraform validate` passed and
`terraform test` reported 26 passed against the same build, with no stub.

`Plan: 4 to import, 0 to add, 4 to change, 0 to destroy.`, as above. The
build needed two fixes to get there; both are on the build branch:

- The pool imports failed the plan: a pool imported before the token exists
  could not be read, and the token is created by this plan's apply. A pool
  now keeps its imported state with the warning `No connection recorded`
  (three of them, one per pool), as the other dependents already did.
- The B3 warning left out the token objects. It now lists the ServiceAccount,
  Role and RoleBinding `tinkerbell/talos-capi`, the ClusterRole and binding
  `capi-crd-read-tinkerbell-talos`, and the Secret `tinkerbell/talos-capi-token`.
  The rest of the warning is as §3 says: the placeholder's two templates and
  worker class, the four selectors going to `"*"`, takeovers from `terraform`,
  `terraform-hardware` and `terraform-operating-system` on the control planes'
  Hardware and BMC Secrets and on the Cluster, the three BMC passwords
  re-sent, and the install Task's `kubectl-patch` field written with force.
  No template is created under a new name, so nothing rotates.

What the plan shows beyond §3, none of which changes a live object:

- **`capi_cluster.this`**:
  - `control_plane.rollout.strategy` (null → `RollingUpdate`),
    `control_plane.health_check.remediation.enabled` (null → `false`) and
    `stack.tinkerbell_talos.tinkerbell.address` (null → `10.1.1.111`): the
    import does not read these back. They render what talos runs (the class's
    control-plane health check already triggers at no unhealthy machine, and
    the B3 warning lists no template or class change for them).
  - `stack.tinkerbell_talos.talos.config_patches`: shown as changed only
    because the configuration's value is sensitive; all 25 patches are equal.
  - The rollout change makes the plan warn `Control-plane machines may be
    replaced` (it compares inputs, not rendered objects). No machine rolls:
    the templates keep their names.
- **Each pool**: as §3, plus `talos-b8-ae-ed-7e-3f-6e`'s `bmc.host` corrected
  (B6) and, on `talos-b8-ae-ed-76-79-61`, `ip` removed. The import reads the
  address CAPT claimed; the configuration pins none. `ip` seeds only a new
  Hardware, so the existing one is not touched.

### 3.2 Talos on Tinkerbell v0.29.0 (2026-12-14)

Talos was upgraded to Tinkerbell v0.29.0 and CAPT v0.12.0 after §3.1 ran.
Tinkerbell's startup migration rewrote every Hardware, Workflow and the
install Task to upstream's v1alpha2 and pruned the fork's earlier paths, which
the build rendered. The stack now renders the new shape (branch
`feat/tinkerbell-v0.29`), checked read-only against talos: each of the 8
Hardware reads back and re-renders to the values stored, and the install Task
renders byte for byte as stored (`internal/capi/testdata/live/talos/install-task.yaml`).
The example pins `talosmeta` cc07c6e, Tinkerbell v0.29.0 and CAPT v0.12.0.
§3.1's plan has not been run again since.

A plan saved on 2026-12-14 (4 to import, 4 to change) still listed the
placeholder worker class, its two templates and the selectors going to `"*"`.
Branch `feat/placeholder-without-pools` keeps the placeholder off a class that
has worker classes of its own (design §5.3, amended), so on talos the first
apply adds no worker class and no template; the selectors still go to `"*"`.

## 4. What the example passes, against live talos

The same, value for value:

- `kubernetes_version`, the endpoint, the pod and service ranges.
- The class variables:
  - `talosVersion`, `imageFactory` and `ipPool`;
  - `strategicPatches`: every control-plane document, string for string;
  - `workerStrategicPatches = []`.
- Control-plane `replicas`.
- The three control planes against their Hardware (MAC, address, disk, arch, variant, BMC host, port, boot mode, protocol, username), and the set of control-plane Hardware.
- The nameservers and gateway.
- The UniFi `Instance` and `IPPool` specs.
- Per pool:
  - the class name, autoscaling annotations and rollout;
  - the `imageFactory` and `workerStrategicPatches` overrides;
  - `allow_discovered` (only `amd64`);
  - each machine against its Hardware, and the set of machines.

Different:

- **The network seed.** The live control planes route to the old VIP
  `10.1.1.100/32`; the example plans `10.1.40.100/32`. Harmless only because
  the seed is create-only (B2).

- **`talos-b8-ae-ed-7e-3f-6e`'s BMC host**: `10.0.147.7` in the tfvars, `10.0.197.82` on the
  live Hardware, which is also `talos-b8-ae-ed-76-79-61`'s host. The tfvars are right (B6).

- **The install Task's reboot action** (now `internal/capi/templates/tinkerbell-talos-install.yaml`).
  Both ran the action as `ghcr.io/jacobweinstock/waitdaemon:0.4.3`; they differed in what it runs:
  - live: `env.IMAGE` the waitdaemon image itself, `retries: 3`, `timeoutSeconds: 300`, written by `kubectl-patch` (an Update manager);
  - the template: `env.IMAGE: alpine:3.22`, no retries, 90.
  - Resolved 2026-12-13: the owner adopted the live values into the template, and its reboot action now equals the live one.
    Equal values share ownership with `kubectl-patch` instead of conflicting (B5).

## 5. Field managers on talos (read 2026-12-03)

| Object | Managers that set what v7 renders |
| --- | --- |
| ClusterClass `talos`, its non-topology templates | `terraform-provider-capi` (v6), alone |
| Cluster `talos` | `terraform-provider-capi`: network, endpoint, `classRef`, replicas, the five variables, version. `terraform`: `spec.topology.workers.machineDeployments`, `spec.paused` |
| Task `talos-install` | `terraform-provider-capi` (Apply), `kubectl-patch` (Update) |
| `Instance/unifi`, `IPPool/talos-nodes` | `terraform-provider-capi` |
| Hardware (8) | `terraform-provider-capi` at `v1alpha2`: labels, annotations, `agentID`, `auto`, `bmc`, `instance.lookupID`, `storageDevices`. Also `terraform` at `v1alpha1` (`disks`, `metadata.instance`), `terraform-hardware` (`arch`), `terraform-operating-system` (the old annotations), CAPT (`userData`) |
| BMC Secrets `talos-*-auth` (8), `unifi-credentials` | `terraform` (cluster-bootstrap), alone |
| `talos-kubeconfig`, `talos-talos`, `talos-talosconfig`, `talos-ca` | cluster-bootstrap core's helm release; `capi_kubeconfig` and `modules/cluster-credentials` read them |

Takeover strips only Apply managers at the same API version. So `terraform`'s
`v1alpha1` Hardware fields and `kubectl-patch`'s Task fields stay where they are.

## 6. Build requirements found here

- **B1. The first apply after an import must not drop the live worker class entries.**
  - The three entries are owned only by `terraform-provider-capi`, the manager v7's `capi_cluster` also applies under. The pools depend on its `ref`, so it applies first in the same run.
  - An apply without the entries removes them, and the webhook (`validateRemovedMachineDeploymentClassesAreNotUsed`) refuses that, so the apply fails.
  - Design §10's ownership order says the new owner applies first, which a single run cannot do here.
  - Ruling: `capi_cluster` keeps re-sending every worker class entry that its own manager owns and no pool manager co-owns. Each pool strips `terraform-provider-capi` from its entry after its apply.
  - Cost if wrong: the first apply fails before any pool runs, and nothing is lost.
- **B2. The network seed is create-only per Hardware**, as v6's write-only `seed` was. The stack writes interfaces only when it creates a Hardware, and import does not read `network.nodes` back.
- **B3. Plan warnings for object changes intent-only state cannot show.** Without them, the plan in §3 hides real writes behind `ref`, `manifests` and `timeouts`. The warnings must cover:
  - the placeholder;
  - the `"*"` selectors;
  - the token objects;
  - takeovers, naming the managers;
  - BMC Secrets whose password will be re-sent.
- **B4. A pool whose `ref` changes only in its token is record-only.**
  - `capi_cluster` plans `ref` with `name`, `namespace`, `endpoint` and `ca_certificate` known and only `token` unknown.
  - The pool's ModifyPlan treats a known name and namespace equal to state as the same cluster, not a cluster being created.
  - This matters even though talos's pools also update for `timeouts` and `credentials_version`.
- **B5. The import must not fail on the install Task**, and the apply must be able to write it.
  - The Task is not a template: machine templates name it by `taskRef`, so it rolls nothing. Design §5.4's re-render check covers templates only.
  - Writing it conflicts with `kubectl-patch`'s Update-owned fields. Takeover's forced retry covers conflicts with Apply managers only.
  - Ruling: Task conflicts are applied with force, and the plan warns, naming the fields.
  - On talos this no longer applies: the template now carries the live values (§8, item 1), so the apply writes what `kubectl-patch` set and nothing conflicts.
- **B6.** The tfvars and the live Hardware disagreed about one BMC host. Resolved 2026-12-13: the tfvars' `10.0.147.7` is the board's own NanoKVM; the live `10.0.197.82` is `talos-b8-ae-ed-76-79-61`'s, copied by mistake. The first apply corrects the live Hardware (the field is `terraform-provider-capi`'s, so nothing conflicts).

## 7. Rulings: where the example departs from, or fills in, the design

Each ruling gives what it costs if wrong.

1. **`cni` is Optional and required only with `bootstrap`.**
   - Why: talos's Cilium belongs to cluster-bootstrap's core release, so an imported talos sets none. Design §5.5's "required" would force a second Cilium owner.
   - Cost if wrong: a ValidateConfig rule instead of a schema flag.
2. **A machine adds `ipxe_binary`, and `bmc.protocol` is `redfish` or `intel_amt`.**
   - Why: talos's boards need both today. The AMT board's Hardware carries v6's AMT provider options.
   - Cost if wrong: two attributes to drop.
3. **A pool's `class` differs from its `name`.**
   - Why: talos's worker classes are `amd64_amd` while its topology entries are `amd64-amd`. Renaming a class replaces its MachineDeployment.
   - The import ID is `namespace/cluster/<entry>@<context>`, matching v6's node groups.
4. **`providers` keeps v6's typed provider maps.**
   - Why: "versions per role" (design §5.1) cannot carry fetch URLs, config variables or patches, which pivot mode sets.
   - The stub declares it dynamic only for brevity. Principle 2 allows no dynamic attribute but `overrides`.
5. **The seed control plane.**
   - `control_plane.machines` is a map, so there is no "first control plane" (design §5.5). The seed is the first machine by sorted name, and ValidateConfig refuses a bootstrap machine that is the seed.
   - During a pivot the stack applies only the seed's Hardware on the bootstrap node, the other control planes' after the move, and the pools' after the create, as v6 did. That keeps one DHCP responder for each MAC.
   - Cost if wrong: another control plane enrolls against the node's Tinkerbell.
6. **No `wait` attribute.** The stack waits for its own conditions; design §5.1 lists none, and v6's `wait` goes.
7. **The node-range checks stay in the example.**
   - Why: with `addresses.pool` (UniFi IPAM) the provider cannot read the range. Design §5.5's move applies to `addresses.range` only.
   - The BGP checks stay too, as the design says.
8. **`cni.cilium.values` is a YAML string**, under principle 2.
9. **Cilium's BGP objects go through a `helm_release` of a local chart** (`charts/manifests`), not `capi_cluster_resource_set`.
   - Why: design §9 deprecates the CRS. `kubernetes_manifest` cannot plan before Cilium has registered the CRDs, and a release can (proofs §5).
   - helm is configured by the caller: a mock provider cannot carry an ephemeral resource, even at count 0 ("No ephemeral resource types in mock providers"), so the module configures none.
10. **cluster-bootstrap's root takes `cluster = module.talos.ref`** and applies `-target=module.talos` once, after the import.
    - The hand-built admin-context reference the v6 README used has no place in v7's `ref`.
    - Until that apply the token does not exist, and the root's providers would be unknown.
11. **The token's Role must grant the `<name>-kubeconfig`, `-talos` and `-talosconfig` Secrets** for `modules/cluster-credentials`.
    - The proofs review left open whether to narrow the Role. It grants every Secret in the namespace, `<name>-ca` included, so the token is in effect a workload admin.
    - Any narrower Role has to keep these three Secrets, or a cluster-credentials module that reads only the kubeconfig has to replace this one.
12. **One owner per Secret.** The BMC and UniFi Secrets move from cluster-bootstrap's `terraform` to v7, and cluster-bootstrap stops applying them.
13. **The pool resource is `capi_node_pool.worker`.** The design's examples say `workers`; `worker` keeps the v6 address, so the `moved` block in §9 needs no rename.
14. **No `adopted` marker.** CAPT owns every talos Hardware, and `capi_hardware`'s `adopted` has no v7 counterpart.
15. **`bmc_credentials_version` is one example variable for all machines.** Bump it to re-send every password.

## 8. Decisions for the owner

1. **The install Task's reboot action** (B5). Decided 2026-12-13: adopt the live values (`env.IMAGE` waitdaemon, `retries: 3`, `timeoutSeconds: 300`); done in the template.
2. **`talos-b8-ae-ed-7e-3f-6e`'s BMC host** (B6). Decided 2026-12-13: `10.0.147.7`, as the tfvars have it; the first apply corrects the live Hardware.
3. **The token's Secret scope** (rulings 11 and 12).

## 9. From the v6 example's state

`~/src/tfc/cluster` applied the v6 example as `module.cluster`, so it holds
`capi_cluster.this` (v6), `capi_machine_deployment.worker` and
`capi_object.hardware`. Its move, on its own branch afterwards (design §10):

1. `terraform state rm module.cluster.capi_cluster.this`.
2. The cluster's import block.
3. A `moved` block from `module.cluster.capi_machine_deployment.worker` to `module.cluster.capi_node_pool.worker` (`MoveState`).
4. `removed { from = module.cluster.capi_object.hardware, lifecycle { destroy = false } }`.

The plan should match §3, with the pools updating instead of importing. The
README's "Moving a live cluster to this module" has the blocks.
