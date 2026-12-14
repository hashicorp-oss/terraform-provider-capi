#!/bin/bash
# namespace/cluster/name[@<context>]: the topology entry `name` of the
# Cluster, read with its worker class's machine template and the Hardware it
# selects. The first apply takes the entry over from the tool that applied it.
terraform import capi_node_pool.amd64 tinkerbell/talos/amd64@admin@talos
