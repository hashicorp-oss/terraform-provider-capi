#!/bin/bash
# [namespace/]name[@<context>] on the management cluster the kubeconfig
# context names (KUBE_CONFIG_PATH, else ~/.kube/config; no suffix: its current
# context). The kubeconfig file is recorded as an absolute path
# (management.kubernetes.config_path): configure it the same, e.g. with
# pathexpand(), for a first plan without changes. The import reads kubernetes_version, network, the providers and
# specs, and for a topology cluster its ClusterClass and every template the
# class references (recording their live names), so the configuration that
# describes it plans no change. A template that would re-render differently
# fails the import: adopting it would roll machines. The first apply
# afterwards refuses to re-point the Cluster at other objects. A cluster that
# holds its own Cluster object is imported as externally managed, with a
# warning: do not destroy it through this resource.
terraform import capi_cluster.example my-cluster
terraform import capi_cluster.example tinkerbell/talos@admin@talos
