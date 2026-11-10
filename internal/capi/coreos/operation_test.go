// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// A create records the ISO it built, each boot, the eject, and its waits for
// the API and the node.
func TestCreate_RecordsTheOperation(t *testing.T) {
	cfg := testConfig(t)
	h := newHarness(t, cfg, nil, nil)
	op := capi.NewOperation()
	ctx := capi.WithOperation(context.Background(), op)
	if _, err := h.b.Create(ctx, capi.BootstrapOptions{Name: "bm-bootstrap"}); err != nil {
		t.Fatal(err)
	}
	rec := op.Record()
	var reasons []string
	for _, e := range rec.Events {
		reasons = append(reasons, e.Reason)
	}
	if got := strings.Join(reasons, ","); got != "ISOBuilt,MediaBoot,MediaEjected" {
		t.Errorf("events = %s", got)
	}
	var waits []string
	for _, w := range rec.Waits {
		waits = append(waits, w.Target+" "+strings.Join(w.Conditions, "+")+" "+w.Outcome)
	}
	want := []string{
		"API https://10.0.0.50:6443 answers succeeded",
		"Node " + cfg.Machine.Hostname + " Ready succeeded",
	}
	if strings.Join(waits, "\n") != strings.Join(want, "\n") {
		t.Errorf("waits:\n%s\nwant:\n%s", strings.Join(waits, "\n"), strings.Join(want, "\n"))
	}
}

// A node that never reports Ready is a timed-out wait.
func TestCreate_RecordsTheKubernetesTimeout(t *testing.T) {
	h := newHarness(t, testConfig(t), nil, nil)
	h.node.notReadyFor = 1 << 30
	h.b.timeouts.Kubernetes = 50 * time.Millisecond
	op := capi.NewOperation()
	ctx := capi.WithOperation(context.Background(), op)
	if _, err := h.b.Create(ctx, capi.BootstrapOptions{Name: "x"}); err == nil {
		t.Fatal("want the Kubernetes timeout")
	}
	waits := op.Record().Waits
	last := waits[len(waits)-1]
	if !strings.HasPrefix(last.Target, "Node ") || last.Outcome != capi.WaitTimedOut {
		t.Errorf("last wait = %+v", last)
	}
}
