// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package kairos

import (
	"context"
	"strings"
	"testing"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
)

// A silent first boot is a timed-out SSH wait; the retry boots again and
// the rest of the create is recorded wait by wait.
func TestCreate_RecordsTheOperation(t *testing.T) {
	h := newHarness(t, testConfig(t), &fakeBMC{bootsAfter: 1}, nil)
	op := capi.NewOperation()
	ctx := capi.WithOperation(context.Background(), op)
	if _, err := h.b.Create(ctx, capi.BootstrapOptions{Name: "x"}); err != nil {
		t.Fatal(err)
	}
	rec := op.Record()
	var reasons []string
	for _, e := range rec.Events {
		reasons = append(reasons, e.Reason)
	}
	if got := strings.Join(reasons, ","); got != "MediaBoot,MediaBoot" {
		t.Errorf("events = %s", got)
	}
	var waits []string
	for _, w := range rec.Waits {
		waits = append(waits, strings.Fields(w.Target)[0]+" "+w.Outcome)
	}
	want := "SSH timed_out,SSH succeeded,kubeconfig succeeded,Node succeeded"
	if got := strings.Join(waits, ","); got != want {
		t.Errorf("waits = %s, want %s", got, want)
	}
}
