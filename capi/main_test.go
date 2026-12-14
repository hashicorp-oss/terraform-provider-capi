// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"os"
	"testing"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// TestMain keeps every plan from reaching a cluster for its warnings: a
// test's derived endpoint answers nothing, and each plan would wait for it.
// The tests of those warnings stub planObjectChanges themselves.
func TestMain(m *testing.M) {
	planObjectChanges = func(
		context.Context,
		capi.CreateClusterOptions,
	) (*capi.ObjectClient, []unstructured.Unstructured, error) {
		return nil, nil, errors.New("tests reach no cluster at plan time")
	}
	os.Exit(m.Run())
}
