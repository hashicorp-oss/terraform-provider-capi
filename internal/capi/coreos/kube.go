// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package coreos

import (
	"context"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"
)

// Kube probes the live node's Kubernetes API with the provider's admin
// credentials.
type Kube interface {
	// APIReachable reports whether the API server answers /readyz to the
	// admin certificate, over TLS verified against the server CA: only a
	// node started with this PKI does.
	APIReachable(ctx context.Context) (bool, error)
	// NodeReady reports whether at least one node has Ready=True.
	NodeReady(ctx context.Context) (bool, error)
}

// KubeFactory builds a Kube from a kubeconfig path.
type KubeFactory func(kubeconfigPath string) (Kube, error)

// ClientGoKube implements Kube with client-go.
type ClientGoKube struct {
	rest rest.Interface
	cs   kubernetes.Interface
}

// NewClientGoKube builds a Kube from a kubeconfig file.
func NewClientGoKube(kubeconfigPath string) (Kube, error) {
	cfg, err := clientcmd.BuildConfigFromFlags("", kubeconfigPath)
	if err != nil {
		return nil, err
	}
	cfg.Timeout = 10 * time.Second
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, err
	}
	return &ClientGoKube{rest: cs.Discovery().RESTClient(), cs: cs}, nil
}

// APIReachable implements Kube. Transport and authentication errors are
// "not reachable", never errors, so callers keep polling.
func (k *ClientGoKube) APIReachable(ctx context.Context) (bool, error) {
	body, err := k.rest.Get().AbsPath("/readyz").DoRaw(ctx)
	return err == nil && string(body) == "ok", nil
}

// NodeReady implements Kube. Like APIReachable, a transport error means
// "not ready yet" rather than a failure.
func (k *ClientGoKube) NodeReady(ctx context.Context) (bool, error) {
	nodes, err := k.cs.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, nil //nolint:nilerr // not-ready, not an error; see doc comment
	}
	for _, n := range nodes.Items {
		for _, c := range n.Status.Conditions {
			if c.Type == corev1.NodeReady && c.Status == corev1.ConditionTrue {
				return true, nil
			}
		}
	}
	return false, nil
}
