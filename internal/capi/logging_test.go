// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
)

// recordingLogger keeps every line as "LEVEL msg k=v".
type recordingLogger struct {
	lines  *[]string
	fields []logging.Field
}

func newRecordingLogger() (*recordingLogger, *[]string) {
	lines := &[]string{}
	return &recordingLogger{lines: lines}, lines
}

func (r *recordingLogger) With(fields ...logging.Field) logging.Logger {
	return &recordingLogger{
		lines:  r.lines,
		fields: append(append([]logging.Field{}, r.fields...), fields...),
	}
}

func (r *recordingLogger) record(level, msg string, fields []logging.Field) {
	all := append(append([]logging.Field{}, r.fields...), fields...)
	*r.lines = append(*r.lines, level+" "+msg+logging.Format(all))
}

func (r *recordingLogger) Debug(_ context.Context, msg string, fields ...logging.Field) {
	r.record("DEBUG", msg, fields)
}

func (r *recordingLogger) Info(_ context.Context, msg string, fields ...logging.Field) {
	r.record("INFO", msg, fields)
}

func (r *recordingLogger) Warn(_ context.Context, msg string, fields ...logging.Field) {
	r.record("WARN", msg, fields)
}

// A pivot logs every phase it reaches at INFO with the phase as a field,
// the clusterctl init and move, and a tolerated failure at WARN; the nop
// logger is the default, so a manager built without one logs nothing and
// never checks for nil.
func TestManager_CreateCluster_LogsThePivot(t *testing.T) {
	rec, lines := newRecordingLogger()
	mgr, _ := newPivotMocksWith(WithLogger(rec))
	if _, err := mgr.CreateCluster(context.Background(), pivotOptions()); err != nil {
		t.Fatal(err)
	}
	var phases []string
	for _, l := range *lines {
		if strings.HasPrefix(l, "INFO phase reached phase=") {
			phases = append(phases, strings.TrimPrefix(l, "INFO phase reached phase="))
		}
	}
	want := []string{
		string(PhaseBootstrapping), string(PhaseInitialized),
		string(PhaseControlPlaneInitialized), string(PhasePaused), string(PhaseHandedOver),
		string(PhaseMoved), string(PhasePivoted), string(PhaseReady),
	}
	if strings.Join(phases, ",") != strings.Join(want, ",") {
		t.Errorf("phases logged = %v, want %v", phases, want)
	}
	for _, needle := range []string{
		"INFO Creating bootstrap cluster for bm",
		"INFO Installing CAPI providers on ",
		"INFO Pivoting CAPI management to workload cluster bm",
		"INFO Deleting bootstrap cluster tinkerbell-bm-bootstrap",
	} {
		found := false
		for _, l := range *lines {
			if strings.HasPrefix(l, needle) {
				found = true
			}
		}
		if !found {
			t.Errorf("no line starting %q in:\n%s", needle, strings.Join(*lines, "\n"))
		}
	}

	rec, lines = newRecordingLogger()
	mgr, pm := newPivotMocksWith(WithLogger(rec))
	pm.bootstrapper.DeleteFunc = func(context.Context, *Cluster) error {
		return context.DeadlineExceeded
	}
	_, _ = mgr.CreateCluster(context.Background(), pivotOptions())
	warned := false
	for _, l := range *lines {
		if strings.HasPrefix(
			l,
			"WARN failed to delete the bootstrap cluster bootstrap=tinkerbell-bm-bootstrap error=",
		) {
			warned = true
		}
	}
	if !warned {
		t.Errorf("no WARN for the bootstrap left running in:\n%s", strings.Join(*lines, "\n"))
	}

	if NewManager().logger != logging.Nop() {
		t.Error("the default logger is the nop logger")
	}
	NewManager(
		WithLogger(nil),
	).logger.Info(
		context.Background(),
		"a nil option keeps the nop logger",
	)
}
