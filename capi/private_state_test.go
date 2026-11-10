// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"strings"
	"testing"
)

// Every private-state record refuses a version a newer provider wrote, as
// the create checkpoint does, instead of reading it as an empty record.
func TestPrivateState_NewerRecordsAreRefused(t *testing.T) {
	ctx := context.Background()
	newer := []byte(`{"v":99}`)
	for name, load := range map[string]func(fakePrivate) bool{
		privateKeyTemplates: func(p fakePrivate) bool {
			_, d := loadTemplateRecord(ctx, p)
			return d.HasError()
		},
		privateKeyImport: func(p fakePrivate) bool {
			_, d := importPending(ctx, p)
			return d.HasError()
		},
		privateKeyManagesItself: func(p fakePrivate) bool {
			_, d := recordedManagesItself(ctx, p)
			return d.HasError()
		},
		privateKeyProvidersAdopted: func(p fakePrivate) bool {
			_, d := loadAdoptedProviders(ctx, p)
			return d.HasError()
		},
		privateKeyDelete: func(p fakePrivate) bool {
			_, d := loadDeleteCheckpoint(ctx, p)
			return d.HasError()
		},
	} {
		if !load(fakePrivate{name: newer}) {
			t.Errorf("%s: a record from a newer provider must be refused", name)
		}
		if load(fakePrivate{name: []byte(`{"v":1}`)}) {
			t.Errorf("%s: the current version must be read", name)
		}
		if load(fakePrivate{}) {
			t.Errorf("%s: no record must be read as empty", name)
		}
	}
}

func TestPrivateState_RecordsRoundTrip(t *testing.T) {
	ctx := context.Background()
	p := fakePrivate{}
	if d := markImported(ctx, p); d.HasError() {
		t.Fatal(d)
	}
	if pending, d := importPending(ctx, p); !pending || d.HasError() {
		t.Errorf("import marker: pending = %v, %v", pending, d)
	}
	if d := saveManagesItself(ctx, p, true); d.HasError() {
		t.Fatal(d)
	}
	if self, d := recordedManagesItself(ctx, p); !self || d.HasError() {
		t.Errorf("manages itself: %v, %v", self, d)
	}
	if d := saveAdoptedProviders(
		ctx,
		p,
		map[string]bool{"infrastructure/tinkerbell": true},
	); d.HasError() {
		t.Fatal(d)
	}
	if !strings.Contains(string(p[privateKeyProvidersAdopted]), `"v":1`) {
		t.Errorf("adopted providers record carries no version: %s", p[privateKeyProvidersAdopted])
	}
	adopted, d := loadAdoptedProviders(ctx, p)
	if d.HasError() || !adopted["infrastructure/tinkerbell"] || len(adopted) != 1 {
		t.Errorf("adopted = %v, %v", adopted, d)
	}
}

// The first provider versions recorded the adopted providers as a bare list.
func TestLoadAdoptedProviders_ReadsTheLegacyList(t *testing.T) {
	ctx := context.Background()
	p := fakePrivate{privateKeyProvidersAdopted: []byte(`["addon/helm","ipam/unifi"]`)}
	adopted, d := loadAdoptedProviders(ctx, p)
	if d.HasError() || len(adopted) != 2 || !adopted["addon/helm"] || !adopted["ipam/unifi"] {
		t.Errorf("adopted = %v, %v", adopted, d)
	}
}
