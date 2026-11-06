#!/bin/bash
# [namespace/]name on the management cluster the provider block names. The
# import reads kubernetes_version, network, class (or infrastructure and
# control_plane) from the live cluster, so the configuration that describes it
# plans no change; timeouts, specs, manifests and inventory are configuration
# only. The first apply afterwards refuses to re-point the Cluster at objects
# other than the ones it has. A cluster that holds its own Cluster object is
# imported as externally managed, with a warning: do not destroy it through
# this resource.
terraform import capi_cluster.example my-cluster
terraform import capi_cluster.example capi-system/my-cluster
