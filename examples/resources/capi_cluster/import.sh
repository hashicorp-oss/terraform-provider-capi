#!/bin/bash
# [namespace/]name[@<context>] on the cluster the kubeconfig context names
# (KUBE_CONFIG_PATH, else ~/.kube/config; no suffix: its current context).
# The import reads the stack's inputs, kubernetes_version, network, the
# address pool and the control plane's machines (without their BMC
# passwords) from the live objects, recording the live template names, so
# the configuration that describes the cluster plans no change to them. A
# template that would re-render differently fails the import: adopting it
# would roll machines. The first apply afterwards takes the fields this
# provider sets over from the tools that applied them, and creates the
# cluster's scoped token.
terraform import capi_cluster.example my-cluster
terraform import capi_cluster.example tinkerbell/talos@admin@talos
