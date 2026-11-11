// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"strings"
	"testing"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/path"
	"github.com/hashicorp/terraform-plugin-framework/resource"
	"github.com/hashicorp/terraform-plugin-framework/tfsdk"
	"github.com/hashicorp/terraform-plugin-framework/types"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/client-go/tools/clientcmd"
	clientcmdapi "k8s.io/client-go/tools/clientcmd/api"
)

// An update of a finished cluster that changes only management.bootstrap or
// timeouts records the values and applies nothing; any other change, an
// import's first update, or an unfinished create runs the workflow.
func TestTuningOnlyUpdate(t *testing.T) {
	ctx := context.Background()
	state := storedExternalCluster(t)
	prior := clusterState(t, ctx, &state)
	request := func(planned tfsdk.State) resource.UpdateRequest {
		return resource.UpdateRequest{
			Plan:  tfsdk.Plan(planned),
			State: prior,
		}
	}
	unknownOp := types.ObjectUnknown(lastOperationAttrTypes())
	timeoutsOnly := setAt(
		t,
		ctx,
		clusterState(t, ctx, &state),
		path.Root("last_operation"),
		unknownOp,
	)
	timeoutsOnly = setAt(
		t,
		ctx,
		timeoutsOnly,
		path.Root("timeouts").AtName("update"),
		types.StringValue("90m"),
	)
	if tuning, d := tuningOnlyUpdate(
		ctx,
		request(timeoutsOnly),
		&state,
		false,
	); d.HasError() ||
		!tuning {
		t.Errorf("a timeouts-only update applies nothing: tuning=%v diags=%v", tuning, d)
	}
	bootstrapOnly := setAt(
		t,
		ctx,
		clusterState(t, ctx, &state),
		path.Root("last_operation"),
		unknownOp,
	)
	bootstrapOnly = setAt(
		t,
		ctx,
		bootstrapOnly,
		path.Root("management").AtName("bootstrap"),
		mustObject(t, ctx, managementBootstrapAttrTypes(), managementBootstrapModel{
			Type:      types.StringValue("kind"),
			Machine:   types.StringNull(),
			Kind:      types.ObjectNull(kindBootstrapAttrTypes()),
			OnFailure: types.StringValue("fail"),
			Boot:      types.ObjectNull(bootAttrTypes()),
			Kairos:    types.ObjectNull(kairosAttrTypes()),
			CoreOS:    types.ObjectNull(coreosAttrTypes()),
			Addons:    types.ObjectNull(bootstrapAddonsAttrTypes()),
		}),
	)
	if tuning, _ := tuningOnlyUpdate(ctx, request(bootstrapOnly), &state, false); !tuning {
		t.Error("a bootstrap-only update applies nothing")
	}
	if tuning, _ := tuningOnlyUpdate(ctx, request(bootstrapOnly), &state, true); tuning {
		t.Error("an import's first update always runs")
	}
	versioned := setAt(
		t,
		ctx,
		timeoutsOnly,
		path.Root("kubernetes_version"),
		types.StringValue("v1.32.0"),
	)
	if tuning, _ := tuningOnlyUpdate(ctx, request(versioned), &state, false); tuning {
		t.Error("a version change runs the workflow")
	}
	unfinished := state
	unfinished.Status = mustObject(t, ctx, statusAttrTypes(), statusModel{
		Phase:            types.StringValue(string(capi.PhaseMoved)),
		Error:            types.StringNull(),
		Endpoint:         types.StringNull(),
		CACertificate:    types.StringNull(),
		Description:      types.StringNull(),
		BootstrapCluster: types.StringNull(),
		Conditions:       types.ListNull(types.ObjectType{AttrTypes: conditionAttrTypes()}),
	})
	if tuning, _ := tuningOnlyUpdate(ctx, request(timeoutsOnly), &unfinished, false); tuning {
		t.Error("an unfinished create resumes whatever changed")
	}
}

// kubeconfigWithClientCert is a kubeconfig whose user authenticates with a
// client certificate expiring at notAfter.
func kubeconfigWithClientCert(t *testing.T, notAfter time.Time) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "admin"},
		NotBefore:    notAfter.Add(-time.Hour),
		NotAfter:     notAfter,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cfg := clientcmdapi.NewConfig()
	cfg.Clusters["c"] = &clientcmdapi.Cluster{Server: "https://10.0.0.1:6443"}
	cfg.AuthInfos["u"] = &clientcmdapi.AuthInfo{
		ClientCertificateData: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
	}
	cfg.Contexts["x"] = &clientcmdapi.Context{Cluster: "c", AuthInfo: "u"}
	cfg.CurrentContext = "x"
	raw, err := clientcmd.Write(*cfg)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// The checkpoint's kubeconfig is parsed for its client certificate's
// expiry; a refresh warns within thirty days of it, and never for a
// cluster reached through its root secrets or a kubeconfig without a
// certificate.
func TestRefreshCheckpointKubeconfig_WarnsBeforeExpiry(t *testing.T) {
	ctx := context.Background()
	soon := time.Now().Add(10 * 24 * time.Hour)
	if got, ok := clientCertificateNotAfter(kubeconfigWithClientCert(t, soon)); !ok ||
		got.Unix() != soon.Unix() {
		t.Errorf("NotAfter = %v, %v; want %v", got, ok, soon)
	}
	if _, ok := clientCertificateNotAfter(dummyKubeconfig); ok {
		t.Error("a kubeconfig without a client certificate has no expiry")
	}

	state := storedExternalCluster(t)
	mgmt, _ := extractManagement(ctx, &state)
	mgmt.SelfManaged = types.BoolValue(true)
	state.Management = mustObject(t, ctx, managementAttrTypes(), *mgmt)
	cp := &capi.Checkpoint{WorkloadKubeconfig: kubeconfigWithClientCert(t, soon)}
	// The cluster is not reachable here (no file at the path): the Secret
	// read is skipped and the expiry is still reported.
	diags := refreshCheckpointKubeconfig(ctx, fakePrivate(nil), &state, cp, "/nonexistent", true)
	var warnings []string
	for _, d := range diags.Warnings() {
		warnings = append(warnings, d.Summary())
	}
	if strings.Join(warnings, ",") != "Cluster credential expiring" {
		t.Errorf("warnings = %v, want the expiry warning", warnings)
	}
	cp.WorkloadKubeconfig = kubeconfigWithClientCert(t, time.Now().Add(300*24*time.Hour))
	if d := refreshCheckpointKubeconfig(
		ctx,
		fakePrivate(nil),
		&state,
		cp,
		"/nonexistent",
		true,
	); len(
		d.Warnings(),
	) != 0 {
		t.Errorf("a certificate far from expiry warns: %v", d)
	}
	if d := refreshCheckpointKubeconfig(
		ctx,
		fakePrivate(nil),
		&state,
		cp,
		"/nonexistent",
		false,
	); len(
		d,
	) != 0 {
		t.Errorf("an external cluster has no checkpoint kubeconfig to refresh: %v", d)
	}
}
