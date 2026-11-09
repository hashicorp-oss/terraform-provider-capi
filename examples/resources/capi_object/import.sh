#!/bin/bash
# An optional @<context> suffix names the management cluster's kubeconfig
# context (KUBE_CONFIG_PATH, else ~/.kube/config); without it, the current one.
# kind:namespace/name
terraform import capi_object.pool UnifiIPPool:capi/workers@admin@mgmt

# A kind no CAPI provider serves is named with its group: Kind.group
terraform import 'capi_object.hardware["node-1"]' Hardware.tinkerbell.org:tinkerbell/node-1@admin@mgmt
