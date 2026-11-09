#!/bin/bash
# An optional @<context> suffix names the management cluster's kubeconfig
# context (KUBE_CONFIG_PATH, else ~/.kube/config); without it, the current one.
# namespace/name of the Hardware.
terraform import capi_hardware.cp_1 capi/cp-1@admin@mgmt
