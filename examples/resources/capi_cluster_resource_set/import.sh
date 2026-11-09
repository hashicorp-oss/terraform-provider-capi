#!/bin/bash
# An optional @<context> suffix names the management cluster's kubeconfig
# context (KUBE_CONFIG_PATH, else ~/.kube/config); without it, the current one.
# namespace/name of the ClusterResourceSet; its ConfigMaps and Secrets are
# read back into manifests and secrets.
terraform import capi_cluster_resource_set.lb_pool capi/tinkerbell-lb-pool@admin@mgmt
