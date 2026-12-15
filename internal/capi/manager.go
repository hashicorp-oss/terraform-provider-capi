// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

// Package capi implements the Cluster API (CAPI) management workflow
// modeled after the EKS Anywhere patterns for bootstrap cluster lifecycle
// management, CAPI component installation, workload cluster creation,
// and management pivot operations.
//
// The core workflow follows EKS Anywhere's management/create.go task sequence:
//
//  1. Create bootstrap cluster (kind, or a disposable Kairos live node)
//  2. Install CAPI providers on bootstrap (clusterctl init) and its own
//     addon stack (a Tinkerbell on host networking)
//  3. Generate the workload cluster manifest from the configured providers
//  4. Apply the manifest to the bootstrap cluster (server-side apply)
//  5. Wait for the control plane to initialize
//  6. Retrieve workload cluster kubeconfig
//  7. (Self-managed) hand over: pause the Cluster, drain provisioning,
//     uninstall the bootstrap stack, wait for the workload's own addons
//     (CAAPH), install CAPI on the workload cluster, move management
//  8. Clean up bootstrap cluster, capture the root credential, wait for Ready
package capi

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/tinkerbell-community/terraform-provider-capi/internal/capi/logging"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/clientcmd"
)

// Manager orchestrates the full CAPI cluster lifecycle.
// It mirrors EKS Anywhere's Create workflow (management/create.go)
// by coordinating bootstrap creation, CAPI init, template apply,
// readiness waiting, management move, and bootstrap cleanup.
type Manager struct {
	bootstrapper  Bootstrapper
	installer     Installer
	operator      Installer
	generator     ManifestGenerator
	applier       Applier
	mover         Mover
	waiter        Waiter
	infoRetriever KubeconfigRetriever
	describer     ClusterDescriber
	addons        AddonInstaller
	quiescer      Quiescer
	nodeStack     NodeStack
	secrets       SecretReader
	objects       func(*Cluster) (*ObjectClient, error)
	logger        Logger
	// retryBackoff is the base wait between the attempts of a step that is
	// retried on a transient failure (the move, the root credential read),
	// doubled each attempt. Tests shorten it.
	retryBackoff time.Duration
}

// defaultRetryBackoff is the production base wait between retries.
const defaultRetryBackoff = 5 * time.Second

// Budgets for what runs on a context of its own, detached from the
// operation's cancellation, when the operation itself has failed or ended:
//
//   - bootstrapCleanupTimeout bounds a bootstrap cluster's teardown (a kind
//     delete, or a live node's media eject and power-off through its BMC);
//   - failedCreateTeardownTimeout bounds the deletion of the Cluster a failed
//     create had applied to its bootstrap, so Cluster API powers off the
//     machines it provisioned and releases their Hardware before the
//     bootstrap goes away with the objects;
//   - rootSecretsTimeout bounds the read of the root credential after the
//     move, retried rootSecretsAttempts times.
const (
	bootstrapCleanupTimeout     = 2 * time.Minute
	failedCreateTeardownTimeout = 5 * time.Minute
	rootSecretsTimeout          = 2 * time.Minute
	rootSecretsAttempts         = 3
)

// coreClusterGVK names the core Cluster kind at the version the API server
// prefers (the REST mapper fills the version in).
var coreClusterGVK = schema.GroupVersionKind{Group: "cluster.x-k8s.io", Kind: "Cluster"}

// ManagerOption is a functional option for configuring a Manager.
type ManagerOption func(*Manager)

// WithBootstrapper sets the bootstrapper implementation.
func WithBootstrapper(b Bootstrapper) ManagerOption {
	return func(m *Manager) { m.bootstrapper = b }
}

// WithInstaller sets the installer implementation.
func WithInstaller(i Installer) ManagerOption {
	return func(m *Manager) { m.installer = i }
}

// WithOperatorInstaller sets the installer used for InstallerOperator.
func WithOperatorInstaller(i Installer) ManagerOption {
	return func(m *Manager) { m.operator = i }
}

// providerInstaller is the installer that converges a running management
// cluster's providers for kind: the operator's for InstallerOperator,
// clusterctl otherwise.
func (m *Manager) providerInstaller(kind InstallerKind) Installer {
	if kind == InstallerOperator {
		return m.operator
	}
	return m.installer
}

// WithManifestGenerator sets the manifest generator implementation.
func WithManifestGenerator(g ManifestGenerator) ManagerOption {
	return func(m *Manager) { m.generator = g }
}

// WithApplier sets the applier implementation.
func WithApplier(a Applier) ManagerOption {
	return func(m *Manager) { m.applier = a }
}

// WithMover sets the mover implementation.
func WithMover(mv Mover) ManagerOption {
	return func(m *Manager) { m.mover = mv }
}

// WithWaiter sets the waiter implementation.
func WithWaiter(w Waiter) ManagerOption {
	return func(m *Manager) { m.waiter = w }
}

// WithInfoRetriever sets the kubeconfig retriever implementation.
func WithInfoRetriever(r KubeconfigRetriever) ManagerOption {
	return func(m *Manager) { m.infoRetriever = r }
}

// WithDescriber sets the cluster describer implementation.
func WithDescriber(d ClusterDescriber) ManagerOption {
	return func(m *Manager) { m.describer = d }
}

// WithAddonInstaller sets the installer for BootstrapAddons.
func WithAddonInstaller(a AddonInstaller) ManagerOption {
	return func(m *Manager) { m.addons = a }
}

// WithSecretReader sets how the root credential of a self-managed cluster
// is read after the pivot.
func WithSecretReader(s SecretReader) ManagerOption {
	return func(m *Manager) { m.secrets = s }
}

// WithQuiescer sets how the manager waits for provisioning to go idle before a move.
func WithQuiescer(q Quiescer) ManagerOption {
	return func(m *Manager) { m.quiescer = q }
}

// WithNodeStack sets how the manager waits for and stops the workloads a
// bootstrap node starts itself (BootstrapWorkloads).
func WithNodeStack(s NodeStack) ManagerOption {
	return func(m *Manager) { m.nodeStack = s }
}

// WithLogger sets where the engine logs its progress (logging.Nop by
// default; the provider passes a tflog-backed Logger).
func WithLogger(l Logger) ManagerOption {
	return func(m *Manager) {
		if l != nil {
			m.logger = l
		}
	}
}

// NewManager creates a new Manager with the given options.
// If not provided, default implementations are used.
func NewManager(opts ...ManagerOption) *Manager {
	// An empty configPath lets clusterctl fall back to its own default
	// config file resolution ($XDG_CONFIG_HOME/cluster-api or $HOME/.cluster-api).
	const configPath = ""

	infoRetriever := NewClusterctlInfoRetriever(configPath)
	applier := NewDynamicApplier()

	m := &Manager{
		bootstrapper:  NewKindBootstrapper(),
		installer:     NewClusterctlInstaller(configPath),
		operator:      NewOperatorInstaller(),
		generator:     NewManifestGenerator(NewCRDKindResolver()),
		applier:       applier,
		secrets:       applier,
		mover:         NewClusterctlMover(configPath),
		waiter:        NewDynamicWaiter(),
		infoRetriever: infoRetriever,
		describer:     infoRetriever,
		quiescer:      NewTinkerbellQuiescer(),
		nodeStack:     NewDynamicNodeStack(),
		objects: func(c *Cluster) (*ObjectClient, error) {
			return NewObjectClient(c, DefaultFieldManager)
		},
		logger:       logging.Nop(),
		retryBackoff: defaultRetryBackoff,
	}

	for _, opt := range opts {
		opt(m)
	}

	return m
}

// CreateCluster executes the full cluster creation workflow.
// This mirrors EKS Anywhere's management/create.go Run method:
//
//  1. setupAndValidateCreate
//  2. createBootStrapClusterTask
//  3. installCAPIComponentsTask
//  4. createWorkloadClusterTask (generate + apply manifest)
//  5. Wait for readiness
//  6. moveClusterManagementTask (optional, for self-managed clusters)
//  7. deleteBootstrapClusterTask
func (m *Manager) CreateCluster(
	ctx context.Context,
	opts CreateClusterOptions,
) (*ClusterResult, error) {
	m.logger.Info(ctx, fmt.Sprintf("Starting cluster creation: %s", opts.Name))

	if opts.Class == nil && opts.ClassRef == nil && opts.Infrastructure.Provider == "" {
		if _, ok := opts.Providers.Infrastructure(); !ok {
			return nil, fmt.Errorf(
				"creating cluster %s: no infrastructure provider configured",
				opts.Name,
			)
		}
	}

	// Determine the management cluster to use
	var mgmtCluster *Cluster
	var bootstrapCluster *Cluster
	needsBootstrap := opts.ManagementKubeconfig == ""

	// The workflow's progress, reported to the caller and carried by every
	// error so a failed run can be recorded and resumed; a pivot's phases
	// are events of the operation too.
	op := OperationFrom(ctx)
	phase := PhaseBootstrapping
	advance := func(p Phase) {
		phase = p
		if needsBootstrap {
			op.Eventf(EventNormal, "PhaseReached", "cluster %s reached phase %s", opts.Name, p)
			m.logger.Info(ctx, "phase reached", logging.F("phase", string(p)))
		}
		if opts.OnPhase != nil {
			opts.OnPhase(p)
		}
	}
	cp := opts.Checkpoint
	if cp == nil {
		cp = &Checkpoint{}
	}
	namespace := opts.Namespace
	if namespace == "" {
		namespace = "default"
	}
	waitOpts := opts.Wait
	if waitOpts.Timeout == 0 {
		waitOpts = DefaultWaitOptions()
	}
	// applied: the cluster objects reached the management cluster. A failure
	// that is not kept for a resume then deletes the Cluster from a bootstrap
	// cluster before deleting the bootstrap, the way an explicit destroy of an
	// unpivoted cluster does, or Cluster API's machines would stay powered on
	// with nothing recording them.
	applied := false
	fail := func(err error) (*ClusterResult, error) {
		if opts.KeepBootstrapOnFailure {
			return nil, &PhaseError{Phase: phase, Bootstrap: bootstrapCluster, Err: err}
		}
		pe := &PhaseError{Phase: phase, Err: err}
		if bootstrapCluster == nil {
			return nil, pe
		}
		if applied {
			m.releaseAppliedCluster(ctx, bootstrapCluster, opts.Name, namespace, waitOpts)
		}
		pe.CleanupErr = m.cleanupOnError(ctx, bootstrapCluster)
		return nil, pe
	}

	// A self-managed create that already moved management: the bootstrap
	// cluster holds none of the cluster's objects any more, so the run
	// continues on the cluster itself and never touches the bootstrap's
	// providers, addons or objects again.
	if needsBootstrap && opts.SelfManaged && cp.Done(StepMoved) {
		return m.resumeAfterMove(
			ctx,
			opts,
			cp,
			namespace,
			waitOpts,
			advance,
			func() Phase { return phase },
		)
	}

	// Step 1: Create or use existing management cluster
	if needsBootstrap {
		advance(PhaseBootstrapping)
		m.logger.Info(ctx, fmt.Sprintf("Creating bootstrap cluster for %s", opts.Name))
		var err error
		// The bootstrap cluster runs the CAPI providers and nothing else; its
		// Kubernetes version has no relation to the workload cluster's.
		// A resume reuses the bootstrap cluster the checkpoint recorded,
		// whatever it was named; a fresh create names it after the cluster.
		bootstrapName := BootstrapName(namespace, opts.Name)
		if cp.Bootstrap != nil && cp.Bootstrap.Name != "" {
			bootstrapName = cp.Bootstrap.Name
		}
		bootstrapCluster, err = m.bootstrapper.Create(ctx, BootstrapOptions{
			Name:            bootstrapName,
			ProviderSecrets: opts.ProviderSecrets,
		})
		if err != nil {
			// A bootstrapper that got as far as starting a node returns it
			// with the error (with the secrets it was started with): fail
			// keeps it for a resume, or deletes it, like any other.
			if bootstrapCluster != nil {
				cp.recordBootstrap(bootstrapCluster.Name)
			}
			return fail(fmt.Errorf("creating bootstrap cluster: %w", err))
		}
		cp.recordBootstrap(bootstrapCluster.Name)
		mgmtCluster = bootstrapCluster
		op.Eventf(
			EventNormal,
			"BootstrapReady",
			"bootstrap cluster %s is up",
			bootstrapCluster.Name,
		)
		m.logger.Info(ctx, fmt.Sprintf("Bootstrap cluster created: %s (kubeconfig: %s)",
			bootstrapCluster.Name,
			bootstrapCluster.KubeconfigPath),
		)
	} else {
		mgmtCluster = &Cluster{
			Name:           "management",
			KubeconfigPath: opts.ManagementKubeconfig,
		}
	}

	// Step 2: Install CAPI providers on management/bootstrap cluster.
	// All addon providers (including those with customizations) go through
	// clusterctl init. Customized addons have their component YAML modified
	// transparently via the injected RepositoryClientFactory in the installer.
	if !opts.SkipInit {
		if err := m.reconcileProviders(ctx, mgmtCluster, opts); err != nil {
			return fail(err)
		}
	}

	pivot := opts.SelfManaged && needsBootstrap

	// Step 2b: the bootstrap cluster's own stack (a Tinkerbell on host
	// networking), installed here or started by the node itself, and stopped
	// again before management moves away. A resume after the handover
	// stopped it must neither bring it back nor wait for it: the workload's
	// Tinkerbell already answers DHCP.
	if needsBootstrap && !cp.Done(StepBootstrapAddonsRemoved) {
		if err := m.installAddons(ctx, mgmtCluster, opts.BootstrapAddons); err != nil {
			return fail(fmt.Errorf("installing bootstrap addons: %w", err))
		}
		if len(opts.BootstrapWorkloads) > 0 {
			m.logger.Debug(
				ctx,
				fmt.Sprintf("Waiting for the workloads %s starts itself", mgmtCluster.Name),
			)
			wait := op.StartWait("workloads on "+mgmtCluster.Name, "Ready")
			err := m.nodeStack.WaitReady(ctx, mgmtCluster, opts.BootstrapWorkloads, waitOpts)
			wait.Done(err)
			if err != nil {
				return fail(fmt.Errorf("waiting for the bootstrap node's workloads: %w", err))
			}
		}
	}
	advance(PhaseInitialized)

	// Step 3: Generate the cluster manifest from the installed provider CRDs
	m.logger.Debug(ctx, fmt.Sprintf("Generating cluster manifest for %s", opts.Name))

	genOpts, err := m.renderOptions(ctx, mgmtCluster, opts, namespace)
	if err != nil {
		return fail(fmt.Errorf("rendering the stack: %w", err))
	}
	generated, err := m.generator.Render(ctx, mgmtCluster, genOpts)
	if err != nil {
		return fail(fmt.Errorf("generating cluster manifest: %w", err))
	}
	// The live class's worker classes no pool has claimed stay (B1); the
	// placeholder goes once the class has another worker class.
	if err := m.keepWorkerEntries(ctx, mgmtCluster, generated); err != nil {
		return fail(fmt.Errorf("keeping the class's worker classes: %w", err))
	}

	// Step 4a: the Tinkerbell inventory (Hardware, rufio Machine, BMC Secret)
	// and the caller's management manifests, so CAPT has hardware to claim
	// and IPAM pools exist before the first Machine is created.
	var preManifests [][]byte
	if inventory, err := inventoryManifest(opts, namespace, false); err != nil {
		return fail(fmt.Errorf("rendering inventory: %w", err))
	} else if inventory != nil {
		preManifests = append(preManifests, inventory)
	}
	preManifests = append(preManifests, opts.ManagementManifests...)
	// The stack's own objects and the control plane's machines: only the
	// seed's before a pivot moves management, so each MAC has one DHCP
	// responder; the others' after the move.
	stackObjects, err := m.stackObjectManifests(ctx, mgmtCluster, opts, opts.Stack, namespace)
	if err != nil {
		return fail(fmt.Errorf("rendering the stack's objects: %w", err))
	}
	preManifests = append(preManifests, stackObjects...)
	machines, err := m.machineManifests(
		ctx, mgmtCluster, opts, opts.Machines, namespace, seedFirst(opts, pivot), true,
	)
	if err != nil {
		return fail(fmt.Errorf("rendering the control plane's machines: %w", err))
	}
	preManifests = append(preManifests, machines...)
	for i, pre := range preManifests {
		if len(pre) == 0 {
			continue
		}
		if err := m.applier.Apply(ctx, mgmtCluster, pre); err != nil {
			return fail(fmt.Errorf("applying pre-template manifest %d: %w", i, err))
		}
		if err := m.takeOverApplied(ctx, mgmtCluster, opts.TakeOver, pre); err != nil {
			return fail(fmt.Errorf("pre-template manifest %d: %w", i, err))
		}
	}
	if err := m.applyCredentials(
		ctx, mgmtCluster, opts.Machines, namespace, seedFirst(opts, pivot),
	); err != nil {
		return fail(err)
	}

	// Step 4: Apply the manifest to the management cluster
	m.logger.Info(ctx, fmt.Sprintf("Applying cluster manifest for %s", opts.Name))
	if err := m.applier.Apply(ctx, mgmtCluster, generated.Manifest); err != nil {
		return fail(fmt.Errorf("applying cluster manifest: %w", err))
	}
	applied = true
	if err := m.takeOverApplied(ctx, mgmtCluster, opts.TakeOver, generated.Manifest); err != nil {
		return fail(fmt.Errorf("cluster manifest: %w", err))
	}
	// What the last run applied and this one no longer lists goes, once
	// the cluster objects that may have referred to it are applied. On a
	// cluster that manages itself the inventory is compared as it stands
	// after the pivot, bootstrap machine included.
	if len(opts.PreviousManagementManifests) > 0 || opts.PreviousStack != nil ||
		len(opts.PreviousMachines) > 0 {
		current := append([][]byte{}, opts.ManagementManifests...)
		current = append(current, stackObjects...)
		all, err := m.machineManifests(
			ctx, mgmtCluster, opts, opts.Machines, namespace, nil, false,
		)
		if err != nil {
			return fail(fmt.Errorf("rendering the control plane's machines: %w", err))
		}
		current = append(current, all...)
		previous := append([][]byte{}, opts.PreviousManagementManifests...)
		prevStack, err := m.stackObjectManifests(
			ctx, mgmtCluster, opts, opts.PreviousStack, namespace,
		)
		if err != nil {
			return fail(fmt.Errorf("rendering the previous stack's objects: %w", err))
		}
		previous = append(previous, prevStack...)
		prevMachines, err := m.machineManifests(
			ctx, mgmtCluster, opts, opts.PreviousMachines, namespace, nil, false,
		)
		if err != nil {
			return fail(fmt.Errorf("rendering the previous machines: %w", err))
		}
		previous = append(previous, prevMachines...)
		if inventory, err := inventoryManifest(
			opts,
			namespace,
			opts.ManagementKubeconfig != "",
		); err != nil {
			return fail(fmt.Errorf("rendering inventory: %w", err))
		} else if inventory != nil {
			current = append([][]byte{inventory}, current...)
		}
		if err := m.pruneManagementObjects(
			ctx,
			mgmtCluster,
			previous,
			current,
		); err != nil {
			return fail(fmt.Errorf("pruning management manifests: %w", err))
		}
	}

	result := &ClusterResult{
		Cluster: &Cluster{
			Name:      opts.Name,
			Namespace: namespace,
		},
		BootstrapCluster: bootstrapCluster,
		Templates:        generated.Templates,
		Kinds:            generated.Kinds,
	}
	// Surface any provider-specific secrets the bootstrapper generated (e.g. the
	// Talos machine-secrets bundle) so the caller can persist them in state.
	if bootstrapCluster != nil && len(bootstrapCluster.ProviderSecrets) > 0 {
		result.ProviderSecrets = bootstrapCluster.ProviderSecrets
	}

	// Step 5: Wait for cluster readiness. A pivot only waits for the control
	// plane to initialize here (phase one); full readiness is waited for on
	// the new management cluster after the move (phase two), because machines
	// that need the bootstrap node's hardware only complete then.
	switch {
	case pivot:
		m.logger.Info(
			ctx,
			fmt.Sprintf("Waiting for cluster %s control plane to initialize", opts.Name),
		)
		wait := op.StartWait(
			"Cluster "+ObjectKey(namespace, opts.Name),
			controlPlaneInitializedCondition,
		)
		err := m.waiter.WaitForControlPlane(ctx, mgmtCluster, opts.Name, namespace, waitOpts)
		wait.Done(err)
		if err != nil {
			return fail(fmt.Errorf("waiting for control plane: %w", err))
		}
		advance(PhaseControlPlaneInitialized)
	case opts.WaitForReady:
		m.logger.Info(ctx, fmt.Sprintf("Waiting for cluster %s to become ready", opts.Name))
		if err := m.waitClusterReady(ctx, mgmtCluster, opts.Name, namespace, waitOpts); err != nil {
			return fail(fmt.Errorf("waiting for cluster readiness: %w", err))
		}
		m.logger.Info(ctx, fmt.Sprintf("Cluster %s is ready", opts.Name))
	}

	// Step 6: Retrieve workload cluster kubeconfig
	m.logger.Debug(ctx, fmt.Sprintf("Retrieving kubeconfig for %s", opts.Name))
	kubeconfig, err := m.infoRetriever.GetKubeconfig(ctx, mgmtCluster, opts.Name, namespace)
	if err != nil {
		m.logger.Warn(ctx, fmt.Sprintf("could not retrieve kubeconfig: %v", err))
	} else {
		result.Kubeconfig = kubeconfig
		result.Endpoint, result.CACertificate = kubeconfigEndpoint(kubeconfig)
	}

	// Step 7: Self-managed pivot. This mirrors EKS Anywhere's
	// moveClusterManagementTask, with a handover of the provisioning engine
	// in between so at most one Tinkerbell answers DHCP at any time.
	if pivot {
		if kubeconfig == "" {
			return fail(
				fmt.Errorf("pivoting CAPI management: no kubeconfig for cluster %s", opts.Name),
			)
		}
		m.logger.Info(
			ctx,
			fmt.Sprintf("Pivoting CAPI management to workload cluster %s", opts.Name),
		)

		workloadKubeconfigPath, cleanup, err := writeWorkloadKubeconfig(opts.Name, kubeconfig)
		if err != nil {
			return fail(err)
		}
		defer cleanup()
		workloadCluster := &Cluster{
			Name:           opts.Name,
			KubeconfigPath: workloadKubeconfigPath,
			Namespace:      namespace,
		}

		// 7a–7d: the handover. Pause the Cluster so CAPT starts no further
		// Machines, let in-flight Workflows finish, take the bootstrap
		// Tinkerbell down, and wait for the workload's own addons (CAAPH
		// installs them once the control plane is initialized) so its
		// Tinkerbell is up before anything else needs provisioning.
		if err := m.handOver(
			ctx,
			mgmtCluster,
			workloadCluster,
			opts,
			cp,
			namespace,
			waitOpts,
			advance,
		); err != nil {
			return fail(err)
		}

		// 7e: CAPI providers on the workload cluster, then the move. EKS
		// Anywhere applies retry policy here to absorb transient faults.
		// clusterctl resumes the Cluster on the target.
		// The same releases the bootstrap resolved: an entry without a
		// version is pinned to what the bootstrap installed, so the two
		// inits cannot resolve different "latest" releases.
		initOpts := InitOptions{
			Providers: m.pinnedToInstalled(ctx, mgmtCluster, opts.Providers),
			Variables: initVariables(opts),
		}
		if err := m.installer.Init(ctx, workloadCluster, initOpts); err != nil {
			return fail(fmt.Errorf("installing CAPI on workload cluster for pivot: %w", err))
		}
		op.Eventf(
			EventNormal,
			"ProvidersInstalled",
			"CAPI providers %s installed on cluster %s for the move",
			providerList(opts.Providers.Keys()),
			workloadCluster.Name,
		)
		if err := m.moveWithRetry(
			ctx,
			mgmtCluster,
			workloadCluster,
			opts.Name,
			MoveOptions{Namespace: namespace},
		); err != nil {
			return fail(fmt.Errorf("moving CAPI management: %w", err))
		}
		// The point of no return: the objects live on the cluster now. Record
		// it with what reaches the cluster before anything else can fail.
		cp.Mark(StepMoved)
		cp.WorkloadKubeconfig = kubeconfig
		advance(PhaseMoved)

		if err := m.finishPivot(
			ctx,
			opts,
			cp,
			namespace,
			waitOpts,
			bootstrapCluster,
			workloadCluster,
			result,
			advance,
			func() Phase { return phase },
		); err != nil {
			return nil, err
		}
		mgmtCluster = workloadCluster
	}

	return m.complete(ctx, mgmtCluster, opts, namespace, result, advance), nil
}

// resumeAfterMove continues a self-managed create whose clusterctl move
// already finished: on the cluster itself, through the kubeconfig the
// checkpoint recorded at the move.
func (m *Manager) resumeAfterMove(
	ctx context.Context,
	opts CreateClusterOptions,
	cp *Checkpoint,
	namespace string,
	waitOpts WaitOptions,
	advance func(Phase),
	phase func() Phase,
) (*ClusterResult, error) {
	advance(PhaseMoved)
	if cp.WorkloadKubeconfig == "" {
		return nil, &PhaseError{
			Phase: phase(),
			Err: fmt.Errorf(
				"resuming cluster %s after the move: the checkpoint records no kubeconfig for it",
				opts.Name,
			),
		}
	}
	m.logger.Info(
		ctx,
		fmt.Sprintf("Resuming cluster %s on itself: management already moved there", opts.Name),
	)
	path, cleanup, err := writeWorkloadKubeconfig(opts.Name, cp.WorkloadKubeconfig)
	if err != nil {
		return nil, &PhaseError{Phase: phase(), Err: err}
	}
	defer cleanup()
	workload := &Cluster{Name: opts.Name, KubeconfigPath: path, Namespace: namespace}
	var bootstrap *Cluster
	if !cp.Done(StepBootstrapDeleted) && cp.Bootstrap != nil && cp.Bootstrap.Name != "" {
		bootstrap = &Cluster{Name: cp.Bootstrap.Name, ProviderSecrets: opts.ProviderSecrets}
	}
	result := &ClusterResult{
		Cluster:          &Cluster{Name: opts.Name, Namespace: namespace},
		BootstrapCluster: bootstrap,
		Kubeconfig:       cp.WorkloadKubeconfig,
	}
	result.Endpoint, result.CACertificate = kubeconfigEndpoint(cp.WorkloadKubeconfig)
	if err := m.finishPivot(
		ctx,
		opts,
		cp,
		namespace,
		waitOpts,
		bootstrap,
		workload,
		result,
		advance,
		phase,
	); err != nil {
		return nil, err
	}
	return m.complete(ctx, workload, opts, namespace, result, advance), nil
}

// finishPivot is what follows the move: the inventory and management
// manifests the move does not carry, the bootstrap cluster's teardown, the
// root credential, and full readiness on the cluster. Every step is safe to
// repeat except the teardown, which the checkpoint records. A failure keeps
// the bootstrap cluster (it holds nothing any more) and returns what the run
// has so far, so a resume can connect to the cluster.
func (m *Manager) finishPivot(
	ctx context.Context,
	opts CreateClusterOptions,
	cp *Checkpoint,
	namespace string,
	waitOpts WaitOptions,
	bootstrap, workload *Cluster,
	result *ClusterResult,
	advance func(Phase),
	phase func() Phase,
) error {
	failed := func(err error) error {
		return &PhaseError{Phase: phase(), Bootstrap: bootstrap, Result: result, Err: err}
	}

	// 7f: what the move does not carry: the inventory (now including the
	// bootstrap machine as a normal netboot target; clusterctl moves
	// Hardware and rufio Machines but not their BMC Secrets) and the
	// caller's management manifests.
	var post [][]byte
	if inventory, err := inventoryManifest(opts, namespace, true); err != nil {
		return failed(fmt.Errorf("rendering inventory for the workload cluster: %w", err))
	} else if inventory != nil {
		post = append(post, inventory)
	}
	post = append(post, opts.ManagementManifests...)
	// The stack's objects and every machine, the seed's included: the move
	// carries Hardware but not BMC Secrets, and the others were held back.
	stackObjects, err := m.stackObjectManifests(ctx, workload, opts, opts.Stack, namespace)
	if err != nil {
		return failed(fmt.Errorf("rendering the stack's objects: %w", err))
	}
	post = append(post, stackObjects...)
	machines, err := m.machineManifests(ctx, workload, opts, opts.Machines, namespace, nil, true)
	if err != nil {
		return failed(fmt.Errorf("rendering the control plane's machines: %w", err))
	}
	post = append(post, machines...)
	for i, manifest := range post {
		if err := m.applier.Apply(ctx, workload, manifest); err != nil {
			return failed(
				fmt.Errorf("applying post-move manifest %d to the workload cluster: %w", i, err),
			)
		}
	}
	if err := m.applyCredentials(ctx, workload, opts.Machines, namespace, nil); err != nil {
		return failed(err)
	}

	result.Cluster.KubeconfigPath = workload.KubeconfigPath
	m.logger.Info(ctx, fmt.Sprintf("CAPI management pivoted to %s", opts.Name))

	// Step 8: Clean up the bootstrap cluster; its provisioning stack goes
	// with it. Once done it is never attempted again: a Kairos bootstrap
	// node is provisioned as a cluster member from here on. A failure is
	// kept for the resume (the phase is moved): the workload cluster runs,
	// and the next apply deletes the bootstrap again instead of leaving a
	// stale kind cluster, with its providers of the day, for the reverse
	// pivot to find by name.
	if bootstrap != nil && !cp.Done(StepBootstrapDeleted) {
		if err := m.deleteBootstrap(ctx, bootstrap); err != nil {
			return failed(fmt.Errorf("%w after the move (a resume retries)", err))
		}
		cp.Mark(StepBootstrapDeleted)
		bootstrap = nil
		result.BootstrapCluster = nil
	}

	// Step 8b: the root credential of a cluster that now manages itself:
	// the secrets bundle its providers generated, which is all a later
	// run needs to derive a kubeconfig when nothing else holds one. A read
	// that fails (the API server was reachable moments ago for the
	// manifests; the bootstrap teardown is all that sat in between) is a
	// failure kept for the resume, never "no credential": nothing reads it
	// again once the create finishes.
	secrets, err := m.readRootSecrets(ctx, workload, opts.Name, namespace)
	if err != nil {
		return failed(fmt.Errorf("reading the root credential of %s: %w", opts.Name, err))
	}
	if len(secrets) > 0 {
		result.ProviderSecrets = secrets
	}
	advance(PhasePivoted)

	// Phase two: full readiness on the new management cluster. A failure
	// here resumes against the cluster itself.
	if opts.WaitForReady {
		m.logger.Info(ctx, fmt.Sprintf("Waiting for cluster %s to become ready", opts.Name))
		if err := m.waitClusterReady(ctx, workload, opts.Name, namespace, waitOpts); err != nil {
			return failed(fmt.Errorf("waiting for cluster readiness after the pivot: %w", err))
		}
		m.logger.Info(ctx, fmt.Sprintf("Cluster %s is ready", opts.Name))
	}
	return nil
}

// waitClusterReady is the waiter's WaitForClusterReady, recorded in the
// context's Operation with the conditions it waits for.
func (m *Manager) waitClusterReady(
	ctx context.Context,
	cluster *Cluster,
	name, namespace string,
	opts WaitOptions,
) error {
	conditions := opts.Conditions
	if len(conditions) == 0 {
		conditions = []string{strings.Join(clusterReadyConditions, " or ")}
	}
	wait := OperationFrom(ctx).StartWait("Cluster "+ObjectKey(namespace, name), conditions...)
	err := m.waiter.WaitForClusterReady(ctx, cluster, name, namespace, opts)
	wait.Done(err)
	return err
}

// complete describes the cluster and reads its conditions on the cluster
// that now manages it, and finishes the workflow.
func (m *Manager) complete(
	ctx context.Context,
	mgmtCluster *Cluster,
	opts CreateClusterOptions,
	namespace string,
	result *ClusterResult,
	advance func(Phase),
) *ClusterResult {
	// Step 9: Get cluster description and conditions
	description, err := m.describer.Describe(ctx, mgmtCluster, opts.Name, namespace)
	if err != nil {
		m.logger.Warn(ctx, fmt.Sprintf("could not describe cluster: %v", err))
	} else {
		result.ClusterDescription = description
	}
	if obj, err := m.applier.Get(ctx, mgmtCluster, opts.Name, namespace); err == nil {
		result.Conditions = ClusterConditions(obj)
	}

	advance(PhaseReady)
	result.Phase = PhaseReady
	m.logger.Info(ctx, fmt.Sprintf("Cluster %s creation completed successfully", opts.Name))
	return result
}

// reconcileProviders converges a management cluster on the configured
// providers: clusterctl init for what is missing (and for pinned versions
// that differ from the installed ones), clusterctl upgrade apply for the
// entries whose settings changed, clusterctl delete for the entries dropped
// from the configuration.
func (m *Manager) reconcileProviders(
	ctx context.Context,
	mgmtCluster *Cluster,
	opts CreateClusterOptions,
) error {
	m.logger.Info(ctx, fmt.Sprintf("Installing CAPI providers on %s", mgmtCluster.Name))
	variables := initVariables(opts)
	installer := m.providerInstaller(opts.ProviderInstaller)
	how := "clusterctl"
	if opts.ProviderInstaller == InstallerOperator {
		how = "Cluster API Operator"
	}
	if err := installer.Init(
		ctx,
		mgmtCluster,
		InitOptions{
			Providers:  opts.Providers,
			Variables:  variables,
			NoDefaults: opts.InitNoDefaults,
		},
	); err != nil {
		return fmt.Errorf("installing CAPI providers: %w", err)
	}
	m.logger.Info(ctx, fmt.Sprintf("CAPI providers installed on %s", mgmtCluster.Name))
	op := OperationFrom(ctx)
	if keys := opts.Providers.Keys(); len(keys) > 0 {
		op.Eventf(
			EventNormal,
			"ProvidersInstalled",
			"%s init on %s for %s",
			how,
			mgmtCluster.Name,
			providerList(keys),
		)
	}

	if len(opts.UpgradeProviders) > 0 {
		m.logger.Info(ctx, fmt.Sprintf("Upgrading CAPI providers %v on %s",
			opts.UpgradeProviders,
			mgmtCluster.Name),
		)
		up := UpgradeOptions{
			Providers: opts.Providers,
			Targets:   opts.UpgradeProviders,
			Variables: variables,
		}
		if err := installer.Upgrade(ctx, mgmtCluster, up); err != nil {
			return fmt.Errorf("upgrading CAPI providers: %w", err)
		}
		op.Eventf(
			EventNormal,
			"ProvidersUpgraded",
			"%s upgrade on %s for %s",
			how,
			mgmtCluster.Name,
			providerList(opts.UpgradeProviders),
		)
	}
	if !opts.RemovedProviders.Empty() {
		m.logger.Info(ctx, fmt.Sprintf("Deleting CAPI providers %v from %s",
			opts.RemovedProviders.Keys(),
			mgmtCluster.Name),
		)
		if err := installer.Uninstall(
			ctx,
			mgmtCluster,
			UninstallOptions{Providers: opts.RemovedProviders},
		); err != nil {
			return fmt.Errorf("deleting CAPI providers: %w", err)
		}
		op.Eventf(
			EventNormal,
			"ProvidersRemoved",
			"%s delete on %s for %s",
			how,
			mgmtCluster.Name,
			providerList(opts.RemovedProviders.Keys()),
		)
	}
	return nil
}

// DeleteCluster deletes a CAPI cluster and optionally its bootstrap cluster.
// This mirrors EKS Anywhere's delete workflow: the Cluster object is deleted
// and waited for, so every machine and its infrastructure is released before
// anything that manages them goes away. A self-managed cluster first hands
// management to a fresh bootstrap cluster, the reverse of the create pivot,
// because deleting it from inside would power off its own controllers.
func (m *Manager) DeleteCluster(ctx context.Context, opts DeleteClusterOptions) error {
	m.logger.Info(ctx, fmt.Sprintf("Deleting cluster %s", opts.Name))

	namespace := opts.Namespace
	if namespace == "" {
		namespace = "default"
	}

	if opts.ManagementKubeconfig == "" {
		return fmt.Errorf("management kubeconfig is required for cluster deletion")
	}

	waitOpts := opts.Wait
	if waitOpts.Timeout == 0 {
		waitOpts = DefaultWaitOptions()
	}

	if opts.SelfManaged {
		if err := m.deleteSelfManaged(ctx, opts, namespace, waitOpts); err != nil {
			return err
		}
	} else {
		mgmtCluster := &Cluster{Name: "management", KubeconfigPath: opts.ManagementKubeconfig}
		if err := m.deleteClusterObject(
			ctx,
			mgmtCluster,
			opts.Name,
			namespace,
			waitOpts,
		); err != nil {
			return err
		}
		if err := m.deleteManifestObjects(ctx, mgmtCluster, opts.ManagementManifests); err != nil {
			return fmt.Errorf("deleting management manifests: %w", err)
		}
		// The objects the stack rendered beside its templates (the install
		// Task, the CNI's proxy, a range's pool). The machines' Hardware
		// stays: it is inventory, released by the cluster's deletion.
		stackObjects, err := m.stackObjectManifests(
			ctx, mgmtCluster, opts.Spec, opts.Spec.Stack, namespace,
		)
		if err != nil {
			return fmt.Errorf("rendering the stack's objects: %w", err)
		}
		if err := m.deleteManifestObjects(ctx, mgmtCluster, stackObjects); err != nil {
			return fmt.Errorf("deleting the stack's objects: %w", err)
		}
		if !opts.UninstallSet.Empty() {
			m.logger.Info(ctx, fmt.Sprintf("Deleting CAPI providers %v from %s",
				opts.UninstallSet.Keys(),
				mgmtCluster.Name),
			)
			if err := m.providerInstaller(opts.ProviderInstaller).Uninstall(
				ctx,
				mgmtCluster,
				UninstallOptions{Providers: opts.UninstallSet},
			); err != nil {
				return fmt.Errorf("deleting CAPI providers: %w", err)
			}
		}
	}

	// Optionally delete the bootstrap cluster
	if opts.DeleteBootstrap && opts.BootstrapName != "" {
		bootstrapCluster := &Cluster{
			Name:            opts.BootstrapName,
			ProviderSecrets: opts.ProviderSecrets,
		}
		// Logged by deleteBootstrap; the cluster itself is gone.
		_ = m.deleteBootstrap(ctx, bootstrapCluster)
	}

	m.logger.Info(ctx, fmt.Sprintf("Cluster %s deleted", opts.Name))
	return nil
}

// deleteClusterObject deletes the Cluster object and waits for it to
// disappear. A cluster that is already gone is not an error.
func (m *Manager) deleteClusterObject(
	ctx context.Context,
	mgmtCluster *Cluster,
	name, namespace string,
	waitOpts WaitOptions,
) error {
	err := m.applier.Delete(ctx, mgmtCluster, name, namespace)
	if errors.Is(err, ErrClusterNotFound) {
		m.logger.Debug(ctx, fmt.Sprintf("Cluster %s/%s is already gone", namespace, name))
		return nil
	}
	if err != nil {
		return fmt.Errorf("deleting cluster %s: %w", name, err)
	}
	m.logger.Info(ctx, fmt.Sprintf("Waiting for cluster %s to be deleted", name))
	if err := m.waiter.WaitForClusterDeleted(
		ctx,
		mgmtCluster,
		name,
		namespace,
		waitOpts,
	); err != nil {
		return fmt.Errorf("waiting for cluster %s to be deleted: %w", name, err)
	}
	return nil
}

// deleteSelfManaged deletes a cluster that manages itself: a bootstrap
// cluster is created and initialised like at create time (providers, the
// bootstrap addons so rufio can power the machines off, inventory and
// management manifests), management is moved to it once the Cluster is
// paused and nothing is mid-provision, the Cluster object is deleted there
// and waited for, and the bootstrap cluster is torn down. A failure after
// the move started leaves the bootstrap cluster in place, since it may hold
// the only copy of the management objects; the next deletion resumes from
// it, decided on the checkpoint alone: deleting the Cluster there tears the
// control plane down, so the workload API the first attempt reached may not
// answer any more.
func (m *Manager) deleteSelfManaged(
	ctx context.Context,
	opts DeleteClusterOptions,
	namespace string,
	waitOpts WaitOptions,
) error {
	workload := &Cluster{
		Name:           opts.Name,
		KubeconfigPath: opts.ManagementKubeconfig,
		Namespace:      namespace,
	}
	bootstrapName := BootstrapName(namespace, opts.Name)
	if opts.Checkpoint != nil && opts.Checkpoint.MovedTo != nil &&
		opts.Checkpoint.MovedTo.Name != "" {
		return m.resumeDeleteFromBootstrap(
			ctx,
			opts,
			namespace,
			waitOpts,
			opts.Checkpoint.MovedTo.Name,
			true,
		)
	}
	if _, err := m.applier.Get(ctx, workload, opts.Name, namespace); err != nil {
		if !errors.Is(err, ErrClusterNotFound) {
			return fmt.Errorf("reading cluster %s before deletion: %w", opts.Name, err)
		}
		// Gone from the workload cluster: deleted out of band, or moved by
		// an earlier deletion whose checkpoint was not saved.
		return m.resumeDeleteFromBootstrap(ctx, opts, namespace, waitOpts, bootstrapName, false)
	}

	// The reverse pivot starts on a fresh bootstrap cluster: one of that name
	// left by an earlier run (a destroy that failed before its move, a create
	// whose teardown failed) holds nothing the workload cluster does not, and
	// carries the providers of its day.
	exists, err := m.bootstrapper.Exists(ctx, bootstrapName)
	if err != nil {
		return fmt.Errorf("checking for an earlier bootstrap cluster %s: %w", bootstrapName, err)
	}
	if exists {
		m.logger.Info(
			ctx,
			fmt.Sprintf(
				"Replacing bootstrap cluster %s left by an earlier run before the reverse pivot",
				bootstrapName,
			),
		)
		stale := &Cluster{Name: bootstrapName, ProviderSecrets: opts.ProviderSecrets}
		if err := m.deleteBootstrap(ctx, stale); err != nil {
			return fmt.Errorf("replacing the bootstrap cluster of an earlier run: %w", err)
		}
	}
	m.logger.Info(
		ctx,
		fmt.Sprintf("Creating bootstrap cluster to take over management of %s for deletion",
			opts.Name),
	)
	bootstrap, err := m.bootstrapper.Create(ctx, BootstrapOptions{
		Name:            bootstrapName,
		ProviderSecrets: opts.ProviderSecrets,
	})
	if err != nil {
		return fmt.Errorf("creating bootstrap cluster for deletion: %w", err)
	}
	spec := opts.Spec
	spec.Name = opts.Name
	spec.Namespace = namespace
	prepare := func() error {
		if err := m.installer.Init(
			ctx,
			bootstrap,
			InitOptions{Providers: spec.Providers, Variables: initVariables(spec)},
		); err != nil {
			return fmt.Errorf("installing CAPI providers on the bootstrap cluster: %w", err)
		}
		if err := m.installAddons(ctx, bootstrap, spec.BootstrapAddons); err != nil {
			return fmt.Errorf("installing bootstrap addons on the bootstrap cluster: %w", err)
		}
		var manifests [][]byte
		if inventory, err := inventoryManifest(spec, namespace, true); err != nil {
			return fmt.Errorf("rendering inventory: %w", err)
		} else if inventory != nil {
			manifests = append(manifests, inventory)
		}
		manifests = append(manifests, spec.ManagementManifests...)
		machines, err := m.machineManifests(
			ctx, bootstrap, spec, spec.Machines, namespace, nil, true,
		)
		if err != nil {
			return fmt.Errorf("rendering the control plane's machines: %w", err)
		}
		manifests = append(manifests, machines...)
		for i, manifest := range manifests {
			if len(manifest) == 0 {
				continue
			}
			if err := m.applier.Apply(ctx, bootstrap, manifest); err != nil {
				return fmt.Errorf(
					"applying management manifest %d to the bootstrap cluster: %w",
					i,
					err,
				)
			}
		}
		if err := m.applyCredentials(ctx, bootstrap, spec.Machines, namespace, nil); err != nil {
			return err
		}
		if err := m.applier.Pause(ctx, workload, opts.Name, namespace); err != nil {
			return fmt.Errorf("pausing cluster %s before the move: %w", opts.Name, err)
		}
		if err := m.quiescer.WaitForQuiescence(ctx, workload, namespace, waitOpts); err != nil {
			return fmt.Errorf("waiting for provisioning to go idle before the move: %w", err)
		}
		return nil
	}
	if err := prepare(); err != nil {
		if cerr := m.cleanupOnError(ctx, bootstrap); cerr != nil {
			return fmt.Errorf("%w (%v)", err, cerr)
		}
		return err
	}

	m.logger.Info(ctx, fmt.Sprintf("Moving CAPI management of %s to %s", opts.Name, bootstrap.Name))
	if err := m.moveWithRetry(
		ctx,
		workload,
		bootstrap,
		opts.Name,
		MoveOptions{Namespace: namespace},
	); err != nil {
		return fmt.Errorf(
			"moving CAPI management to %s (left in place for recovery): %w",
			bootstrap.Name,
			err,
		)
	}
	// From here the bootstrap cluster holds the only copy of the objects.
	if opts.Checkpoint != nil {
		if opts.Checkpoint.MovedTo == nil {
			opts.Checkpoint.MovedTo = &BootstrapRecord{}
		}
		opts.Checkpoint.MovedTo.Name = bootstrap.Name
	}
	if err := m.deleteClusterObject(ctx, bootstrap, opts.Name, namespace, waitOpts); err != nil {
		return fmt.Errorf(
			"%w (bootstrap cluster %s left in place for recovery)",
			err,
			bootstrap.Name,
		)
	}

	// The cluster itself is gone: a bootstrap that stays is reported, not a
	// failed destroy.
	if err := m.deleteBootstrap(ctx, bootstrap); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrBootstrapLeft, bootstrap.Name, err)
	}
	return nil
}

// resumeDeleteFromBootstrap finishes a self-managed deletion whose objects
// are on a bootstrap cluster: one an earlier deletion moved them to
// (recorded, so a missing bootstrap means the objects are lost with it) or,
// with nothing recorded and the Cluster gone from the workload cluster, one
// that may have outlived an earlier deletion (a missing bootstrap then means
// there is nothing left to delete). The bootstrap is reconnected, the
// Cluster deleted there and waited for, and the bootstrap torn down.
func (m *Manager) resumeDeleteFromBootstrap(
	ctx context.Context,
	opts DeleteClusterOptions,
	namespace string,
	waitOpts WaitOptions,
	bootstrapName string,
	recorded bool,
) error {
	exists, err := m.bootstrapper.Exists(ctx, bootstrapName)
	if err != nil {
		return fmt.Errorf(
			"checking for a bootstrap cluster left by an earlier deletion of %s: %w",
			opts.Name,
			err,
		)
	}
	if !exists {
		if recorded {
			// An earlier deletion moved the objects there: they are lost
			// with it, and the machines may still be provisioned.
			return fmt.Errorf(
				"an earlier deletion of %s moved its CAPI objects to bootstrap cluster %s, which no longer exists: the machines may still be provisioned and powered on; release them by hand, then remove the resource from state",
				opts.Name,
				bootstrapName,
			)
		}
		m.logger.Debug(ctx, fmt.Sprintf("Cluster %s/%s no longer exists on itself; nothing to move",
			namespace,
			opts.Name),
		)
		return nil
	}
	m.logger.Info(ctx, fmt.Sprintf("Resuming the deletion of %s from bootstrap cluster %s",
		opts.Name,
		bootstrapName),
	)
	bootstrap, err := m.bootstrapper.Create(
		ctx,
		BootstrapOptions{Name: bootstrapName, ProviderSecrets: opts.ProviderSecrets},
	)
	if err != nil {
		return fmt.Errorf("reconnecting to bootstrap cluster %s: %w", bootstrapName, err)
	}
	if err := m.deleteClusterObject(ctx, bootstrap, opts.Name, namespace, waitOpts); err != nil {
		return fmt.Errorf(
			"%w (bootstrap cluster %s left in place for recovery)",
			err,
			bootstrap.Name,
		)
	}
	if err := m.deleteBootstrap(ctx, bootstrap); err != nil {
		return fmt.Errorf("%w: %s: %w", ErrBootstrapLeft, bootstrap.Name, err)
	}
	return nil
}

// DeleteBootstrapCluster deletes a bootstrap cluster by name, for one that
// outlived its pivot (its deletion failed at create time).
func (m *Manager) DeleteBootstrapCluster(
	ctx context.Context,
	name string,
	providerSecrets map[string]string,
) error {
	return m.bootstrapper.Delete(ctx, &Cluster{Name: name, ProviderSecrets: providerSecrets})
}

// BootstrapKubeconfig is the path of a kubeconfig for the named bootstrap
// cluster, exported by the bootstrapper now (so a cleared temp directory
// does not matter); an error wrapping ErrBootstrapClusterNotFound when the
// cluster is gone, and an error for a bootstrapper whose clusters are not
// reachable on request (a live node).
func (m *Manager) BootstrapKubeconfig(ctx context.Context, name string) (string, error) {
	exporter, ok := m.bootstrapper.(KubeconfigExporter)
	if !ok {
		return "", fmt.Errorf("bootstrap cluster %s is not reachable from here on request", name)
	}
	return exporter.Kubeconfig(ctx, name)
}

// GetClusterInfo retrieves current information about a cluster. A cluster
// whose Cluster object is gone returns an error wrapping ErrClusterNotFound;
// an unreachable management cluster returns its error unchanged, so the
// caller can tell the two apart. One connection serves the Cluster object
// and its kubeconfig Secret (a refresh runs this on every plan); only the
// description still goes through clusterctl.
func (m *Manager) GetClusterInfo(
	ctx context.Context,
	mgmtKubeconfig, clusterName, namespace string,
) (*ClusterResult, error) {
	mgmtCluster := &Cluster{
		Name:           "management",
		KubeconfigPath: mgmtKubeconfig,
	}

	if namespace == "" {
		namespace = "default"
	}

	client, err := m.objects(mgmtCluster)
	if err != nil {
		return nil, fmt.Errorf("reading cluster %s: %w", clusterName, err)
	}
	obj, err := client.Get(ctx, coreClusterGVK, namespace, clusterName)
	if errors.Is(err, ErrObjectNotFound) {
		return nil, fmt.Errorf(
			"reading cluster %s: %w: %s/%s",
			clusterName,
			ErrClusterNotFound,
			namespace,
			clusterName,
		)
	}
	if err != nil {
		return nil, fmt.Errorf("reading cluster %s: %w", clusterName, err)
	}

	result := &ClusterResult{
		Cluster: &Cluster{
			Name:      clusterName,
			Namespace: namespace,
		},
	}

	// The kubeconfig Secret, for the endpoint and the CA certificate.
	kubeconfig, err := client.ClusterKubeconfig(ctx, namespace, clusterName)
	if err != nil {
		m.logger.Warn(ctx, "could not retrieve the kubeconfig", logging.F("error", err))
	} else {
		result.Kubeconfig = string(kubeconfig)
		result.Endpoint, result.CACertificate = kubeconfigEndpoint(result.Kubeconfig)
	}
	// The Cluster's declared endpoint (the control plane VIP) over the
	// server its kubeconfig Secret happens to name, which may be one node:
	// connections derived from the root credential go here.
	if endpoint := controlPlaneEndpoint(obj); endpoint != "" {
		result.Endpoint = endpoint
	}

	// Get description
	description, err := m.describer.Describe(ctx, mgmtCluster, clusterName, namespace)
	if err != nil {
		m.logger.Warn(ctx, "could not describe the cluster", logging.F("error", err))
	} else {
		result.ClusterDescription = description
	}
	result.Conditions = ClusterConditions(obj)
	result.Phase = PhaseReady
	if result.Inputs, err = ReadLiveInputs(ctx, client, obj); err != nil {
		m.logger.Warn(ctx, "could not read the cluster's inputs", logging.F("error", err))
		result.Inputs = nil
	}

	return result, nil
}

// BootstrapName is the name of the bootstrap cluster a self-managed cluster
// is stood up (and, on destroy, reverse-pivoted) through: `<name>-bootstrap`
// in the default namespace, `<namespace>-<name>-bootstrap` elsewhere, so two
// clusters of one name in different namespaces (or two workspaces on one
// runner) never share a kind cluster. A pair too long for a DNS label is
// shortened to a prefix and a hash of the pair. Once a create has recorded
// its bootstrap in the checkpoint, that name is used, never re-derived.
func BootstrapName(namespace, name string) string {
	const maxLabel = 63
	base := name
	if namespace != "" && namespace != "default" {
		base = namespace + "-" + name
	}
	out := base + "-bootstrap"
	if len(out) <= maxLabel {
		return out
	}
	sum := sha256.Sum256([]byte(namespace + "/" + name))
	hash := hex.EncodeToString(sum[:4])
	keep := maxLabel - len("-"+hash+"-bootstrap")
	return strings.TrimRight(base[:keep], "-") + "-" + hash + "-bootstrap"
}

// ClusterConditions flattens an object's status.conditions.
func ClusterConditions(obj *unstructured.Unstructured) []Condition {
	if obj == nil {
		return nil
	}
	raw, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	out := make([]Condition, 0, len(raw))
	for _, c := range raw {
		m, ok := c.(map[string]any)
		if !ok {
			continue
		}
		cond := Condition{}
		cond.Type, _, _ = unstructured.NestedString(m, "type")
		cond.Status, _, _ = unstructured.NestedString(m, "status")
		cond.Reason, _, _ = unstructured.NestedString(m, "reason")
		cond.Message, _, _ = unstructured.NestedString(m, "message")
		out = append(out, cond)
	}
	return out
}

// kubeconfigEndpoint returns the API server URL and the PEM CA certificate
// of the kubeconfig's current context, or empty strings.
func kubeconfigEndpoint(kubeconfig string) (endpoint, caCertificate string) {
	cfg, err := clientcmd.Load([]byte(kubeconfig))
	if err != nil {
		return "", ""
	}
	name := cfg.CurrentContext
	if name == "" {
		for n := range cfg.Contexts {
			name = n
			break
		}
	}
	context, ok := cfg.Contexts[name]
	if !ok {
		return "", ""
	}
	cluster, ok := cfg.Clusters[context.Cluster]
	if !ok {
		return "", ""
	}
	return cluster.Server, string(cluster.CertificateAuthorityData)
}

// controlPlaneEndpoint renders Cluster.spec.controlPlaneEndpoint as a URL,
// or "" when unset.
// ControlPlaneEndpoint is the URL of the endpoint a Cluster declares
// (spec.controlPlaneEndpoint), "" when it declares none.
func ControlPlaneEndpoint(obj *unstructured.Unstructured) string {
	return controlPlaneEndpoint(obj)
}

func controlPlaneEndpoint(obj *unstructured.Unstructured) string {
	if obj == nil {
		return ""
	}
	host, _, _ := unstructured.NestedString(obj.Object, "spec", "controlPlaneEndpoint", "host")
	if host == "" {
		return ""
	}
	port, _, _ := unstructured.NestedInt64(obj.Object, "spec", "controlPlaneEndpoint", "port")
	if port == 0 {
		port = 6443
	}
	return fmt.Sprintf("https://%s:%d", host, port)
}

// handOver prepares the move of management from the bootstrap cluster to the
// workload cluster so that at most one provisioning engine runs at any time:
// the Cluster is paused (no new Machines or Workflows), in-flight Workflows
// drain, the bootstrap addons are uninstalled, and the workload cluster's
// own addons, declared as CAAPH HelmChartProxies on the bootstrap cluster,
// are waited for. From here the workload Tinkerbell is the only responder.
func (m *Manager) handOver(
	ctx context.Context,
	bootstrap, workload *Cluster,
	opts CreateClusterOptions,
	cp *Checkpoint,
	namespace string,
	waitOpts WaitOptions,
	advance func(Phase),
) error {
	// Every Machine needs its Node first: clusterctl move refuses a Machine
	// "still provisioning the node" (no nodeRef), and the Machine controller
	// links the Node only while the Cluster runs. The control plane
	// initializes before the first Node is linked, and a resumed handover
	// finds the Cluster paused by the run before, so the pause is lifted
	// until every Machine has its Node.
	op := OperationFrom(ctx)
	if err := m.applier.Unpause(ctx, bootstrap, opts.Name, namespace); err != nil {
		return fmt.Errorf("unpausing cluster %s to link its nodes: %w", opts.Name, err)
	}
	wait := op.StartWait("machines of cluster "+ObjectKey(namespace, opts.Name), "nodeRef")
	err := m.waiter.WaitForMachineNodes(ctx, bootstrap, opts.Name, namespace, waitOpts)
	wait.Done(err)
	if err != nil {
		return fmt.Errorf("waiting for every machine's node before the move: %w", err)
	}

	m.logger.Info(ctx, fmt.Sprintf("Pausing cluster %s for the handover", opts.Name))
	if err := m.applier.Pause(ctx, bootstrap, opts.Name, namespace); err != nil {
		return fmt.Errorf("pausing cluster %s before the move: %w", opts.Name, err)
	}
	wait = op.StartWait("provisioning on "+bootstrap.Name, "idle")
	err = m.quiescer.WaitForQuiescence(ctx, bootstrap, namespace, waitOpts)
	wait.Done(err)
	if err != nil {
		return fmt.Errorf("waiting for provisioning to go idle before the move: %w", err)
	}
	advance(PhasePaused)
	stack := !opts.BootstrapAddons.Empty() || len(opts.BootstrapWorkloads) > 0
	if stack && !cp.Done(StepBootstrapAddonsRemoved) {
		if !opts.BootstrapAddons.Empty() {
			m.logger.Info(
				ctx,
				fmt.Sprintf("Uninstalling the bootstrap addons from %s", bootstrap.Name),
			)
			if m.addons == nil {
				return fmt.Errorf(
					"uninstalling addons on %s: no addon installer configured",
					bootstrap.Name,
				)
			}
			if err := m.addons.Uninstall(ctx, bootstrap, opts.BootstrapAddons); err != nil {
				return fmt.Errorf("uninstalling the bootstrap addons: %w", err)
			}
			op.Eventf(
				EventNormal,
				"BootstrapAddonsRemoved",
				"bootstrap addons uninstalled from %s",
				bootstrap.Name,
			)
		}
		// What the node started itself is stopped, not uninstalled: its
		// pods go, so its Tinkerbell stops answering DHCP.
		if len(opts.BootstrapWorkloads) > 0 {
			m.logger.Info(
				ctx,
				fmt.Sprintf("Stopping the workloads %s started itself", bootstrap.Name),
			)
			wait := op.StartWait("workloads on "+bootstrap.Name, "stopped")
			err := m.nodeStack.Stop(ctx, bootstrap, opts.BootstrapWorkloads, waitOpts)
			wait.Done(err)
			if err != nil {
				return fmt.Errorf("stopping the bootstrap node's workloads: %w", err)
			}
		}
		cp.Mark(StepBootstrapAddonsRemoved)
	}
	m.logger.Info(ctx, fmt.Sprintf("Waiting for the addons of cluster %s", workload.Name))
	wait = op.StartWait(
		"addons of cluster "+ObjectKey(namespace, opts.Name),
		"HelmReleaseProxy Ready",
	)
	err = m.waiter.WaitForAddons(ctx, bootstrap, opts.Name, namespace, waitOpts)
	wait.Done(err)
	if err != nil {
		return fmt.Errorf("waiting for the workload cluster's addons before the move: %w", err)
	}
	advance(PhaseHandedOver)
	return nil
}

// rootSecrets reads the secrets bundle the cluster's providers generated:
// the Talos machine secrets (<name>-talos) when CABPT is in use, else the
// kubeadm CA key pair (<name>-ca). Keys are prefixed with the Secret name.
// Nothing found is not an error: the caller then has no root credential to
// persist, which is the case for clusters whose providers keep none. Any
// other failure to read (an API server that does not answer, a refused
// request) is returned: it says nothing about whether a credential exists.
func (m *Manager) rootSecrets(
	ctx context.Context,
	cluster *Cluster,
	name, namespace string,
) (map[string]string, error) {
	if m.secrets == nil {
		return nil, nil
	}
	for _, secret := range []string{name + "-talos", name + "-ca"} {
		data, err := m.secrets.ReadSecret(ctx, cluster, namespace, secret)
		if errors.Is(err, ErrClusterNotFound) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("reading %s/%s: %w", namespace, secret, err)
		}
		out := make(map[string]string, len(data))
		for k, v := range data {
			out[secret+"/"+k] = v
		}
		return out, nil
	}
	return nil, nil
}

// RootSecrets reads the cluster's root credential (rootSecrets) from the
// management cluster the kubeconfig reaches; nil when its providers keep
// none.
func (m *Manager) RootSecrets(
	ctx context.Context,
	mgmtKubeconfig, name, namespace string,
) (map[string]string, error) {
	if namespace == "" {
		namespace = "default"
	}
	return m.rootSecrets(
		ctx,
		&Cluster{Name: "management", KubeconfigPath: mgmtKubeconfig},
		name,
		namespace,
	)
}

// readRootSecrets is rootSecrets retried on a failure, rootSecretsAttempts
// times within rootSecretsTimeout of what is left on the context, since the
// cluster's API server answered moments before and only the bootstrap
// teardown sat in between. Each retry is an event of the operation.
func (m *Manager) readRootSecrets(
	ctx context.Context,
	cluster *Cluster,
	name, namespace string,
) (map[string]string, error) {
	deadline := WaitDeadline(ctx, rootSecretsTimeout)
	var lastErr error
	for attempt := 1; attempt <= rootSecretsAttempts; attempt++ {
		secrets, err := m.rootSecrets(ctx, cluster, name, namespace)
		if err == nil {
			return secrets, nil
		}
		lastErr = err
		if attempt == rootSecretsAttempts || !time.Now().Before(deadline) {
			break
		}
		wait := PollDelay(m.retryBackoff*time.Duration(1<<(attempt-1)), deadline)
		m.logger.Debug(
			ctx,
			fmt.Sprintf(
				"Retrying the read of the root credential of %s (attempt %d/%d, wait=%s): %v",
				name,
				attempt,
				rootSecretsAttempts,
				wait,
				err,
			),
		)
		OperationFrom(ctx).Eventf(
			EventWarning,
			"RootSecretRetry",
			"reading the root credential of cluster %s failed (attempt %d of %d): %v",
			name,
			attempt,
			rootSecretsAttempts,
			err,
		)
		if err := sleepRetry(ctx, wait); err != nil {
			return nil, err
		}
	}
	return nil, lastErr
}

// sleepRetry waits before another attempt, or returns ctx's error when it
// ends first.
func sleepRetry(ctx context.Context, wait time.Duration) error {
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// writeWorkloadKubeconfig writes the pivoted cluster's admin kubeconfig to
// a private directory of its own under the temp dir (never a predictable,
// name-keyed path a symlink could redirect) for clusterctl and the applier,
// and returns the path with the cleanup that removes it. The content lives
// on in the checkpoint; nothing reads the file after the run.
func writeWorkloadKubeconfig(name, content string) (string, func(), error) {
	dir, err := os.MkdirTemp("", "capi-tf-"+name+"-")
	if err != nil {
		return "", nil, fmt.Errorf("writing workload kubeconfig: %w", err)
	}
	cleanup := func() { _ = os.RemoveAll(dir) }
	path := filepath.Join(dir, "kubeconfig")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		cleanup()
		return "", nil, fmt.Errorf("writing workload kubeconfig: %w", err)
	}
	return path, cleanup, nil
}

// inventoryManifest renders the Tinkerbell inventory for the create options,
// or nil when there is nothing to register: inventory management is off, the
// infrastructure provider is not tinkerbell, or no machines are listed. With a
// pivot the bootstrap machine still hosts the management cluster, so it is
// left out rather than offered to CAPT until afterPivot, when it is a normal
// netboot target.
func inventoryManifest(
	opts CreateClusterOptions,
	namespace string,
	afterPivot bool,
) ([]byte, error) {
	infra := opts.Infrastructure.Provider
	if infra == "" {
		if p, ok := opts.Providers.Infrastructure(); ok {
			infra = p.Name
		}
	}
	// Only Tinkerbell has an inventory; a class cluster that names no
	// provider is given the benefit of the doubt.
	if !opts.ManageInventory || len(opts.Inventory) == 0 ||
		(infra != "" && !strings.EqualFold(infra, "tinkerbell")) {
		return nil, nil
	}
	inv := InventoryOptions{Namespace: namespace, ClusterName: opts.Name}
	for _, im := range opts.Inventory {
		if im.Hostname == opts.BootstrapMachine && opts.BootstrapMachine != "" && !afterPivot {
			continue
		}
		inv.Machines = append(inv.Machines, im)
	}
	if len(inv.Machines) == 0 {
		return nil, nil
	}
	return InventoryManifests(inv)
}

// installAddons installs an addon set on a cluster. An empty set is a no-op;
// a non-empty set needs an installer.
func (m *Manager) installAddons(ctx context.Context, cluster *Cluster, set AddonSet) error {
	if set.Empty() {
		return nil
	}
	if m.addons == nil {
		return fmt.Errorf("installing addons on %s: no addon installer configured", cluster.Name)
	}
	m.logger.Info(ctx, fmt.Sprintf("Installing addons on %s", cluster.Name))
	return m.addons.Install(ctx, cluster, set)
}

// inventoryReader is an installer that can read a cluster's provider
// inventory (ClusterctlInstaller).
type inventoryReader interface {
	Installed(ctx context.Context, cluster *Cluster) ([]InstalledProvider, error)
}

// pinnedToInstalled returns providers with every unversioned entry pinned
// to the version installed on cluster, when the installer can read its
// inventory; a failure to read it leaves the set as it is, with a warning.
func (m *Manager) pinnedToInstalled(
	ctx context.Context,
	cluster *Cluster,
	providers ProviderSet,
) ProviderSet {
	reader, ok := m.installer.(inventoryReader)
	if !ok {
		return providers
	}
	installed, err := reader.Installed(ctx, cluster)
	if err != nil {
		m.logger.Warn(
			ctx,
			"could not read the bootstrap cluster's provider inventory; the workload init resolves versions on its own",
			logging.F("bootstrap", cluster.Name),
			logging.F("error", err),
		)
		return providers
	}
	return pinToInventory(providers, installed)
}

// pinToInventory returns a copy of providers in which every entry
// without a version takes the version of the same provider in installed.
func pinToInventory(providers ProviderSet, installed []InstalledProvider) ProviderSet {
	out := ProviderSet{}
	for typ, entries := range providers {
		for _, p := range entries {
			if p.Version == "" {
				for _, i := range installed {
					if i.Type == p.Type && strings.EqualFold(i.Name, p.Name) {
						p.Version = i.Version
						break
					}
				}
			}
			out[typ] = append(out[typ], p)
		}
	}
	return out
}

// initVariables returns the clusterctl variables for init: the caller's plus
// CLUSTER_TOPOLOGY=true when a ClusterClass is generated, since the gate is
// off by default in cluster-api.
func initVariables(opts CreateClusterOptions) map[string]string {
	if opts.Class == nil && opts.ClassRef == nil {
		return opts.Variables
	}
	vars := make(map[string]string, len(opts.Variables)+1)
	for k, v := range opts.Variables {
		vars[k] = v
	}
	vars["CLUSTER_TOPOLOGY"] = "true"
	return vars
}

// cleanupOnError deletes the bootstrap cluster when a run fails partway
// through and the failure is not kept for a resume. The error names the
// bootstrap cluster: the caller carries it out, since nothing in state will
// record a bootstrap that is still running.
func (m *Manager) cleanupOnError(ctx context.Context, bootstrapCluster *Cluster) error {
	if bootstrapCluster == nil {
		return nil
	}
	m.logger.Info(
		ctx,
		fmt.Sprintf("Cleaning up bootstrap cluster %s after error", bootstrapCluster.Name),
	)
	return m.deleteBootstrap(ctx, bootstrapCluster)
}

// deleteBootstrap tears a bootstrap cluster down on a context of its own:
// the operation's values (its Operation) without its cancellation, bounded
// by bootstrapCleanupTimeout, so an interrupt or a spent budget still deletes
// the kind cluster or powers the live node off (its BMC retries give up at
// once on a context that is done). The outcome is logged and recorded as an
// event of the operation; the error names the bootstrap cluster.
func (m *Manager) deleteBootstrap(ctx context.Context, bootstrap *Cluster) error {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), bootstrapCleanupTimeout)
	defer cancel()
	m.logger.Info(ctx, fmt.Sprintf("Deleting bootstrap cluster %s", bootstrap.Name))
	if err := m.bootstrapper.Delete(cctx, bootstrap); err != nil {
		m.logger.Warn(
			ctx,
			"failed to delete the bootstrap cluster",
			logging.F("bootstrap", bootstrap.Name),
			logging.F("error", err),
		)
		OperationFrom(ctx).Eventf(
			EventWarning,
			"BootstrapDeleteFailed",
			"bootstrap cluster %s is still running: %v",
			bootstrap.Name,
			err,
		)
		return fmt.Errorf("deleting bootstrap cluster %s: %w", bootstrap.Name, err)
	}
	OperationFrom(ctx).Eventf(
		EventNormal,
		"BootstrapDeleted",
		"bootstrap cluster %s deleted",
		bootstrap.Name,
	)
	return nil
}

// releaseAppliedCluster deletes the Cluster a failed create had applied to
// its bootstrap cluster, before the bootstrap goes away with the objects:
// Cluster API then powers off the machines it provisioned and releases
// their Hardware, as the explicit destroy of an unpivoted cluster does.
// Best effort, on a context of its own bounded by
// failedCreateTeardownTimeout: after the handover the bootstrap's own
// provisioning stack may be gone already, and the bootstrap is deleted
// either way, since nothing in state will record it.
func (m *Manager) releaseAppliedCluster(
	ctx context.Context,
	bootstrap *Cluster,
	name, namespace string,
	waitOpts WaitOptions,
) {
	cctx, cancel := context.WithTimeout(
		context.WithoutCancel(ctx),
		failedCreateTeardownTimeout,
	)
	defer cancel()
	m.logger.Debug(
		ctx,
		fmt.Sprintf("Deleting cluster %s/%s from bootstrap cluster %s after the failure",
			namespace,
			name,
			bootstrap.Name),
	)
	if err := m.deleteClusterObject(cctx, bootstrap, name, namespace, waitOpts); err != nil {
		m.logger.Warn(ctx, fmt.Sprintf("%v", err))
		OperationFrom(ctx).Eventf(
			EventWarning,
			"ClusterNotReleased",
			"Cluster %s could not be deleted before bootstrap cluster %s was removed; its machines may still be running: %v",
			ObjectKey(namespace, name),
			bootstrap.Name,
			err,
		)
		return
	}
	OperationFrom(ctx).Eventf(
		EventNormal,
		"ClusterReleased",
		"Cluster %s deleted from bootstrap cluster %s after the failure",
		ObjectKey(namespace, name),
		bootstrap.Name,
	)
}

// Each attempt first lifts the Cluster's pause: clusterctl move refuses a
// paused Cluster ("cannot start operation while the following Clusters are
// paused") and pauses and resumes the Clusters it moves itself, and the
// handover pauses the Cluster to stop new provisioning until the move. A
// failed attempt can leave clusterctl's own pause in place.
func (m *Manager) moveWithRetry(
	ctx context.Context,
	from, to *Cluster,
	clusterName string,
	opts MoveOptions,
) error {
	const maxAttempts = 4

	var lastErr error
	for attempt := 1; attempt <= maxAttempts; attempt++ {
		err := m.applier.Unpause(ctx, from, clusterName, opts.Namespace)
		if err != nil && !errors.Is(err, ErrClusterNotFound) {
			return fmt.Errorf("unpausing cluster %s for the move: %w", clusterName, err)
		}
		err = m.mover.Move(ctx, from, to, opts)
		if err == nil {
			return nil
		}

		lastErr = err
		if !isRetryableMoveError(err) || attempt == maxAttempts {
			break
		}

		wait := m.retryBackoff * time.Duration(1<<(attempt-1))
		m.logger.Info(
			ctx,
			fmt.Sprintf("Retrying CAPI move after transient error (attempt %d/%d, wait=%s): %v",
				attempt,
				maxAttempts,
				wait,
				err),
		)
		if err := sleepRetry(ctx, wait); err != nil {
			return err
		}
	}

	return lastErr
}

func isRetryableMoveError(err error) bool {
	if err == nil {
		return false
	}

	// The typed signals first: a deadline or a network timeout, the API
	// server asking for a retry.
	var netErr net.Error
	if errors.Is(err, context.DeadlineExceeded) ||
		(errors.As(err, &netErr) && netErr.Timeout()) ||
		apierrors.IsServerTimeout(err) || apierrors.IsTooManyRequests(err) ||
		apierrors.IsServiceUnavailable(err) {
		return true
	}
	msg := strings.ToLower(err.Error())
	patterns := []string{
		"connection reset",
		"connection refused",
		"timeout",
		"i/o timeout",
		"eof",
		"temporary",
		"tls handshake timeout",
	}

	for _, pattern := range patterns {
		if strings.Contains(msg, pattern) {
			return true
		}
	}

	return false
}

// generateOptions are the manifest generator's options for a create.
func generateOptions(opts CreateClusterOptions, namespace string) GenerateOptions {
	return GenerateOptions{
		ClusterName:       opts.Name,
		Namespace:         namespace,
		KubernetesVersion: opts.KubernetesVersion,
		Providers:         opts.Providers,
		Network:           opts.Network,
		Infrastructure:    opts.Infrastructure,
		ControlPlane:      opts.ControlPlane,
		ClassRef:          opts.ClassRef,
		Class:             opts.Class,
		Variables:         opts.TopologyVariables,
		Recorded:          opts.Recorded,
		RecordedKinds:     opts.RecordedKinds,
	}
}

// takeOverApplied takes the fields of every object in manifest, as the
// applier just applied them, over from other field managers (takeover.go).
// A nil report is a run that is not the first after an import: nothing.
func (m *Manager) takeOverApplied(
	ctx context.Context,
	cluster *Cluster,
	report *TakeOverReport,
	manifest []byte,
) error {
	if report == nil {
		return nil
	}
	objs, err := DecodeDocuments(manifest)
	if err != nil {
		return err
	}
	client, err := m.objects(cluster)
	if err != nil {
		return fmt.Errorf("connecting to %s: %w", cluster.Name, err)
	}
	// The applier's manager: what it applied is what this one owns.
	client = client.WithFieldManager(DefaultFieldManager).WithTakeOver(report)
	for _, obj := range objs {
		if _, err := client.TakeOver(
			ctx,
			obj.GroupVersionKind(),
			obj.GetNamespace(),
			obj.GetName(),
		); err != nil {
			return err
		}
	}
	return nil
}

// AdoptCluster re-applies the cluster objects opts renders, which describe
// the cluster as an import read it, under this provider's field manager
// without forcing conflicts, and takes their fields over from the managers
// that applied them before (opts.TakeOver). The first update after an import
// runs it before applying the configuration: once this provider's manager
// owns what was imported, a field or list item that update drops is
// removed instead of staying with the old manager.
func (m *Manager) AdoptCluster(ctx context.Context, opts CreateClusterOptions) error {
	objs, err := m.RenderCluster(ctx, opts)
	if err != nil {
		return err
	}
	mgmt := &Cluster{Name: "management", KubeconfigPath: opts.ManagementKubeconfig}
	client, err := m.objects(mgmt)
	if err != nil {
		return fmt.Errorf("connecting to the management cluster: %w", err)
	}
	client = client.WithFieldManager(DefaultFieldManager).WithTakeOver(opts.TakeOver)
	for _, obj := range objs {
		if _, err := client.Apply(ctx, obj, false); err != nil {
			var status *apierrors.StatusError
			if apierrors.IsConflict(err) && errors.As(err, &status) {
				err = fmt.Errorf(
					"it no longer matches the live object, where other field managers own the "+
						"fields that differ; refresh the state or import the cluster again: %s",
					status.ErrStatus.Message,
				)
			}
			return fmt.Errorf(
				"re-applying the imported %s %s/%s: %w",
				obj.GetKind(),
				obj.GetNamespace(),
				obj.GetName(),
				err,
			)
		}
	}
	return nil
}

// RenderCluster renders the objects CreateCluster would apply for opts on
// the management cluster opts.ManagementKubeconfig names, without applying
// anything: what the first update after an import compares with the live
// cluster (see CheckAdoption). As in CreateCluster, a stack renders through
// the management cluster's kinds and the live class's unclaimed worker
// classes stay (B1).
func (m *Manager) RenderCluster(
	ctx context.Context,
	opts CreateClusterOptions,
) ([]*unstructured.Unstructured, error) {
	namespace := opts.Namespace
	if namespace == "" {
		namespace = "default"
	}
	mgmt := &Cluster{Name: "management", KubeconfigPath: opts.ManagementKubeconfig}
	genOpts, err := m.renderOptions(ctx, mgmt, opts, namespace)
	if err != nil {
		return nil, fmt.Errorf("rendering cluster %s: %w", opts.Name, err)
	}
	generated, err := m.generator.Render(ctx, mgmt, genOpts)
	if err != nil {
		return nil, fmt.Errorf("rendering cluster %s: %w", opts.Name, err)
	}
	if err := m.keepWorkerEntries(ctx, mgmt, generated); err != nil {
		return nil, fmt.Errorf("keeping the class's worker classes: %w", err)
	}
	return DecodeDocuments(generated.Manifest)
}
