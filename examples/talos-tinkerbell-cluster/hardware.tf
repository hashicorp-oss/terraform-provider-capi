# One Tinkerbell v1alpha2 Hardware per node, with its BMC connection embedded
# and the credentials in a <node>-auth Secret, as cluster-bootstrap's
# modules/node renders them. The Secrets are sensitive manifests of
# capi_cluster.this (cluster.tf): nothing but this configuration writes them,
# so the cluster applies them with its other management objects and they are
# there before any Hardware names one.
#
# The Hardware is a capi_object: capi_hardware renders the older v1alpha1
# Hardware with a separate rufio Machine. Only the fields set in `spec`,
# `labels` and `annotations` are compared on read: CAPT's owner labels, the
# agent attributes and the instance user data stay the controllers'.
#
# The network interfaces are a `seed`: applied once when the Hardware is
# created, under their own field manager, and never compared or re-applied,
# as cluster-bootstrap's network_seed was. It is write-only, so no plan or
# state shows it and it plans nothing for a Hardware that already exists. After create they are other
# controllers': CAPT writes the claimed address into the IPAM block and
# Tinkerbell flips netboot.disabled around each Workflow. Imported Hardware
# never receives the seed, so what talos's boards carry (routes to the old
# VIP, a hand-added route) stays as it is.
#
# spec.arch is left out: Tinkerbell's controller drops it on its next write
# (seen on talos 2026-11-09, gone 25 seconds after an apply set it), so it
# would plan a change on every run. The install Task reads the architecture
# from the tinkerbell.org/talos-arch annotation.
locals {
  # Redfish over gofish with basic auth by default (KVM-class BMCs degrade
  # under bmclib's full provider gauntlet); a node's provider_options override
  # these key by key.
  hardware_bmc = {
    for name, node in local.nodes : name => node.bmc == null ? null : merge(
      {
        host        = node.bmc.host
        insecureTLS = node.bmc.insecure_tls
        providerOptions = merge({
          preferredOrder = ["gofish"]
          redfish        = merge({ useBasicAuth = true }, node.bmc.port == null ? {} : { port = node.bmc.port })
        }, try({ for k, v in node.bmc.provider_options : k => v if v != null }, {}))
      },
      node.bmc.port == null ? {} : { port = node.bmc.port },
      node.bmc.auth == null ? {} : { credentialsRef = { name = "${name}-auth", namespace = var.namespace } },
    )
  }

  # Each node's Hardware: labels, annotations and spec, shared by
  # capi_object.hardware and, in pivot mode, the seed control plane's
  # manifest (bootstrap.tf).
  hardware = {
    for name, node in local.nodes : name => {
      labels = {
        "tinkerbell.org/role"    = node.machine_type
        "tinkerbell.org/variant" = local.node_variants[name]
      }

      # The install Task takes the architecture from talos-arch (the schematic
      # and version come from the installer the machine configuration names).
      # The node already running the cluster is marked provisioned, so CAPT
      # adopts it instead of imaging it.
      annotations = merge(
        {
          "cluster.x-k8s.io/cluster-name" = var.cluster_name
          "tinkerbell.org/talos-arch"     = node.arch
        },
        name == local.bootstrap_node ? { "v1alpha1.tinkerbell.org/provisioned" = "true" } : {},
      )

      spec = merge(
        local.hardware_bmc[name] == null ? {} : {
          bmc = {
            connection = local.hardware_bmc[name]
            bootMode   = node.bmc.boot_mode
          }
        },
        {
          agentID        = node.interfaces[0].mac
          auto           = { enrollmentEnabled = true }
          instance       = { lookupID = node.interfaces[0].mac }
          storageDevices = [for d in node.disks : { name = d.device }]
        },
      )
    }
  }

  # Each node's network seed, keyed by MAC as v1alpha2 keys networkInterfaces.
  # smee runs as a ProxyDHCP server beside the router, so the ipam block never
  # goes on the wire as DHCP options: the install Task's talosmeta action
  # writes it into the platform network configuration (META key 0xa), and a
  # node picks it up when it is imaged.
  #
  # - The VIP route rides option 121 and the default route option 3 only:
  #   a 0.0.0.0/0 entry here as well gave every node two default routes and
  #   left Talos' RouteSpecController failing forever on "file exists".
  # - Only a pinned address is seeded; otherwise CAPT writes the one it
  #   claims from the pool.
  # - netboot.disabled is false by default and left out unless true (the
  #   adopted node), so this map is also safe to re-apply: the pivot's seed
  #   Hardware is a management manifest of capi_cluster.this, applied again
  #   after the move, and never owns the flag Tinkerbell flips.
  # - ipxe_binary picks the iPXE build smee offers, where iPXE's own driver
  #   cannot take the NIC from the firmware (the X550: snp-x86_64.efi).
  hardware_network = {
    for name, node in local.nodes : name => {
      for iface in node.interfaces : lower(iface.mac) => {
        dhcp = { ipv4 = { leaseTimeSeconds = 86400 } }
        ipam = { ipv4 = merge(
          {
            hostname              = name
            nameservers           = coalesce(var.nameservers, [var.gateway_ip, "1.1.1.1"])
            classlessStaticRoutes = [{ destinationDescriptor = "${var.virtual_ip}/32", router = var.gateway_ip }]
          },
          iface.ip == null ? {} : { address = iface.ip, gateway = var.gateway_ip, prefix = tostring(local.node_prefix) },
        ) }
        netboot = merge(
          name == local.bootstrap_node ? { disabled = true } : {},
          iface.ipxe_binary == null ? {} : { ipxe = { binary = iface.ipxe_binary } },
        )
      }
    }
  }

  # The nodes this file creates Hardware for: every one, less the seed
  # control plane a pivot hands to capi_cluster.this.
  hardware_nodes = { for name, node in local.nodes : name => node if name != local.seed_node }

  # Every node's BMC credentials, the seed control plane's included, in node
  # name order. `data` rather than `stringData`: a server-side apply owns the
  # keys it sets, and stringData is never stored.
  bmc_secrets = [
    for name, node in local.nodes : {
      apiVersion = "v1"
      kind       = "Secret"
      metadata   = { name = "${name}-auth", namespace = var.namespace }
      type       = "kubernetes.io/basic-auth"
      data = {
        username = base64encode(node.bmc.auth.username)
        password = base64encode(node.bmc.auth.password)
      }
    } if node.bmc != null && try(node.bmc.auth, null) != null
  ]
}

resource "capi_object" "hardware" {
  for_each = local.hardware_nodes

  cluster     = capi_cluster.this.ref
  api_version = "tinkerbell.org/v1alpha2"
  kind        = "Hardware"
  name        = each.key
  namespace   = var.namespace

  labels      = local.hardware[each.key].labels
  annotations = local.hardware[each.key].annotations
  spec        = local.hardware[each.key].spec
  seed        = { spec = { networkInterfaces = local.hardware_network[each.key] } }
}
