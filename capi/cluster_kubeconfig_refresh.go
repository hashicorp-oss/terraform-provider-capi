// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"time"

	"github.com/hashicorp/terraform-plugin-framework/diag"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"k8s.io/client-go/tools/clientcmd"
)

// A self-managed cluster whose provider creates neither a <name>-ca nor a
// <name>-talos Secret is reached through the workload kubeconfig the move
// captured into the checkpoint, whose client certificate expires (a year
// for kubeadm). A refresh that went through it reads the cluster's current
// <name>-kubeconfig Secret back into the checkpoint, and warns while the
// certificate in use has less than thirty days left.

// kubeconfigExpiryWarning is how long before the client certificate's
// expiry a refresh starts warning.
const kubeconfigExpiryWarning = 30 * 24 * time.Hour

// refreshCheckpointKubeconfig is what Read does with the checkpoint's
// kubeconfig once the cluster answered through it (or the derived
// credential, in which case nothing is recorded).
func refreshCheckpointKubeconfig(
	ctx context.Context,
	w privateWriter,
	data *clusterResourceModel,
	cp *capi.Checkpoint,
	kubeconfigPath string,
	selfManaged bool,
) diag.Diagnostics {
	var diags diag.Diagnostics
	if !selfManaged || cp == nil || cp.WorkloadKubeconfig == "" {
		return diags
	}
	secrets, d := providerSecretsFromDynamic(ctx, data.ProviderSecrets)
	diags.Append(d...)
	if len(rootSecrets(secrets)) > 0 {
		return diags // a credential derived from the root secrets never expires on us
	}
	namespace, name := data.Namespace.ValueString(), data.Name.ValueString()
	client, err := capi.NewObjectClient(
		&capi.Cluster{Name: name, KubeconfigPath: kubeconfigPath, Namespace: namespace},
		capi.DefaultFieldManager,
	)
	if err == nil {
		if raw, err := client.ClusterKubeconfig(ctx, namespace, name); err == nil &&
			string(raw) != cp.WorkloadKubeconfig {
			cp.WorkloadKubeconfig = string(raw)
			diags.Append(saveCheckpoint(ctx, w, cp)...)
		}
	}
	notAfter, ok := clientCertificateNotAfter(cp.WorkloadKubeconfig)
	if ok && time.Until(notAfter) < kubeconfigExpiryWarning {
		diags.AddWarning(
			"Cluster credential expiring",
			fmt.Sprintf(
				"The kubeconfig cluster %s/%s is managed through expires on %s. Rotate the cluster's %s-kubeconfig Secret (Cluster API renews it when its certificate is within the renewal window), or the next refresh after that date cannot reach the cluster.",
				namespace,
				name,
				notAfter.UTC().Format(time.RFC3339),
				name,
			),
		)
	}
	return diags
}

// clientCertificateNotAfter is the expiry of the kubeconfig's current
// user's client certificate, when it has one.
func clientCertificateNotAfter(kubeconfig string) (time.Time, bool) {
	cfg, err := clientcmd.Load([]byte(kubeconfig))
	if err != nil {
		return time.Time{}, false
	}
	ctxName := cfg.CurrentContext
	kctx, ok := cfg.Contexts[ctxName]
	if !ok {
		return time.Time{}, false
	}
	auth, ok := cfg.AuthInfos[kctx.AuthInfo]
	if !ok || len(auth.ClientCertificateData) == 0 {
		return time.Time{}, false
	}
	block, _ := pem.Decode(auth.ClientCertificateData)
	if block == nil {
		return time.Time{}, false
	}
	cert, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		return time.Time{}, false
	}
	return cert.NotAfter, true
}
