// Copyright IBM Corp. 2021, 2026
// SPDX-License-Identifier: MPL-2.0

package capi

import (
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The Tinkerbell Hardware a stack renders: v1alpha2 as Tinkerbell v0.29 stores
// it (upstream's types, docs/technical/v1alpha2/MIGRATION.md "Fields that
// moved"), with the BMC connection in spec.bmc (no rufio Machine) and the
// credentials in a <name>-auth Secret in the Hardware's namespace.
const (
	stackHardwareAPIVersion = "tinkerbell.org/v1alpha2"
	hardwareArchAnnotation  = "tinkerbell.org/talos-arch"
	clusterNameAnnotation   = "cluster.x-k8s.io/cluster-name"
)

// BMC protocols a StackBMC speaks.
const (
	BMCProtocolRedfish  = "redfish"
	BMCProtocolIntelAMT = "intel_amt"
)

// StackMachine is one bare-metal machine of a control plane or a pool.
type StackMachine struct {
	Name, MAC, IP, IPXEBinary, Disk, Arch, Variant string
	// Role is "controlplane" or "worker": the label the machine templates'
	// hardware affinity selects on.
	Role string
	// BMC is nil for a machine without out-of-band management.
	BMC *StackBMC
}

// StackBMC is a machine's BMC endpoint and credentials. An empty Password is
// one not sent this apply (write-only): the Secret then leaves the key out.
type StackBMC struct {
	Host        string
	Port        int64
	Protocol    string // BMCProtocolRedfish or BMCProtocolIntelAMT
	InsecureTLS bool
	BootMode    string
	Username    string
	Password    string
}

// NetworkSeed is what a new Hardware's network interface starts with. It is
// create-only (B2): CAPT writes the claimed address and Tinkerbell flips
// netboot afterwards, so an existing Hardware never receives it again.
type NetworkSeed struct {
	Prefix      int64
	Gateway     string
	Nameservers []string
	Routes      []Route
}

// Route is one classless static route the seed carries.
type Route struct{ Destination, Gateway string }

// StackBMCSecretName is the Secret a machine's Hardware reads its BMC
// credentials from.
func StackBMCSecretName(machine string) string { return machine + "-auth" }

// MachineObjects renders one machine's objects in apply order: its BMC
// Secret, when it has credentials, then its Hardware. live is the Hardware as
// it exists, nil when it does not: only a new Hardware carries the network
// seed, so an apply never touches the interfaces of one that exists.
func MachineObjects(
	namespace, cluster string,
	m StackMachine,
	seed NetworkSeed,
	live *unstructured.Unstructured,
) ([]unstructured.Unstructured, error) {
	if m.Name == "" {
		return nil, fmt.Errorf("machine without a name")
	}
	if m.MAC == "" {
		return nil, fmt.Errorf("machine %s: no MAC address", m.Name)
	}
	var objs []unstructured.Unstructured
	spec := map[string]any{
		"agent":     map[string]any{"id": m.MAC},
		"workflows": map[string]any{"enrollmentEnabled": true},
		"instance":  map[string]any{"lookupID": m.MAC},
	}
	if m.Disk != "" {
		spec["storageDevices"] = []any{map[string]any{"name": m.Disk}}
	}
	if m.BMC != nil {
		secret, hasSecret := bmcSecret(namespace, m)
		if hasSecret {
			objs = append(objs, secret)
		}
		bmc, err := hardwareBMC(m, hasSecret)
		if err != nil {
			return nil, fmt.Errorf("machine %s: %w", m.Name, err)
		}
		spec["bmc"] = bmc
		if m.BMC.BootMode != "" {
			firmware, err := platformFirmware(m.BMC.BootMode)
			if err != nil {
				return nil, fmt.Errorf("machine %s: %w", m.Name, err)
			}
			spec["platform"] = map[string]any{"firmware": firmware}
		}
	}
	if live == nil {
		spec["networkInterfaces"] = map[string]any{
			strings.ToLower(m.MAC): seedInterface(m, seed),
		}
	}

	hw := unstructured.Unstructured{Object: map[string]any{}}
	hw.SetAPIVersion(stackHardwareAPIVersion)
	hw.SetKind(tinkHardwareKind)
	hw.SetName(m.Name)
	hw.SetNamespace(namespace)
	labels := map[string]string{}
	if m.Role != "" {
		labels[tinkerbellRoleLabel] = m.Role
	}
	if m.Variant != "" {
		labels[tinkerbellVariantLabel] = m.Variant
	}
	hw.SetLabels(labels)
	annotations := map[string]string{clusterNameAnnotation: cluster}
	if m.Arch != "" {
		annotations[hardwareArchAnnotation] = m.Arch
	}
	hw.SetAnnotations(annotations)
	hw.Object["spec"] = spec
	return append(objs, hw), nil
}

// bmcSecret renders the basic-auth Secret, false when there is no username to
// put in it. `data`, not `stringData`: a server-side apply owns the keys it
// sets, and stringData is never stored. The password is never part of it:
// it is write-only, sent only when its credentials version changes, and a
// server-side apply deletes a field its manager stops sending, so it goes
// under a manager of its own (ApplyCredentials).
func bmcSecret(namespace string, m StackMachine) (unstructured.Unstructured, bool) {
	if m.BMC.Username == "" {
		return unstructured.Unstructured{}, false
	}
	return basicAuthSecret(namespace, m.Name, map[string]any{
		"username": base64.StdEncoding.EncodeToString([]byte(m.BMC.Username)),
	}), true
}

func basicAuthSecret(namespace, machine string, data map[string]any) unstructured.Unstructured {
	secret := unstructured.Unstructured{Object: map[string]any{
		"type": "kubernetes.io/basic-auth",
		"data": data,
	}}
	secret.SetAPIVersion("v1")
	secret.SetKind("Secret")
	secret.SetName(StackBMCSecretName(machine))
	secret.SetNamespace(namespace)
	return secret
}

// CredentialsFieldManager is the manager that owns the BMC passwords the
// manager named applies: only an apply that sends a password writes through
// it, so an apply that sends none leaves the password in place.
func CredentialsFieldManager(manager string) string { return manager + "/credentials" }

// ApplyCredentials applies the password of every machine that sends one
// into its BMC Secret (which the machine's own apply wrote first) under
// CredentialsFieldManager of client's manager, forced: the password is the
// configuration's, whoever wrote it before.
func ApplyCredentials(
	ctx context.Context,
	client *ObjectClient,
	namespace string,
	machines []StackMachine,
) error {
	creds := client.WithFieldManager(CredentialsFieldManager(client.FieldManager()))
	secrets := CredentialsSecrets(namespace, machines)
	for i := range secrets {
		if _, err := creds.Apply(ctx, &secrets[i], true); err != nil {
			return fmt.Errorf(
				"applying the BMC password in Secret %s: %w",
				secrets[i].GetName(),
				err,
			)
		}
	}
	return nil
}

// CredentialsSecrets renders the password-only Secret of every machine that
// sends a password (ApplyCredentials applies them).
func CredentialsSecrets(namespace string, machines []StackMachine) []unstructured.Unstructured {
	var out []unstructured.Unstructured
	for _, m := range machines {
		if m.BMC == nil || m.BMC.Username == "" || m.BMC.Password == "" {
			continue
		}
		out = append(out, basicAuthSecret(namespace, m.Name, map[string]any{
			"password": base64.StdEncoding.EncodeToString([]byte(m.BMC.Password)),
		}))
	}
	return out
}

// hardwareBMC renders spec.bmc: Redfish over gofish with basic auth by default
// (KVM-class BMCs degrade under bmclib's full provider probe); Intel AMT
// prefers the IntelAMT provider and keeps the Redfish block beside it, as the
// v6 example's merge over those defaults did. The port is the providers'
// (upstream has no connection port), and an unverified certificate is
// tls.verificationDisabled; a verified one is no tls block, which follows
// Rufio's --rufio-verify-bmc-tls.
func hardwareBMC(m StackMachine, credentials bool) (map[string]any, error) {
	b := m.BMC
	redfish := map[string]any{"useBasicAuth": true}
	if b.Port > 0 {
		redfish["port"] = b.Port
	}
	options := map[string]any{"redfish": redfish}
	var provider string
	switch b.Protocol {
	case "", BMCProtocolRedfish:
		provider = "Redfish"
	case BMCProtocolIntelAMT:
		port := b.Port
		if port == 0 {
			port = amtPortTLS
		}
		scheme := "http"
		if port == amtPortTLS {
			scheme = "https"
		}
		provider = "IntelAMT"
		options["intelAMT"] = map[string]any{"port": port, "hostScheme": scheme}
	default:
		return nil, fmt.Errorf("bmc protocol %q is neither %q nor %q",
			b.Protocol, BMCProtocolRedfish, BMCProtocolIntelAMT)
	}
	bmc := map[string]any{
		"host": b.Host,
		"providerSelection": map[string]any{
			"policy":    "Prefer",
			"providers": []any{provider},
		},
		"providerOptions": options,
	}
	if b.InsecureTLS {
		bmc["tls"] = map[string]any{"verificationDisabled": true}
	}
	if credentials {
		bmc["credentialsSecretRef"] = map[string]any{"name": StackBMCSecretName(m.Name)}
	}
	return bmc, nil
}

// platformFirmware is the Hardware's platform.firmware for a BMC boot mode:
// UEFI, or BIOS (which Legacy names too).
func platformFirmware(bootMode string) (string, error) {
	switch strings.ToUpper(bootMode) {
	case "UEFI":
		return "UEFI", nil
	case "BIOS", "LEGACY":
		return "BIOS", nil
	}
	return "", fmt.Errorf("boot mode %q is neither UEFI nor BIOS (Legacy)", bootMode)
}

// seedInterface renders a new Hardware's interface. smee runs as ProxyDHCP
// beside the router, so the ipam block is written into the platform network
// configuration by the install Task rather than served as DHCP options. Only
// a pinned address is seeded; otherwise CAPT writes the one it claims.
func seedInterface(m StackMachine, seed NetworkSeed) map[string]any {
	ipv4 := map[string]any{}
	if len(seed.Nameservers) > 0 {
		ipv4["nameservers"] = toAnySlice(seed.Nameservers)
	}
	if len(seed.Routes) > 0 {
		routes := make([]any, 0, len(seed.Routes))
		for _, r := range seed.Routes {
			routes = append(routes, map[string]any{
				"destinationDescriptor": r.Destination,
				"router":                r.Gateway,
			})
		}
		ipv4["classlessStaticRoutes"] = routes
	}
	if m.IP != "" {
		ipv4["address"] = m.IP
		if seed.Gateway != "" {
			ipv4["gateway"] = seed.Gateway
		}
		if seed.Prefix > 0 {
			ipv4["prefix"] = seed.Prefix
		}
	}
	iface := map[string]any{
		"dhcp": map[string]any{"ipv4": map[string]any{"leaseTimeSeconds": defaultLeaseTime}},
		"ipam": map[string]any{"hostname": m.Name, "ipv4": ipv4},
	}
	if m.IPXEBinary != "" {
		iface["netboot"] = map[string]any{"ipxe": map[string]any{"binary": m.IPXEBinary}}
	}
	return iface
}
