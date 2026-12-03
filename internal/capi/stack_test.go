// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"reflect"
	"testing"
)

func readyConditions(seconds int64) []any {
	return []any{
		map[string]any{"type": "Ready", "status": "Unknown", "timeoutSeconds": seconds},
		map[string]any{"type": "Ready", "status": "False", "timeoutSeconds": seconds},
	}
}

func TestHealthCheck_Render(t *testing.T) {
	checks := map[string]any{
		"nodeStartupTimeoutSeconds": int64(1800),
		"unhealthyNodeConditions":   readyConditions(1800),
	}
	cases := []struct {
		name string
		got  HealthCheck
		want map[string]any
	}{
		{
			// Checked, never remediated: any unhealthy machine short-circuits.
			name: "control plane",
			got:  DefaultControlPlaneHealthCheck(),
			want: map[string]any{
				"checks": checks,
				"remediation": map[string]any{
					"triggerIf": map[string]any{"unhealthyLessThanOrEqualTo": int64(0)},
				},
			},
		},
		{
			name: "pool",
			got:  DefaultPoolHealthCheck(),
			want: map[string]any{
				"checks": checks,
				"remediation": map[string]any{
					"triggerIf":   map[string]any{"unhealthyLessThanOrEqualTo": int64(1)},
					"maxInFlight": int64(1),
				},
			},
		},
		{
			// A disabled remediation ignores the bounds it was given.
			name: "disabled with bounds",
			got: HealthCheck{
				NodeStartupTimeout: DefaultControlPlaneHealthCheck().NodeStartupTimeout,
				UnhealthyTimeout:   DefaultControlPlaneHealthCheck().UnhealthyTimeout,
				Remediation: Remediation{
					MaxUnhealthy: new(int64(3)),
					MaxInFlight:  new(int64(2)),
				},
			},
			want: map[string]any{
				"checks": checks,
				"remediation": map[string]any{
					"triggerIf": map[string]any{"unhealthyLessThanOrEqualTo": int64(0)},
				},
			},
		},
		{
			// Enabled without bounds: remediation always allowed, CAPI's defaults.
			name: "enabled without bounds",
			got: HealthCheck{
				NodeStartupTimeout: DefaultPoolHealthCheck().NodeStartupTimeout,
				UnhealthyTimeout:   DefaultPoolHealthCheck().UnhealthyTimeout,
				Remediation:        Remediation{Enabled: true},
			},
			want: map[string]any{"checks": checks},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := c.got.Render(); !reflect.DeepEqual(got, c.want) {
				t.Errorf("Render() =\n%#v\nwant\n%#v", got, c.want)
			}
		})
	}
}

func TestDeletion_Render(t *testing.T) {
	want := map[string]any{
		"nodeDrainTimeoutSeconds":        int64(600),
		"nodeVolumeDetachTimeoutSeconds": int64(300),
	}
	if got := DefaultDeletion().Render(); !reflect.DeepEqual(got, want) {
		t.Errorf("Render() = %#v, want %#v", got, want)
	}
}
