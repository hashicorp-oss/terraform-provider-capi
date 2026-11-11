// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package addons

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi"
	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
	"helm.sh/helm/v3/pkg/action"
	"helm.sh/helm/v3/pkg/chartutil"
	kubefake "helm.sh/helm/v3/pkg/kube/fake"
	"helm.sh/helm/v3/pkg/storage"
	"helm.sh/helm/v3/pkg/storage/driver"
)

// memoryHelm is an SDK client over an in-memory release store and a kube
// client that prints instead of applying, as Helm's own tests do.
func memoryHelm(t *testing.T) *SDKHelmClient {
	t.Helper()
	store := storage.Init(driver.NewMemory())
	return NewSDKHelmClient(logging.Nop()).WithConfiguration(
		func(_, namespace string) (*action.Configuration, error) {
			store.Log = func(string, ...any) {}
			return &action.Configuration{
				Releases:     store,
				KubeClient:   &kubefake.PrintingKubeClient{Out: io.Discard},
				Capabilities: chartutil.DefaultCapabilities,
				Log:          func(string, ...any) {},
			}, nil
		},
	)
}

// testChart writes a minimal chart and returns its directory.
func testChart(t *testing.T, version string) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "demo")
	if err := os.MkdirAll(filepath.Join(dir, "templates"), 0o755); err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"Chart.yaml":        "apiVersion: v2\nname: demo\nversion: " + version + "\n",
		"values.yaml":       "replicas: 1\n",
		"templates/cm.yaml": "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: {{ .Release.Name }}\ndata:\n  replicas: {{ .Values.replicas | quote }}\n",
	}
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Install, Exists, Upgrade and Uninstall drive the Helm SDK: a release is
// installed from a chart path with its values, found afterwards, upgraded
// to a new revision, and uninstalled (an absent release is not an error).
func TestSDKHelmClient_InMemory(t *testing.T) {
	ctx := context.Background()
	h := memoryHelm(t)
	rel := capi.HelmRelease{
		Name:      "demo",
		Namespace: "addons",
		Chart:     testChart(t, "0.1.0"),
		Values:    "replicas: 3\n",
		Timeout:   time.Minute,
	}
	if exists, err := h.Exists(ctx, "/kube", rel); err != nil || exists {
		t.Fatalf("before install: exists=%v err=%v", exists, err)
	}
	if err := h.Install(ctx, "/kube", rel); err != nil {
		t.Fatalf("install: %v", err)
	}
	if exists, err := h.Exists(ctx, "/kube", rel); err != nil || !exists {
		t.Fatalf("after install: exists=%v err=%v", exists, err)
	}
	cfg, _ := h.configuration("/kube", rel.Namespace)
	installed, err := action.NewGet(cfg).Run("demo")
	if err != nil {
		t.Fatal(err)
	}
	if installed.Version != 1 || installed.Config["replicas"] != float64(3) ||
		installed.Namespace != "addons" {
		t.Errorf("release = v%d %v in %s", installed.Version, installed.Config, installed.Namespace)
	}
	rel.Chart = testChart(t, "0.2.0")
	if err := h.Upgrade(ctx, "/kube", rel); err != nil {
		t.Fatalf("upgrade: %v", err)
	}
	if upgraded, err := action.NewGet(cfg).Run("demo"); err != nil || upgraded.Version != 2 ||
		upgraded.Chart.Metadata.Version != "0.2.0" {
		t.Errorf("after upgrade: %+v err=%v", upgraded, err)
	}
	if err := h.Uninstall(ctx, "/kube", rel); err != nil {
		t.Fatalf("uninstall: %v", err)
	}
	if exists, err := h.Exists(ctx, "/kube", rel); err != nil || exists {
		t.Errorf("after uninstall: exists=%v err=%v", exists, err)
	}
	if err := h.Uninstall(ctx, "/kube", rel); err != nil {
		t.Errorf("uninstalling an absent release: %v", err)
	}
}
