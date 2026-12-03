---
page_title: Object (Resource)
subcategory: ""
description: |-
  One object of an installed provider on the management cluster, server-side applied under this provider's field manager: the generic form of the typed object resources, for kinds they do not cover. api_version and kind name the object (take them from data.capi_provider_components); or give kind with provider_type and provider_name and the version is resolved from the installed CRDs at apply. Read compares every field spec sets, and every label and annotation the configuration names, against the live object; fields, labels and annotations a controller adds never show as drift. Import with kind:namespace/name[@<context>] (a kind outside the installed providers, such as Tinkerbell's Hardware, as Hardware.tinkerbell.org): the import records the spec fields, labels and annotations a configuration states, so the first plan after it compares the configuration with the object and ignores everything else on it. For an object this provider applied before, that is what its field manager owns (the object's managedFields): what a controller or the seed wrote is never recorded, and the configuration that applied the object plans no change. An object this provider never applied records its whole live spec, labels and annotations, what controllers wrote included (a Tinkerbell Hardware's instance.userdata holds credentials): its first plan is an update in any case, the one that takes the configured fields over, it shows what the configuration leaves out as removed and lists it in a warning, and the apply leaves that on the object and tracks only the configured fields from then on. terraform plan -generate-config-out writes out what was recorded.
---

# Object (Resource)

One object of an installed provider on the management cluster, server-side applied under this provider's field manager: the generic form of the typed object resources, for kinds they do not cover. `api_version` and `kind` name the object (take them from `data.capi_provider_components`); or give `kind` with `provider_type` and `provider_name` and the version is resolved from the installed CRDs at apply. Read compares every field `spec` sets, and every label and annotation the configuration names, against the live object; fields, labels and annotations a controller adds never show as drift. Import with `kind:namespace/name[@<context>]` (a kind outside the installed providers, such as Tinkerbell's Hardware, as `Hardware.tinkerbell.org`): the import records the `spec` fields, labels and annotations a configuration states, so the first plan after it compares the configuration with the object and ignores everything else on it. For an object this provider applied before, that is what its field manager owns (the object's `managedFields`): what a controller or the `seed` wrote is never recorded, and the configuration that applied the object plans no change. An object this provider never applied records its whole live `spec`, labels and annotations, what controllers wrote included (a Tinkerbell Hardware's `instance.userdata` holds credentials): its first plan is an update in any case, the one that takes the configured fields over, it shows what the configuration leaves out as removed and lists it in a warning, and the apply leaves that on the object and tracks only the configured fields from then on. `terraform plan -generate-config-out` writes out what was recorded.

## Example Usage

```terraform
# Any object of an installed provider; the API version is resolved from its
# CRDs. Only the fields the configuration sets are compared on read.
resource "capi_object" "pool" {
  cluster       = capi_cluster.prod.ref # only its connection is used
  provider_type = "ipam"
  provider_name = "unifi"
  kind          = "UnifiIPPool"
  name          = "workers"
  namespace     = "capi"
  spec = {
    network = "10.0.80.0/24"
    ranges  = [{ start = "10.0.80.100", end = "10.0.80.200" }]
  }
  wait     = { conditions = ["Ready"] }
  timeouts = { create = "5m", update = "5m" }
}

# With an explicit API version, and a seed: fields written once at create
# under their own field manager and then left to the controllers (CAPT writes
# the IPAM address from its claim, Tinkerbell turns netboot off), so their
# live values never plan a change.
resource "capi_object" "hardware" {
  cluster     = capi_cluster.prod.ref
  api_version = "tinkerbell.org/v1alpha2"
  kind        = "Hardware"
  name        = "worker-1"
  namespace   = "capi"
  spec = {
    agentID  = "3c:ec:ef:00:00:01"
    instance = { lookupID = "3c:ec:ef:00:00:01" }
  }
  seed = {
    spec = {
      networkInterfaces = {
        "3c:ec:ef:00:00:01" = {
          dhcp = { ipv4 = { leaseTimeSeconds = 86400 } }
          ipam = {
            ipv4 = {
              address     = "10.0.80.21"
              gateway     = "10.0.80.1"
              prefix      = 24
              hostname    = "worker-1"
              nameservers = ["10.0.80.1", "1.1.1.1"]
              classlessStaticRoutes = [
                { destinationDescriptor = "10.0.80.10/32", router = "10.0.80.1" },
              ]
            }
          }
          netboot = { disabled = false }
        }
      }
    }
  }
}
```

<!-- schema generated by tfplugindocs -->
## Schema

### Required

- `cluster` (Attributes) The cluster whose management cluster holds the object: only its `connection` is used. Set it to `capi_cluster.<name>.ref`, or write `{ name, namespace, connection }` for a cluster outside the configuration. No change to it replaces the object, and when nothing else changes the update only records it, another `name` or `namespace` included: nothing is contacted, applied or waited for, and the computed attributes stay as they are. A connection not known until apply (its cluster is being created) applies the object to it. (see [below for nested schema](#nestedatt--cluster))
- `kind` (String) Kind.
- `name` (String) Object name.

### Optional

> **NOTE**: [Write-only arguments](https://developer.hashicorp.com/terraform/language/resources/ephemeral#write-only-arguments) are supported in Terraform 1.11 and later.

- `annotations` (Map of String) Annotations. Read compares the keys the configuration names against the live object. An import records the annotations this provider applied, or every live one (except kubectl's `last-applied-configuration`) on an object it never applied.
- `api_version` (String) `group/version`. Resolved from the management cluster's CRDs when unset and `provider_type`/`provider_name` are given.
- `force_conflicts` (Boolean) Take ownership of fields another field manager holds instead of failing on the conflict.
- `labels` (Map of String) Labels. Read compares the keys the configuration names against the live object. An import records the labels this provider applied, or every live one on an object it never applied.
- `namespace` (String) Namespace. Default `default`; ignored for cluster-scoped kinds.
- `provider_name` (String) Provider name as clusterctl knows it.
- `provider_type` (String) With `provider_name`, the provider whose CRDs serve `kind`: `core`, `infrastructure`, `bootstrap`, `control_plane`, `ipam` or `addon`. Only needed when `api_version` is unset.
- `seed` (Attributes, [Write-only](https://developer.hashicorp.com/terraform/language/resources/ephemeral#write-only-arguments)) Fields applied once, when the object is created, under their own field manager (`terraform-provider-capi/seed`, without forcing), and never compared, re-applied or removed afterwards: for fields a controller takes over after create, such as a Tinkerbell Hardware's `networkInterfaces`. Write-only (Terraform 1.11 or later): read from the configuration at create and never stored, so it is in no plan or state, changing it later plans nothing, and an imported object, which never receives it, plans no update for it. A field cannot be set in both `spec` and `seed.spec`. (see [below for nested schema](#nestedatt--seed))
- `spec` (Dynamic) The object's `spec`, as an object with the CRD's camelCase keys. A `null` member is left out. A field the object carries and `spec` does not set is never compared or planned.
- `timeouts` (Attributes) (see [below for nested schema](#nestedatt--timeouts))
- `wait` (Attributes) What to wait for after the object is applied. By default nothing is waited for. (see [below for nested schema](#nestedatt--wait))

### Read-Only

- `id` (String) The ID of this resource.
- `last_operation` (Attributes) What the last create or update did: the `action`, how it ended (`outcome`), when, every wait it ran, what kept it from finishing (`failures`) and what it did along the way (`events`). Unknown in a plan that creates or updates the resource, unchanged by refresh, null after an import. A failed update records it, alone, into the prior state: every other attribute keeps its value and the next plan still shows the pending change. Lists keep the latest entries: up to 20 waits, 20 failures and 25 events, the first event saying how many were dropped. (see [below for nested schema](#nestedatt--last_operation))
- `manifest` (String) The applied object as YAML. Kept as it is by an update that changes none of `api_version`, `kind`, `name`, `namespace`, `labels`, `annotations` and `spec`.
- `status` (Dynamic) The object's `status`, as read: refreshed by every read; an update that changes what it renders from returns it fresh, any other plan carries it over unchanged.
- `uid` (String) The object's UID.

<a id="nestedatt--cluster"></a>
### Nested Schema for `cluster`

Required:

- `connection` (Attributes, Sensitive) How to reach the cluster that manages it. Exactly one of `kubeconfig`, `kubernetes`, or `endpoint` with `secrets`. (see [below for nested schema](#nestedatt--cluster--connection))
- `name` (String) Name of the Cluster.

Optional:

- `namespace` (String) Namespace of the Cluster. Default `default`.

<a id="nestedatt--cluster--connection"></a>
### Nested Schema for `cluster.connection`

Optional:

- `endpoint` (String) API endpoint of a cluster that manages itself; with `secrets`, each operation derives a short-lived admin credential.
- `kubeconfig` (String, Sensitive) Kubeconfig content of the managing cluster.
- `kubernetes` (Attributes) Kubernetes connection to the managing cluster, with the attributes of the `kubernetes` provider: `config_path`/`config_paths` with `config_context*`, or `host` with a token, a client certificate or basic auth. (see [below for nested schema](#nestedatt--cluster--connection--kubernetes))
- `secrets` (Map of String, Sensitive) Root secrets of a cluster that manages itself (`capi_cluster.provider_secrets`), keyed `<secret>/<key>`.
- `secrets_cluster` (String) The self-managed cluster `endpoint` and `secrets` belong to. Default the referenced cluster.

<a id="nestedatt--cluster--connection--kubernetes"></a>
### Nested Schema for `cluster.connection.kubernetes`

Optional:

- `client_certificate` (String) PEM-encoded client certificate for TLS authentication.
- `client_key` (String, Sensitive) PEM-encoded client certificate key for TLS authentication.
- `cluster_ca_certificate` (String) PEM-encoded root certificates bundle for TLS authentication.
- `config_context` (String) Context to choose from the kubeconfig.
- `config_context_auth_info` (String) Kubeconfig user to use with the context.
- `config_context_cluster` (String) Kubeconfig cluster to use with the context.
- `config_path` (String) Path to a kubeconfig file (`~` is expanded).
- `config_paths` (List of String) Paths to kubeconfig files, merged in order.
- `host` (String) The hostname (in form of URI) of the Kubernetes API server.
- `insecure` (Boolean) Whether the server is accessed without verifying its TLS certificate.
- `password` (String, Sensitive) The password for HTTP basic authentication.
- `proxy_url` (String) URL of the proxy to reach the API server through.
- `tls_server_name` (String) Server name sent for SNI and checked against the server certificate.
- `token` (String, Sensitive) Bearer token.
- `username` (String) The username for HTTP basic authentication.




<a id="nestedatt--seed"></a>
### Nested Schema for `seed`

Optional:

- `spec` (Dynamic, [Write-only](https://developer.hashicorp.com/terraform/language/resources/ephemeral#write-only-arguments)) Fields of the object's `spec` to write at create, as an object with the CRD's camelCase keys.


<a id="nestedatt--timeouts"></a>
### Nested Schema for `timeouts`

Optional:

- `create` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours).
- `delete` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours). Setting a timeout for a Delete operation is only applicable if changes are saved into state before the destroy operation occurs.
- `update` (String) A string that can be [parsed as a duration](https://pkg.go.dev/time#ParseDuration) consisting of numbers and unit suffixes, such as "30s" or "2h45m". Valid time units are "s" (seconds), "m" (minutes), "h" (hours).


<a id="nestedatt--wait"></a>
### Nested Schema for `wait`

Optional:

- `conditions` (List of String) Status conditions that must be `True`. An empty list waits for nothing.


<a id="nestedatt--last_operation"></a>
### Nested Schema for `last_operation`

Read-Only:

- `action` (String) `create`, `update`, `adopt` (the first update after an import, which takes fields over from other field managers) or `resume` (`capi_cluster` continuing a create that stopped at a phase).
- `duration` (String) How long the apply took, as a Go duration.
- `events` (Attributes List) What the apply did worth knowing, in order: fields taken over from other field managers, templates retired, providers installed or upgraded, pivot phases reached, media booted or ejected. (see [below for nested schema](#nestedatt--last_operation--events))
- `failures` (Attributes List) What kept the apply from finishing: a machine with its failing conditions, an object's condition a wait timed out on, the phase a cluster create stopped at, or the error itself. (see [below for nested schema](#nestedatt--last_operation--failures))
- `finished` (String) When the apply finished (RFC 3339).
- `outcome` (String) `succeeded`, `failed`, or `resumable` (`capi_cluster`: stopped at a phase, kept for the next apply).
- `started` (String) When the apply started (RFC 3339).
- `waits` (Attributes List) Every condition or readiness wait the apply ran, in order. (see [below for nested schema](#nestedatt--last_operation--waits))

<a id="nestedatt--last_operation--events"></a>
### Nested Schema for `last_operation.events`

Read-Only:

- `message` (String) What happened.
- `reason` (String) A short CamelCase reason (`TemplatesRetired`).
- `time` (String) When (RFC 3339).
- `type` (String) `Normal` or `Warning`.


<a id="nestedatt--last_operation--failures"></a>
### Nested Schema for `last_operation.failures`

Read-Only:

- `message` (String) The controller's or the error's message.
- `object` (String) The object (`Machine ns/name`).
- `reason` (String) A short reason (`Ready=False (NodeNotFound)`).


<a id="nestedatt--last_operation--waits"></a>
### Nested Schema for `last_operation.waits`

Read-Only:

- `conditions` (List of String) What had to hold: condition types, or a short phrase (`answers`).
- `duration` (String) How long the wait took, as a Go duration.
- `message` (String) Why it did not succeed.
- `outcome` (String) `succeeded`, `timed_out` or `failed`.
- `target` (String) What was waited for (`MachineDeployment ns/name`).

## Import

Import is supported using the following syntax:

In Terraform v1.12.0 and later, the [`import` block](https://developer.hashicorp.com/terraform/language/import) can be used with the `identity` attribute, for example:

```terraform
import {
  to = capi_object.pool
  identity = {
    kind      = "UnifiIPPool"
    namespace = "capi"
    name      = "workers"
  }
}
```

<!-- schema generated by tfplugindocs -->
### Identity Schema

#### Required

- `kind` (String) Kind of the object.
- `name` (String) Name of the object.

#### Optional

- `namespace` (String) Namespace of the object. Default `default`.

The [`terraform import` command](https://developer.hashicorp.com/terraform/cli/commands/import) can be used, for example:

```shell
#!/bin/bash
# An optional @<context> suffix names the management cluster's kubeconfig
# context (KUBE_CONFIG_PATH, else ~/.kube/config); without it, the current one.
# kind:namespace/name
terraform import capi_object.pool UnifiIPPool:capi/workers@admin@mgmt

# A kind no CAPI provider serves is named with its group: Kind.group
terraform import 'capi_object.hardware["node-1"]' Hardware.tinkerbell.org:tinkerbell/node-1@admin@mgmt
```
