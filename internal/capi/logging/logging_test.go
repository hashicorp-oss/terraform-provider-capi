// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package logging

import (
	"bytes"
	"context"
	"log"
	"testing"
)

// A standard logger gets one line per call, the level first (what
// go-plugin reads the level from), the bound fields and the call's sorted.
func TestStd(t *testing.T) {
	var buf bytes.Buffer
	l := Std(log.New(&buf, "", 0)).With(F("cluster", "prod"))
	ctx := context.Background()
	l.Info(ctx, "phase reached", F("phase", "moved"), F("attempt", 2))
	l.Warn(ctx, "bootstrap left running")
	l.Debug(ctx, "polling")
	want := "[INFO] phase reached attempt=2 cluster=prod phase=moved\n" +
		"[WARN] bootstrap left running cluster=prod\n" +
		"[DEBUG] polling cluster=prod\n"
	if buf.String() != want {
		t.Errorf("lines:\n%s\nwant:\n%s", buf.String(), want)
	}
	if Map(nil) != nil || Map([]Field{F("a", 1)})["a"] != 1 {
		t.Error("Map")
	}
	Nop().With(F("x", 1)).Info(ctx, "dropped")
}
