// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"
)

func TestClientGoKube_APIReachableAsksReadyz(t *testing.T) {
	var notReady atomic.Bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/readyz" {
			http.NotFound(w, r)
			return
		}
		if notReady.Load() {
			http.Error(w, "[-]etcd failed", http.StatusInternalServerError)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()
	kubeconfig := filepath.Join(t.TempDir(), "kubeconfig")
	if err := os.WriteFile(kubeconfig, []byte(`apiVersion: v1
kind: Config
clusters: [{name: c, cluster: {server: "`+srv.URL+`"}}]
users: [{name: u, user: {}}]
contexts: [{name: c, context: {cluster: c, user: u}}]
current-context: c
`), 0o600); err != nil {
		t.Fatal(err)
	}
	k, err := NewClientGoKube(kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := k.APIReachable(context.Background()); err != nil || !ok {
		t.Errorf("a ready API: %v %v", ok, err)
	}
	notReady.Store(true)
	if ok, err := k.APIReachable(context.Background()); err != nil || ok {
		t.Errorf("an API that is not ready: %v %v", ok, err)
	}
	srv.Close()
	if ok, err := k.APIReachable(context.Background()); err != nil || ok {
		t.Errorf("an unreachable API is not an error: %v %v", ok, err)
	}
}

func TestClientGoKube_NodeReady(t *testing.T) {
	node := func(name string, status corev1.ConditionStatus) *corev1.Node {
		return &corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			Status: corev1.NodeStatus{Conditions: []corev1.NodeCondition{
				{Type: corev1.NodeReady, Status: status},
			}},
		}
	}
	k := &ClientGoKube{cs: fake.NewClientset(node("a", corev1.ConditionFalse))}
	if ok, err := k.NodeReady(context.Background()); err != nil || ok {
		t.Errorf("no ready node: %v %v", ok, err)
	}
	k = &ClientGoKube{cs: fake.NewClientset(
		node("a", corev1.ConditionFalse),
		node("b", corev1.ConditionTrue),
	)}
	if ok, err := k.NodeReady(context.Background()); err != nil || !ok {
		t.Errorf("a ready node: %v %v", ok, err)
	}
	if _, err := NewClientGoKube("/definitely/missing/kubeconfig"); err == nil {
		t.Error("a missing kubeconfig is an error")
	}
}
