// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// providerInstaller is the clusterctl lifecycle the resource drives.
type providerInstaller interface {
	Init(ctx context.Context, cluster *capi.Cluster, opts capi.InitOptions) error
	Upgrade(ctx context.Context, cluster *capi.Cluster, opts capi.UpgradeOptions) error
	Uninstall(ctx context.Context, cluster *capi.Cluster, opts capi.UninstallOptions) error
	Installed(ctx context.Context, cluster *capi.Cluster) ([]capi.InstalledProvider, error)
}
