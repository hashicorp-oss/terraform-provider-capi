// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"

	"github.com/hashicorp/terraform-plugin-log/tflog"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
)

// The engine logs through logging.Logger (internal/capi/logging); this is
// the provider's implementation, over a tflog subsystem named `engine`, so
// its progress reaches Terraform's log at the level of the line
// (TF_LOG_PROVIDER=INFO shows every phase, clusterctl init and move, boot
// attempt and addon install of a two-hour pivot) and the engine can be
// turned up to DEBUG on its own with TF_LOG_PROVIDER_CAPI_ENGINE. Every
// line carries the resource, cluster and namespace engineContext set once
// per RPC; the engine adds its own fields (phase, bootstrap, attempt).

// engineSubsystem is the tflog subsystem the engine logs under.
const engineSubsystem = "engine"

// engineLevelEnv is the environment variable that sets the engine
// subsystem's level on its own.
const engineLevelEnv = "TF_LOG_PROVIDER_CAPI_ENGINE"

// engineContext registers the engine subsystem on the RPC's context and
// sets the fields every engine line carries.
func engineContext(ctx context.Context, resource, namespace, name string) context.Context {
	ctx = tflog.NewSubsystem(ctx, engineSubsystem, tflog.WithLevelFromEnv(engineLevelEnv))
	ctx = tflog.SubsystemSetField(ctx, engineSubsystem, "resource", resource)
	ctx = tflog.SubsystemSetField(ctx, engineSubsystem, "cluster", name)
	ctx = tflog.SubsystemSetField(ctx, engineSubsystem, "namespace", namespace)
	return ctx
}

// engineLogger is the tflog-backed logging.Logger.
type engineLogger struct {
	fields []logging.Field
}

var _ logging.Logger = engineLogger{}

func newEngineLogger() logging.Logger { return engineLogger{} }

func (l engineLogger) With(fields ...logging.Field) logging.Logger {
	return engineLogger{fields: append(append([]logging.Field{}, l.fields...), fields...)}
}

func (l engineLogger) all(fields []logging.Field) map[string]any {
	return logging.Map(append(append([]logging.Field{}, l.fields...), fields...))
}

func (l engineLogger) Debug(ctx context.Context, msg string, fields ...logging.Field) {
	tflog.SubsystemDebug(ctx, engineSubsystem, msg, l.all(fields))
}

func (l engineLogger) Info(ctx context.Context, msg string, fields ...logging.Field) {
	tflog.SubsystemInfo(ctx, engineSubsystem, msg, l.all(fields))
}

func (l engineLogger) Warn(ctx context.Context, msg string, fields ...logging.Field) {
	tflog.SubsystemWarn(ctx, engineSubsystem, msg, l.all(fields))
}
