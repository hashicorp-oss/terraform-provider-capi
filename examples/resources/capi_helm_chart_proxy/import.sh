#!/bin/bash
# An optional @<context> suffix names the management cluster's kubeconfig
# context (KUBE_CONFIG_PATH, else ~/.kube/config); without it, the current one.
# namespace/name of the HelmChartProxy.
terraform import capi_helm_chart_proxy.cilium capi/cilium@admin@mgmt
