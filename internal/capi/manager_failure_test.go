// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// What a failed run leaves behind, and what it tells: the bootstrap
// cluster's teardown after a failure, the Cluster it applied, the root
// credential read after the move, and the files a pivot writes.

// eventReasons lists the reasons of the operation's events.
func eventReasons(op *Operation) []string {
	var out []string
	for _, e := range op.Record().Events {
		out = append(out, e.Reason)
	}
	return out
}

// A root credential that cannot be read after the move is a failure kept
// for the resume, not "no credential": the create would otherwise finish
// with a null ref and live on the kubeconfig copied at the move.
func TestManager_CreateCluster_Pivot_RootSecretReadErrorIsResumable(t *testing.T) {
	mgr, pm := newPivotMocks()
	mgr.retryBackoff = time.Millisecond
	pm.secrets.Errors = map[string]error{
		"tinkerbell/bm-talos": errors.New("dial tcp 10.1.40.100:6443: connection refused"),
	}
	opts := pivotOptions()
	cp := &Checkpoint{}
	opts.Checkpoint = cp
	op := NewOperation()
	_, err := mgr.CreateCluster(WithOperation(context.Background(), op), opts)
	var pe *PhaseError
	if !errors.As(err, &pe) || pe.Phase != PhaseMoved ||
		!strings.Contains(err.Error(), "reading the root credential of bm") ||
		!strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v", err)
	}
	if pe.Result == nil || pe.Result.Kubeconfig == "" || len(pe.Result.ProviderSecrets) != 0 {
		t.Errorf("the partial result reaches the cluster without a credential: %+v", pe.Result)
	}
	if !cp.Done(StepMoved) || !cp.Done(StepBootstrapDeleted) || pe.Bootstrap != nil {
		t.Errorf(
			"the move and the teardown are recorded, nothing is kept: %+v %+v",
			cp,
			pe.Bootstrap,
		)
	}
	if len(pm.waiter.ReadyCalls) != 0 {
		t.Error("no readiness wait without the credential")
	}
	if n := strings.Count(
		strings.Join(pm.secrets.Calls, "\n"),
		"bm-talos",
	); n != rootSecretsAttempts {
		t.Errorf("read attempts = %d (%v), want %d", n, pm.secrets.Calls, rootSecretsAttempts)
	}
	reasons := strings.Join(eventReasons(op), ",")
	if strings.Count(reasons, "RootSecretRetry") != rootSecretsAttempts-1 {
		t.Errorf("events = %s, want a retry event per attempt but the last", reasons)
	}

	// A transient failure is absorbed by the retry; the next apply resumes
	// a kept failure on the cluster itself and reads again.
	mgr, pm = newPivotMocks()
	mgr.retryBackoff = time.Millisecond
	pm.secrets.Errors = map[string]error{"tinkerbell/bm-talos": errors.New("connection refused")}
	pm.secrets.Failures = 1
	opts = pivotOptions()
	opts.Checkpoint = cp
	result, err := mgr.CreateCluster(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if result.ProviderSecrets["bm-talos/bundle"] != "secrets-yaml" || result.Phase != PhaseReady {
		t.Errorf("result = %+v", result)
	}
	if len(pm.bootstrapper.DeleteCalls) != 0 {
		t.Error("a deleted bootstrap is not deleted again on the resume")
	}

	// Not found stays what it was: no credential, no error.
	mgr, pm = newPivotMocks()
	pm.secrets.Secrets = nil
	if _, err := mgr.CreateCluster(context.Background(), pivotOptions()); err != nil {
		t.Fatal(err)
	}
}

// The pivoted cluster's admin kubeconfig is written to a directory of its
// own and removed with the run, never left at a name-keyed path in the
// shared temp dir.
func TestManager_CreateCluster_Pivot_RemovesTheWorkloadKubeconfig(t *testing.T) {
	tmp := t.TempDir()
	t.Setenv("TMPDIR", tmp)
	mgr, _ := newPivotMocks()
	result, err := mgr.CreateCluster(context.Background(), pivotOptions())
	if err != nil {
		t.Fatal(err)
	}
	if result.Cluster.KubeconfigPath == "" ||
		!strings.HasPrefix(result.Cluster.KubeconfigPath, tmp) {
		t.Errorf("kubeconfig path = %q", result.Cluster.KubeconfigPath)
	}
	entries, err := os.ReadDir(tmp)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		t.Errorf("left in the temp dir after the run: %s", e.Name())
	}

	// The resume after the move writes and removes it the same way.
	mgr, _ = newPivotMocks()
	opts := pivotOptions()
	opts.Checkpoint = &Checkpoint{
		Steps:              []Step{StepBootstrapAddonsRemoved, StepMoved, StepBootstrapDeleted},
		WorkloadKubeconfig: workloadKubeconfig,
	}
	if _, err := mgr.CreateCluster(context.Background(), opts); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(tmp); len(entries) != 0 {
		t.Errorf("left in the temp dir after the resume: %v", entries)
	}
}

// A failure that is not kept for a resume deletes the bootstrap cluster on
// a context of its own, so an interrupted or timed-out run still powers the
// node off, and records the teardown; a teardown that fails travels with
// the error, since no state will record the bootstrap that still runs.
func TestManager_CreateCluster_FailedCleanupIsReported(t *testing.T) {
	newMgr := func(b *MockBootstrapper, i *MockInstaller) *Manager {
		return NewManager(
			WithBootstrapper(b),
			WithInstaller(i),
			WithManifestGenerator(&MockManifestGenerator{}),
			WithApplier(&MockApplier{}),
			WithWaiter(&MockWaiter{}),
			WithInfoRetriever(&MockKubeconfigRetriever{}),
			WithDescriber(&MockClusterDescriber{}),
		)
	}
	// The run's context is cancelled (an interrupt) before the providers
	// install: the teardown still gets a live context.
	ctx, cancel := context.WithCancel(WithOperation(context.Background(), NewOperation()))
	cancel()
	deleteCtxErr := errors.New("not called")
	b := &MockBootstrapper{
		DeleteFunc: func(ctx context.Context, _ *Cluster) error {
			deleteCtxErr = ctx.Err()
			if _, ok := ctx.Deadline(); !ok {
				return errors.New("the teardown must be bounded")
			}
			return nil
		},
	}
	i := &MockInstaller{
		InitFunc: func(ctx context.Context, _ *Cluster, _ InitOptions) error { return ctx.Err() },
	}
	_, err := newMgr(b, i).CreateCluster(ctx, CreateClusterOptions{
		Name:      "bm",
		Providers: dockerProviders(),
	})
	var pe *PhaseError
	if !errors.As(err, &pe) || !errors.Is(pe.Err, context.Canceled) || pe.CleanupErr != nil {
		t.Fatalf("err = %#v", err)
	}
	if deleteCtxErr != nil {
		t.Errorf("the teardown ran on a done context: %v", deleteCtxErr)
	}
	if reasons := eventReasons(OperationFrom(ctx)); !strings.Contains(
		strings.Join(reasons, ","),
		"BootstrapDeleted",
	) {
		t.Errorf("events = %v, want BootstrapDeleted", reasons)
	}

	// A teardown that fails names the bootstrap cluster in CleanupErr and
	// leaves Err the original failure.
	ctx = WithOperation(context.Background(), NewOperation())
	b = &MockBootstrapper{
		DeleteFunc: func(context.Context, *Cluster) error {
			return errors.New("power off: AMT session stale")
		},
	}
	i = &MockInstaller{
		InitFunc: func(context.Context, *Cluster, InitOptions) error { return errors.New("init failed") },
	}
	_, err = newMgr(b, i).CreateCluster(ctx, CreateClusterOptions{
		Name:      "bm",
		Providers: dockerProviders(),
	})
	if !errors.As(err, &pe) || pe.CleanupErr == nil ||
		!strings.Contains(pe.CleanupErr.Error(), "bootstrap cluster bm-bootstrap") ||
		!strings.Contains(pe.CleanupErr.Error(), "AMT session stale") ||
		!strings.Contains(pe.Err.Error(), "init failed") ||
		strings.Contains(pe.Err.Error(), "AMT") {
		t.Fatalf("err = %#v, cleanup = %v", err, pe.CleanupErr)
	}
	if reasons := eventReasons(OperationFrom(ctx)); !strings.Contains(
		strings.Join(reasons, ","),
		"BootstrapDeleteFailed",
	) {
		t.Errorf("events = %v, want BootstrapDeleteFailed", reasons)
	}

	// A failure kept for the resume deletes nothing and reports no cleanup.
	b = &MockBootstrapper{
		DeleteFunc: func(context.Context, *Cluster) error { return errors.New("unexpected") },
	}
	_, err = newMgr(b, i).CreateCluster(context.Background(), CreateClusterOptions{
		Name:                   "bm",
		Providers:              dockerProviders(),
		SelfManaged:            true,
		KeepBootstrapOnFailure: true,
	})
	if !errors.As(err, &pe) || pe.CleanupErr != nil || pe.Bootstrap == nil ||
		len(b.DeleteCalls) != 0 {
		t.Fatalf("err = %#v, deletes = %d", err, len(b.DeleteCalls))
	}
}

// A failure after the cluster objects were applied deletes the Cluster
// from the bootstrap cluster before the bootstrap itself, so Cluster API
// powers off the machines it provisioned, as an explicit destroy of an
// unpivoted cluster does. Before the manifest there is nothing to release;
// a failure kept for the resume releases nothing.
func TestManager_CreateCluster_FailureAfterTheManifestReleasesTheCluster(t *testing.T) {
	var sequence []string
	newMgr := func(keep bool) (*Manager, *MockApplier, *MockBootstrapper) {
		sequence = nil
		applier := &MockApplier{
			DeleteFunc: func(_ context.Context, c *Cluster, name, _ string) error {
				sequence = append(sequence, "delete-cluster:"+c.Name+":"+name)
				return nil
			},
		}
		bootstrapper := &MockBootstrapper{
			DeleteFunc: func(ctx context.Context, c *Cluster) error {
				sequence = append(sequence, "delete-bootstrap:"+c.Name)
				return nil
			},
		}
		waiter := &MockWaiter{
			WaitForControlPlaneFunc: func(context.Context, *Cluster, string, string, WaitOptions) error {
				return errors.New("control plane never came up")
			},
			WaitForClusterDeletedFunc: func(ctx context.Context, c *Cluster, name, _ string, _ WaitOptions) error {
				if _, ok := ctx.Deadline(); !ok {
					return errors.New("the release must be bounded")
				}
				sequence = append(sequence, "wait-deleted:"+c.Name+":"+name)
				return nil
			},
		}
		mgr := NewManager(
			WithBootstrapper(bootstrapper),
			WithInstaller(&MockInstaller{}),
			WithManifestGenerator(&MockManifestGenerator{}),
			WithApplier(applier),
			WithWaiter(waiter),
			WithInfoRetriever(&MockKubeconfigRetriever{}),
			WithDescriber(&MockClusterDescriber{}),
			WithQuiescer(&MockQuiescer{}),
		)
		_ = keep
		return mgr, applier, bootstrapper
	}
	opts := func(keep bool) CreateClusterOptions {
		return CreateClusterOptions{
			Name:                   "bm",
			Providers:              dockerProviders(),
			SelfManaged:            true,
			KeepBootstrapOnFailure: keep,
		}
	}

	mgr, _, _ := newMgr(false)
	op := NewOperation()
	_, err := mgr.CreateCluster(WithOperation(context.Background(), op), opts(false))
	if err == nil || !strings.Contains(err.Error(), "control plane never came up") {
		t.Fatalf("err = %v", err)
	}
	want := []string{
		"delete-cluster:bm-bootstrap:bm",
		"wait-deleted:bm-bootstrap:bm",
		"delete-bootstrap:bm-bootstrap",
	}
	if got := strings.Join(sequence, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("sequence:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}
	if reasons := strings.Join(
		eventReasons(op),
		",",
	); !strings.Contains(
		reasons,
		"ClusterReleased",
	) ||
		!strings.Contains(reasons, "BootstrapDeleted") {
		t.Errorf("events = %s", reasons)
	}

	// Kept for the resume: nothing is torn down.
	mgr, applier, bootstrapper := newMgr(true)
	if _, err := mgr.CreateCluster(context.Background(), opts(true)); err == nil {
		t.Fatal("expected the wait error")
	}
	if len(applier.DeleteCalls)+len(bootstrapper.DeleteCalls) != 0 {
		t.Errorf("a kept failure tears nothing down: %v", sequence)
	}

	// A release that fails is an event; the bootstrap is deleted anyway.
	mgr, applier, bootstrapper = newMgr(false)
	applier.DeleteFunc = func(context.Context, *Cluster, string, string) error {
		return errors.New("webhook unavailable")
	}
	op = NewOperation()
	if _, err := mgr.CreateCluster(
		WithOperation(context.Background(), op),
		opts(false),
	); err == nil {
		t.Fatal("expected the wait error")
	}
	if len(bootstrapper.DeleteCalls) != 1 {
		t.Error("the bootstrap is deleted even when the Cluster is not released")
	}
	if reasons := strings.Join(
		eventReasons(op),
		",",
	); !strings.Contains(
		reasons,
		"ClusterNotReleased",
	) {
		t.Errorf("events = %s", reasons)
	}

	// Before the manifest there is no Cluster to release.
	mgr, applier, bootstrapper = newMgr(false)
	mgr.installer = &MockInstaller{
		InitFunc: func(context.Context, *Cluster, InitOptions) error { return errors.New("init failed") },
	}
	if _, err := mgr.CreateCluster(context.Background(), opts(false)); err == nil {
		t.Fatal("expected the init error")
	}
	if len(applier.DeleteCalls) != 0 || len(bootstrapper.DeleteCalls) != 1 {
		t.Errorf(
			"deletes: cluster %d, bootstrap %d",
			len(applier.DeleteCalls),
			len(bootstrapper.DeleteCalls),
		)
	}
}

// A bootstrap cluster whose deletion fails after the move is kept for the
// resume at phase moved, so the next apply deletes it again instead of
// finishing with a stale kind cluster the reverse pivot would later reuse.
func TestManager_CreateCluster_Pivot_BootstrapDeleteFailureIsResumable(t *testing.T) {
	mgr, pm := newPivotMocks()
	pm.bootstrapper.DeleteFunc = func(context.Context, *Cluster) error {
		return errors.New("docker: daemon not responding")
	}
	opts := pivotOptions()
	cp := &Checkpoint{}
	opts.Checkpoint = cp
	_, err := mgr.CreateCluster(context.Background(), opts)
	var pe *PhaseError
	if !errors.As(err, &pe) || pe.Phase != PhaseMoved ||
		!strings.Contains(err.Error(), "deleting bootstrap cluster tinkerbell-bm-bootstrap") {
		t.Fatalf("err = %v", err)
	}
	if pe.Bootstrap == nil || pe.Bootstrap.Name != "tinkerbell-bm-bootstrap" || pe.Result == nil {
		t.Errorf("the bootstrap and the partial result travel with the error: %+v", pe)
	}
	if !cp.Done(StepMoved) || cp.Done(StepBootstrapDeleted) {
		t.Errorf("checkpoint = %+v", cp)
	}
	if len(pm.secrets.Calls) != 0 || len(pm.waiter.ReadyCalls) != 0 {
		t.Error("nothing after the teardown runs until it succeeds")
	}

	// The resume deletes it again and finishes.
	mgr, pm = newPivotMocks()
	opts.Checkpoint = cp
	result, err := mgr.CreateCluster(context.Background(), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(pm.bootstrapper.DeleteCalls) != 1 || !cp.Done(StepBootstrapDeleted) ||
		result.BootstrapCluster != nil {
		t.Errorf(
			"deletes = %d, checkpoint = %+v, result = %+v",
			len(pm.bootstrapper.DeleteCalls),
			cp,
			result,
		)
	}
}

// The bootstrap cluster never takes the workload cluster's Kubernetes
// version, at create or for the reverse pivot: kind has no image for every
// version a workload cluster may run.
func TestManager_BootstrapIgnoresTheWorkloadVersion(t *testing.T) {
	bootstrapper := &MockBootstrapper{}
	mgr := NewManager(
		WithBootstrapper(bootstrapper),
		WithInstaller(&MockInstaller{}),
		WithManifestGenerator(&MockManifestGenerator{}),
		WithApplier(&MockApplier{}),
		WithWaiter(&MockWaiter{}),
		WithInfoRetriever(&MockKubeconfigRetriever{}),
		WithDescriber(&MockClusterDescriber{}),
		WithMover(&MockMover{}),
		WithQuiescer(&MockQuiescer{}),
		WithSecretReader(&MockSecretReader{}),
	)
	if _, err := mgr.CreateCluster(context.Background(), CreateClusterOptions{
		Name:              "bm",
		Providers:         dockerProviders(),
		KubernetesVersion: "v1.37.0",
		SelfManaged:       true,
	}); err != nil {
		t.Fatal(err)
	}
	if len(bootstrapper.CreateCalls) != 1 || bootstrapper.CreateCalls[0].KubernetesVersion != "" {
		t.Errorf("bootstrap options = %+v", bootstrapper.CreateCalls)
	}

	bootstrapper.CreateCalls = nil
	if err := mgr.DeleteCluster(context.Background(), DeleteClusterOptions{
		Name:                 "bm",
		ManagementKubeconfig: "/tmp/workload",
		SelfManaged:          true,
		Spec: CreateClusterOptions{
			Providers:         dockerProviders(),
			KubernetesVersion: "v1.37.0",
		},
	}); err != nil {
		t.Fatal(err)
	}
	if len(bootstrapper.CreateCalls) != 1 || bootstrapper.CreateCalls[0].KubernetesVersion != "" {
		t.Errorf("reverse pivot bootstrap options = %+v", bootstrapper.CreateCalls)
	}
}

// A resumed self-managed deletion decides on its checkpoint: once the
// objects moved to the bootstrap cluster and the Cluster was deleted there,
// the workload API may be gone with its control plane, and probing it first
// blocked every later destroy with a connection error.
func TestManager_DeleteCluster_SelfManagedResumeDoesNotProbeTheWorkload(t *testing.T) {
	bootstrapper := &MockBootstrapper{
		ExistsFunc: func(_ context.Context, name string) (bool, error) { return name == "test-bootstrap", nil },
	}
	applier := &MockApplier{
		GetFunc: func(_ context.Context, c *Cluster, _, _ string) (*unstructured.Unstructured, error) {
			return nil, fmt.Errorf(
				"Get %q: dial tcp 10.1.40.100:6443: connection refused",
				c.KubeconfigPath,
			)
		},
	}
	mover := &MockMover{}
	waiter := &MockWaiter{}
	mgr := NewManager(
		WithBootstrapper(bootstrapper),
		WithApplier(applier),
		WithWaiter(waiter),
		WithMover(mover),
		WithInstaller(&MockInstaller{}),
	)
	err := mgr.DeleteCluster(context.Background(), DeleteClusterOptions{
		Name:                 "test",
		ManagementKubeconfig: "/tmp/workload",
		SelfManaged:          true,
		Checkpoint: &DeleteCheckpoint{
			MovedTo: &BootstrapRecord{Type: "kind", Name: "test-bootstrap"},
		},
	})
	if err != nil {
		t.Fatalf("the dead workload API must not block the resume: %v", err)
	}
	if len(applier.GetCalls) != 0 || len(mover.MoveCalls) != 0 {
		t.Errorf(
			"gets = %d, moves = %d: the checkpoint decides",
			len(applier.GetCalls),
			len(mover.MoveCalls),
		)
	}
	if len(bootstrapper.CreateCalls) != 1 || bootstrapper.CreateCalls[0].Name != "test-bootstrap" {
		t.Errorf("the recorded bootstrap is reconnected: %+v", bootstrapper.CreateCalls)
	}
	if len(applier.DeleteCalls) != 1 || applier.DeleteCalls[0].Cluster.Name != "test-bootstrap" ||
		len(waiter.DeletedCalls) != 1 || len(bootstrapper.DeleteCalls) != 1 {
		t.Errorf(
			"the Cluster is deleted and waited for there, then the bootstrap: %+v %d %d",
			applier.DeleteCalls,
			len(waiter.DeletedCalls),
			len(bootstrapper.DeleteCalls),
		)
	}
}

// The reverse pivot starts on a fresh bootstrap cluster: one of that name
// left by an earlier run is deleted first, not reused with its providers of
// the day.
func TestManager_DeleteCluster_SelfManagedReplacesAStaleBootstrap(t *testing.T) {
	var sequence []string
	bootstrapper := &MockBootstrapper{
		ExistsFunc: func(_ context.Context, name string) (bool, error) { return name == "test-bootstrap", nil },
		CreateFunc: func(_ context.Context, opts BootstrapOptions) (*Cluster, error) {
			sequence = append(sequence, "create:"+opts.Name)
			return &Cluster{Name: opts.Name, KubeconfigPath: "/tmp/bootstrap"}, nil
		},
		DeleteFunc: func(_ context.Context, c *Cluster) error {
			sequence = append(sequence, "delete:"+c.Name)
			return nil
		},
	}
	mgr := NewManager(
		WithBootstrapper(bootstrapper),
		WithInstaller(&MockInstaller{}),
		WithApplier(&MockApplier{}),
		WithQuiescer(&MockQuiescer{}),
		WithMover(&MockMover{}),
		WithWaiter(&MockWaiter{}),
	)
	err := mgr.DeleteCluster(context.Background(), DeleteClusterOptions{
		Name:                 "test",
		ManagementKubeconfig: "/tmp/workload",
		SelfManaged:          true,
		Spec:                 CreateClusterOptions{Providers: dockerProviders()},
	})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"delete:test-bootstrap", "create:test-bootstrap", "delete:test-bootstrap"}
	if got := strings.Join(sequence, "\n"); got != strings.Join(want, "\n") {
		t.Errorf("sequence:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
	}

	// A teardown that cannot replace it stops before anything moves.
	sequence = nil
	bootstrapper.DeleteFunc = func(context.Context, *Cluster) error { return errors.New("docker down") }
	err = mgr.DeleteCluster(context.Background(), DeleteClusterOptions{
		Name:                 "test",
		ManagementKubeconfig: "/tmp/workload",
		SelfManaged:          true,
		Spec:                 CreateClusterOptions{Providers: dockerProviders()},
	})
	if err == nil || !strings.Contains(err.Error(), "replacing the bootstrap cluster") ||
		len(sequence) != 0 {
		t.Errorf("err = %v, sequence = %v", err, sequence)
	}
}
