#!/bin/bash
# An optional @<context> suffix names the management cluster's kubeconfig
# context (KUBE_CONFIG_PATH, else ~/.kube/config); without it, the current one.
# kind:namespace/name
terraform import capi_object.pool UnifiIPPool:capi/workers@admin@mgmt
