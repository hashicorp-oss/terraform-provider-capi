#!/bin/bash
# An optional @<context> suffix names the management cluster's kubeconfig
# context (KUBE_CONFIG_PATH, else ~/.kube/config); without it, the current one.
# namespace/name of the MachineHealthCheck.
terraform import capi_machine_health_check.workers capi/workers@admin@mgmt
