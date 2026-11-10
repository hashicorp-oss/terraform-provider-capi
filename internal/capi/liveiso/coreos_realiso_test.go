// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package liveiso

import (
	"os"
	"strings"
	"testing"
)

// TestCoreOSPatches_RealISO customizes a real Fedora CoreOS live ISO when
// LIVEISO_FCOS_ISO names one, writing the result to LIVEISO_OUT (if set)
// with the Ignition config in LIVEISO_IGNITION and the kernel arguments in
// LIVEISO_KARGS (space-separated). Skipped otherwise.
func TestCoreOSPatches_RealISO(t *testing.T) {
	src := os.Getenv("LIVEISO_FCOS_ISO")
	if src == "" {
		t.Skip("LIVEISO_FCOS_ISO not set")
	}
	ign := []byte(`{"ignition":{"version":"3.4.0"}}`)
	if p := os.Getenv("LIVEISO_IGNITION"); p != "" {
		var err error
		if ign, err = os.ReadFile(p); err != nil {
			t.Fatal(err)
		}
	}
	kargs := strings.Fields(os.Getenv("LIVEISO_KARGS"))
	if len(kargs) == 0 {
		kargs = []string{"coreos.liveiso.fromram"}
	}

	f, err := os.Open(src)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	patches, err := CoreOSPatches(f, CoreOSOptions{Ignition: ign, AppendKernelArgs: kargs})
	if err != nil {
		t.Fatal(err)
	}
	if len(patches) < 2 {
		t.Fatalf("got %d patches, want the Ignition area and the karg areas", len(patches))
	}
	for _, p := range patches {
		t.Logf("patch at %d, %d bytes", p.Offset, len(p.Data))
	}
	if out := os.Getenv("LIVEISO_OUT"); out != "" {
		if err := WriteCustomized(out, src, patches); err != nil {
			t.Fatal(err)
		}
		t.Logf("wrote %s", out)
	}
}
