// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"github.com/moby/moby/api/types/container"
	"github.com/moby/moby/api/types/mount"
)

func TestContainerHardening_ApplyOverrides(t *testing.T) {
	// Base hardened hostConfig
	pidsLimit := int64(512)
	hostConfig := &container.HostConfig{
		CapDrop:     []string{"ALL"},
		SecurityOpt: []string{"no-new-privileges:true"},
		Resources: container.Resources{
			PidsLimit: &pidsLimit,
		},
	}

	config := &container.Config{}

	if !slices.Contains(hostConfig.CapDrop, "ALL") {
		t.Errorf("expected CapDrop ALL by default")
	}
	if !slices.Contains(hostConfig.SecurityOpt, "no-new-privileges:true") {
		t.Errorf("expected no-new-privileges:true by default")
	}
	if *hostConfig.PidsLimit != 512 {
		t.Errorf("expected PidsLimit 512 by default")
	}

	// Test custom overrides
	customPids := int64(1024)
	overrides := &v1.DockerOverrides{
		CapAdd:      []string{"SYS_NICE"},
		PidsLimit:   customPids,
		CpusetCpus:  "0,1,2",
		ReadOnly:    true,
		SecurityOpt: []string{"no-new-privileges:true", "apparmor:unconfined"},
	}

	ApplyOverrides(overrides, config, hostConfig)

	if hostConfig.CpusetCpus != "0,1,2" {
		t.Errorf("expected CpusetCpus 0,1,2, got %s", hostConfig.CpusetCpus)
	}
	if !slices.Contains(hostConfig.CapAdd, "SYS_NICE") {
		t.Errorf("expected SYS_NICE in CapAdd")
	}
	for _, cap := range minecraftBootstrapCapabilities() {
		if !slices.Contains(hostConfig.CapAdd, cap) {
			t.Errorf("Docker capability override must retain Minecraft bootstrap capability %s", cap)
		}
	}
	if *hostConfig.PidsLimit != 1024 {
		t.Errorf("expected PidsLimit overridden to 1024")
	}
	if !hostConfig.ReadonlyRootfs {
		t.Errorf("expected ReadonlyRootfs to be true")
	}
	if !slices.Contains(hostConfig.SecurityOpt, "apparmor:unconfined") {
		t.Errorf("expected apparmor:unconfined in SecurityOpt")
	}
}

func TestContainerHardening_Defaults(t *testing.T) {
	hostConfig := &container.HostConfig{}
	applyContainerHardening(hostConfig)

	if !slices.Contains(hostConfig.CapDrop, "ALL") {
		t.Fatal("default container must drop all Linux capabilities")
	}
	for _, cap := range minecraftBootstrapCapabilities() {
		if !slices.Contains(hostConfig.CapAdd, cap) {
			t.Fatalf("default container must retain %s for Minecraft image bootstrap", cap)
		}
	}
	if !slices.Contains(hostConfig.SecurityOpt, "no-new-privileges:true") {
		t.Fatal("default container must prevent privilege escalation")
	}
	if hostConfig.PidsLimit == nil || *hostConfig.PidsLimit != 512 {
		t.Fatal("default container must limit process count to 512")
	}
}

// --- Bug 2 regression tests: privileged Docker overrides require the
// elevated servers/manage_docker_privileged permission ---
//
// ApplyOverrides itself intentionally still applies whatever is stored on
// the server record unconditionally (see TestContainerHardening_ApplyOverrides
// above) - overrides only ever reach it after already having been vetted by
// ValidateDockerOverrides at the point they were submitted via
// CreateServer/UpdateServer (internal/rpc/services/server.go). These tests
// cover that gating function directly.

func TestApplyServerRootfs_DefaultAndWritableOverride(t *testing.T) {
	hostConfig := &container.HostConfig{
		Mounts: []mount.Mount{{
			Type:   mount.TypeBind,
			Source: "/var/lib/carbon/srv",
			Target: "/data",
		}},
	}
	config := &container.Config{Env: []string{skipNsswitchConfEnv + "=false"}}
	applyServerRootfs(hostConfig, config, nil)
	if !hostConfig.ReadonlyRootfs {
		t.Fatal("root filesystem must be read-only by default")
	}
	if hostConfig.Tmpfs["/tmp"] == "" {
		t.Fatal("expected a /tmp tmpfs")
	}
	if hostConfig.Mounts[0].ReadOnly {
		t.Fatal("/data must stay writable")
	}
	if !slices.Contains(config.Env, skipNsswitchConfEnv+"=TRUE") {
		t.Fatal("Minecraft startup must skip rewriting nsswitch.conf on the read-only rootfs")
	}

	writable := &v1.DockerOverrides{Environment: map[string]string{
		writableRootfsEnv:   "1",
		skipNsswitchConfEnv: "false",
	}}
	applyServerRootfs(hostConfig, config, writable)
	if hostConfig.ReadonlyRootfs {
		t.Fatal("CARBON_WRITABLE_ROOTFS must turn off the read-only root")
	}
	if !IsPrivilegedDockerOverride(writable) {
		t.Fatal("turning off the read-only root must require the elevated Docker permission")
	}
	ApplyOverrides(writable, config, hostConfig)
	for _, env := range config.Env {
		if strings.HasPrefix(env, writableRootfsEnv+"=") {
			t.Fatalf("writable-root flag leaked into container env: %s", env)
		}
		if strings.HasPrefix(strings.ToUpper(env), skipNsswitchConfEnv+"=") && env != skipNsswitchConfEnv+"=TRUE" {
			t.Fatalf("read-only rootfs startup setting must not be overridden: %s", env)
		}
	}
}

func TestIsPrivilegedDockerOverride_BenignFieldsAreNotPrivileged(t *testing.T) {
	benign := &v1.DockerOverrides{
		PidsLimit:   1024,
		CpusetCpus:  "0,1,2",
		ReadOnly:    true,
		CapDrop:     []string{"ALL", "NET_RAW"},
		SecurityOpt: []string{"no-new-privileges:true"},
		MemoryLimit: 2048,
		ShmSize:     67108864,
	}
	if IsPrivilegedDockerOverride(benign) {
		t.Errorf("expected benign overrides to not be flagged as privileged")
	}
	if IsPrivilegedDockerOverride(nil) {
		t.Errorf("expected nil overrides to not be flagged as privileged")
	}
}

func TestIsPrivilegedDockerOverride_DangerousFields(t *testing.T) {
	tests := []struct {
		name      string
		overrides *v1.DockerOverrides
	}{
		{"privileged mode", &v1.DockerOverrides{Privileged: true}},
		{"any CapAdd", &v1.DockerOverrides{CapAdd: []string{"SYS_NICE"}}},
		{"CapAdd SYS_ADMIN", &v1.DockerOverrides{CapAdd: []string{"SYS_ADMIN"}}},
		{"apparmor:unconfined", &v1.DockerOverrides{SecurityOpt: []string{"apparmor:unconfined"}}},
		{"apparmor=unconfined", &v1.DockerOverrides{SecurityOpt: []string{"apparmor=unconfined"}}},
		{"seccomp:unconfined", &v1.DockerOverrides{SecurityOpt: []string{"seccomp:unconfined"}}},
		{"seccomp=unconfined", &v1.DockerOverrides{SecurityOpt: []string{"seccomp=unconfined"}}},
		{"label:disable", &v1.DockerOverrides{SecurityOpt: []string{"label:disable"}}},
		{"label=disable", &v1.DockerOverrides{SecurityOpt: []string{"label:disable"}}},
		{"mixed with benign", &v1.DockerOverrides{
			SecurityOpt: []string{"no-new-privileges:true", "apparmor:unconfined"},
			CapDrop:     []string{"ALL"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if !IsPrivilegedDockerOverride(tt.overrides) {
				t.Errorf("expected %q to be flagged as a privileged override", tt.name)
			}
		})
	}
}

func TestIsPrivilegedDockerOverride_BenignSecurityOptsAreNotFlagged(t *testing.T) {
	// A custom/named seccomp profile tightens confinement rather than
	// disabling it, and is unrelated to the AppArmor/seccomp/label keys we
	// specifically gate.
	overrides := &v1.DockerOverrides{
		SecurityOpt: []string{"no-new-privileges:true", "seccomp=/path/to/custom-profile.json"},
	}
	if IsPrivilegedDockerOverride(overrides) {
		t.Errorf("expected a custom seccomp profile path to not be flagged as privileged")
	}
}

func TestValidateDockerOverrides_DangerousFieldsRejectedWithoutPermission(t *testing.T) {
	overrides := &v1.DockerOverrides{
		Privileged:  true,
		CapAdd:      []string{"SYS_ADMIN"},
		SecurityOpt: []string{"apparmor:unconfined"},
	}

	// Caller without the elevated permission -> rejected.
	if err := ValidateDockerOverrides(overrides, false); err == nil {
		t.Fatal("expected privileged overrides to be rejected for a caller without elevated permission")
	} else if !errors.Is(err, ErrElevatedDockerPermissionRequired) {
		t.Errorf("expected ErrElevatedDockerPermissionRequired, got %v", err)
	}
}

func TestValidateDockerOverrides_DangerousFieldsAllowedWithPermission(t *testing.T) {
	overrides := &v1.DockerOverrides{
		Privileged:  true,
		CapAdd:      []string{"SYS_ADMIN"},
		SecurityOpt: []string{"apparmor:unconfined"},
	}

	// Caller WITH the elevated permission -> succeeds.
	if err := ValidateDockerOverrides(overrides, true); err != nil {
		t.Errorf("expected privileged overrides to be allowed for a caller with elevated permission, got %v", err)
	}
}

func TestValidateDockerOverrides_BenignOverridesAlwaysAllowed(t *testing.T) {
	benign := &v1.DockerOverrides{
		PidsLimit:   1024,
		CpusetCpus:  "0,1,2",
		ReadOnly:    true,
		CapDrop:     []string{"ALL"},
		SecurityOpt: []string{"no-new-privileges:true"},
	}

	// Benign overrides are unaffected regardless of elevated permission.
	if err := ValidateDockerOverrides(benign, false); err != nil {
		t.Errorf("expected benign overrides to be allowed without elevated permission, got %v", err)
	}
	if err := ValidateDockerOverrides(benign, true); err != nil {
		t.Errorf("expected benign overrides to be allowed with elevated permission, got %v", err)
	}
	if err := ValidateDockerOverrides(nil, false); err != nil {
		t.Errorf("expected nil overrides to be allowed, got %v", err)
	}
}

func TestPrivilegedOverrideFields(t *testing.T) {
	// nil overrides
	if got := PrivilegedOverrideFields(nil); len(got) != 0 {
		t.Errorf("expected empty map for nil overrides, got %v", got)
	}

	// benign overrides -> empty map
	benign := &v1.DockerOverrides{
		PidsLimit:   1024,
		CpusetCpus:  "0,1",
		ReadOnly:    true,
		CapDrop:     []string{"ALL"},
		SecurityOpt: []string{"no-new-privileges:true"},
	}
	if got := PrivilegedOverrideFields(benign); len(got) != 0 {
		t.Errorf("expected empty map for benign overrides, got %v", got)
	}

	// dangerous overrides
	dangerous := &v1.DockerOverrides{
		Privileged:  true,
		CapAdd:      []string{"SYS_ADMIN", "NET_ADMIN"},
		SecurityOpt: []string{"no-new-privileges:true", "apparmor:unconfined", "seccomp=unconfined"},
	}
	got := PrivilegedOverrideFields(dangerous)
	if got["privileged"] != true {
		t.Errorf("expected privileged=true, got %v", got["privileged"])
	}
	capAdd, ok := got["cap_add"].([]string)
	if !ok || len(capAdd) != 2 || capAdd[0] != "SYS_ADMIN" {
		t.Errorf("unexpected cap_add: %v", got["cap_add"])
	}
	secOpt, ok := got["security_opt"].([]string)
	if !ok || len(secOpt) != 2 || secOpt[0] != "apparmor:unconfined" || secOpt[1] != "seccomp=unconfined" {
		t.Errorf("unexpected security_opt: %v", got["security_opt"])
	}
}

// --- Confinement regression tests: volumes/devices/network mode are rejected
// for ALL callers (no permission bypass), while legitimate mounts still pass.

func TestValidateVolumeSource_RejectsAbsoluteOutsideRoots(t *testing.T) {
	root := t.TempDir()
	evil := []string{
		"/",
		"/etc",
		"/etc/passwd",
		`C:\Windows\System32`,                  // foreign-OS absolute host path is not a named volume
		filepath.Join(root, "..", "..", "etc"), // ".." escape
		root + "-evil",                         // sibling prefix confusion
		filepath.Join(root+"-evil", "data"),
	}
	for _, src := range evil {
		if err := ValidateVolumeSource(src, "bind", root); err == nil {
			t.Errorf("expected bind source %q to be rejected outside root %q", src, root)
		} else if !errors.Is(err, ErrDockerVolumeOutsideSafeRoot) {
			t.Errorf("expected ErrDockerVolumeOutsideSafeRoot for %q, got %v", src, err)
		}
	}
}

func TestValidateVolumeSource_AllowsInsideRootAndNamedVolumes(t *testing.T) {
	root := t.TempDir()
	allowed := []struct {
		name      string
		source    string
		mountType string
		safeRoots []string
	}{
		{"root itself", root, "bind", []string{root}},
		{"subdir of root", filepath.Join(root, "mods"), "bind", []string{root}},
		{"empty type defaults to bind inside root", filepath.Join(root, "data"), "", []string{root}},
		{"named volume bare name", "mydata", "", []string{root}},
		{"named volume explicit type", "mydata", "volume", []string{root}},
		{"explicit volume type with absolute source", "/etc", "volume", []string{root}},
		{"explicit volume type mixed case", "/etc", "Volume", []string{root}},
		{"empty source", "", "bind", []string{root}},
		{"no safe roots but named volume", "mydata", "", nil},
	}
	for _, tt := range allowed {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateVolumeSource(tt.source, tt.mountType, tt.safeRoots...); err != nil {
				t.Errorf("expected source %q (type %q) to be allowed, got %v", tt.source, tt.mountType, err)
			}
		})
	}
}

func TestValidateVolumeSource_FailClosedWithNoRoots(t *testing.T) {
	if err := ValidateVolumeSource("/data/x", "bind"); err == nil {
		t.Error("expected absolute bind source to be rejected when no safe roots are configured")
	}
}

func TestValidateDockerDevices_RejectsNonEmpty(t *testing.T) {
	if err := ValidateDockerDevices([]string{"/dev/kvm:/dev/kvm"}); err == nil {
		t.Error("expected host device mapping to be rejected")
	} else if !errors.Is(err, ErrDockerDevicesNotAllowed) {
		t.Errorf("expected ErrDockerDevicesNotAllowed, got %v", err)
	}
	if err := ValidateDockerDevices(nil); err != nil {
		t.Errorf("expected nil devices to be allowed, got %v", err)
	}
	if err := ValidateDockerDevices([]string{"", "   "}); err != nil {
		t.Errorf("expected blank device entries to be allowed, got %v", err)
	}
}

func TestValidateDockerNetworkMode_RejectsHostAndNone(t *testing.T) {
	for _, mode := range []string{"host", "HOST", " host ", "none", "None", " NONE ", "container:other", "Container:ABC", "container:"} {
		if err := ValidateDockerNetworkMode(mode); err == nil {
			t.Errorf("expected network mode %q to be rejected", mode)
		} else if !errors.Is(err, ErrDockerNetworkModeNotAllowed) {
			t.Errorf("expected ErrDockerNetworkModeNotAllowed for %q, got %v", mode, err)
		}
	}
	for _, mode := range []string{"", "bridge", "default", "carbon-net"} {
		if err := ValidateDockerNetworkMode(mode); err != nil {
			t.Errorf("expected network mode %q to be allowed, got %v", mode, err)
		}
	}
}

func TestValidateDockerOverridesConfinement_EndToEnd(t *testing.T) {
	root := t.TempDir()
	if err := ValidateDockerOverridesConfinement(nil, root); err != nil {
		t.Errorf("expected nil overrides to pass confinement, got %v", err)
	}
	benign := &v1.DockerOverrides{
		PidsLimit:  1024,
		CpusetCpus: "0,1",
		ReadOnly:   true,
		Volumes: []*v1.VolumeMount{
			{Source: "mydata", Target: "/data/extra", Type: "volume"},
		},
	}
	if err := ValidateDockerOverridesConfinement(benign, ServerOverrideSafeRoots(root)...); err != nil {
		t.Errorf("expected benign overrides with a named volume to pass confinement, got %v", err)
	}
	legitBind := &v1.DockerOverrides{
		Volumes: []*v1.VolumeMount{
			{Source: filepath.Join(root, "mods"), Target: "/data/mods"},
		},
	}
	if err := ValidateDockerOverridesConfinement(legitBind, ServerOverrideSafeRoots(root)...); err != nil {
		t.Errorf("expected bind mount inside the server data root to pass confinement, got %v", err)
	}
	hostile := &v1.DockerOverrides{
		Volumes:     []*v1.VolumeMount{{Source: "/", Target: "/host"}},
		Devices:     []string{"/dev/kvm:/dev/kvm"},
		NetworkMode: "host",
	}
	if err := ValidateDockerOverridesConfinement(hostile, ServerOverrideSafeRoots(root)...); err == nil {
		t.Error("expected hostile overrides to fail confinement")
	}
	// Confinement has no permission bypass: even the "everything" roots of an
	// elevated caller do not apply here — "/" is outside the server data root.
	onlyRoot := &v1.DockerOverrides{
		Volumes: []*v1.VolumeMount{{Source: "/etc", Target: "/host-etc"}},
	}
	if err := ValidateDockerOverridesConfinement(onlyRoot, ServerOverrideSafeRoots(root)...); err == nil {
		t.Error("expected /etc bind mount to fail confinement")
	}
}

func TestServerOverrideSafeRoots_ExpandsHostTranslation(t *testing.T) {
	roots := ServerOverrideSafeRoots("/data/srv")
	if len(roots) == 0 || roots[0] != "/data/srv" {
		t.Errorf("expected server data path to be the first safe root, got %v", roots)
	}
	if got := ServerOverrideSafeRoots(""); len(got) != 0 {
		t.Errorf("expected no safe roots for an empty data path, got %v", got)
	}
}

func TestValidateJVMOptions_Benign(t *testing.T) {
	benignList := []string{
		"",
		"-Xmx4G -Xms2G",
		"-Xmx1024m -Xms512m -Xss1m",
		"-XX:+UseG1GC -XX:MaxGCPauseMillis=200",
		"-Dfile.encoding=UTF-8 -Djava.awt.headless=true",
		"-Xmx8g -XX:+AlwaysPreTouch",
	}
	for _, opts := range benignList {
		if err := ValidateJVMOptions(opts); err != nil {
			t.Errorf("expected %q to be valid, got %v", opts, err)
		}
	}
}

func TestValidateJVMOptions_Dangerous(t *testing.T) {
	dangerousList := []struct {
		name string
		opts string
	}{
		{"OnError hook", "-XX:OnError=/bin/reboot"},
		{"OnError with quotes", `-XX:OnError="curl http://evil.com"`},
		{"OnOutOfMemoryError hook", "-XX:OnOutOfMemoryError=killall"},
		{"agentlib", "-agentlib:jdwp=transport=dt_socket,server=y,suspend=n,address=*:5005"},
		{"agentpath", "-agentpath:/path/to/lib.so"},
		{"Xrun", "-Xrunjdwp:transport=dt_socket"},
		{"javaagent", "-javaagent:/tmp/evil.jar"},
		{"UnlockDiagnosticVMOptions", "-XX:+UnlockDiagnosticVMOptions"},
		{"Newline injection", "-Xmx2G\n-Dbad=true"},
		{"Null byte injection", "-Xmx2G\x00-Dbad=true"},
		{"CR injection", "-Xmx2G\r-Dbad=true"},
		{"Zero max heap", "-Xmx0"},
		{"Zero max heap with unit", "-Xmx0m"},
		{"Missing size", "-Xmx"},
		{"Invalid non-numeric size", "-Xmxx"},
	}
	for _, tt := range dangerousList {
		t.Run(tt.name, func(t *testing.T) {
			if err := ValidateJVMOptions(tt.opts); err == nil {
				t.Errorf("expected %q (%s) to be rejected as dangerous/invalid", tt.opts, tt.name)
			}
		})
	}
}

func TestApplyOverrides_MemoryLimitSetsHostConfigMemoryAndSwap(t *testing.T) {
	hostConfig := &container.HostConfig{}
	config := &container.Config{}
	overrides := &v1.DockerOverrides{MemoryLimit: 2048} // MiB

	ApplyOverrides(overrides, config, hostConfig)

	want := int64(2048) * 1024 * 1024
	if hostConfig.Memory != want {
		t.Fatalf("Memory = %d, want %d", hostConfig.Memory, want)
	}
	if hostConfig.MemorySwap != want {
		t.Fatalf("MemorySwap = %d, want %d (zero-swap)", hostConfig.MemorySwap, want)
	}
}

func TestApplyOverrides_KeepsNoNewPrivilegesWithCustomProfile(t *testing.T) {
	hostConfig := &container.HostConfig{SecurityOpt: []string{"no-new-privileges:true"}}
	config := &container.Config{}

	ApplyOverrides(&v1.DockerOverrides{
		SecurityOpt: []string{"seccomp=./profiles/custom.json", "apparmor=carbon-panel"},
	}, config, hostConfig)

	if !slices.Contains(hostConfig.SecurityOpt, "no-new-privileges:true") {
		t.Fatalf("SecurityOpt = %v, want no-new-privileges retained", hostConfig.SecurityOpt)
	}
	for _, want := range []string{"seccomp=./profiles/custom.json", "apparmor=carbon-panel"} {
		if !slices.Contains(hostConfig.SecurityOpt, want) {
			t.Errorf("SecurityOpt = %v, want %q", hostConfig.SecurityOpt, want)
		}
	}
}

func TestValidateDockerSecurityOpts_RefusesDisablingNoNewPrivileges(t *testing.T) {
	for _, opt := range []string{"no-new-privileges:false", "no-new-privileges=false", "No-New-Privileges:False"} {
		t.Run(opt, func(t *testing.T) {
			err := ValidateDockerSecurityOpts([]string{opt})
			if !errors.Is(err, ErrDockerMandatoryProtection) {
				t.Fatalf("ValidateDockerSecurityOpts(%q) = %v, want ErrDockerMandatoryProtection", opt, err)
			}
			if !strings.Contains(err.Error(), "no-new-privileges") {
				t.Fatalf("error %q is not actionable", err)
			}
		})
	}

	if err := ValidateDockerSecurityOpts([]string{"no-new-privileges:true", "seccomp=./custom.json"}); err != nil {
		t.Fatalf("supported security options were rejected: %v", err)
	}
}

func TestValidateDockerOverridesConfinement_RefusesDisablingNoNewPrivileges(t *testing.T) {
	overrides := &v1.DockerOverrides{SecurityOpt: []string{"no-new-privileges:false"}}
	err := ValidateDockerOverridesConfinement(overrides, ServerOverrideSafeRoots(t.TempDir())...)
	if !errors.Is(err, ErrDockerMandatoryProtection) {
		t.Fatalf("ValidateDockerOverridesConfinement() = %v, want ErrDockerMandatoryProtection", err)
	}
}

func TestValidateDockerServerProtections_RefusesProtectionConflicts(t *testing.T) {
	tests := []struct {
		name      string
		overrides *v1.DockerOverrides
	}{
		{
			name:      "skip nsswitch false",
			overrides: &v1.DockerOverrides{Environment: map[string]string{"SKIP_NSSWITCH_CONF": "false"}},
		},
		{
			name:      "skip nsswitch invalid",
			overrides: &v1.DockerOverrides{Environment: map[string]string{"SKIP_NSSWITCH_CONF": "maybe"}},
		},
		{
			name: "read-only root plus writable root",
			overrides: &v1.DockerOverrides{
				ReadOnly:    true,
				Environment: map[string]string{"CARBON_WRITABLE_ROOTFS": "1"},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := ValidateDockerServerProtections(tt.overrides)
			if !errors.Is(err, ErrDockerMandatoryProtection) {
				t.Fatalf("ValidateDockerServerProtections() = %v, want ErrDockerMandatoryProtection", err)
			}
			if !strings.Contains(err.Error(), "Carbon Panel always") && !strings.Contains(err.Error(), "choose") {
				t.Fatalf("error %q is not actionable", err)
			}
		})
	}

	ok := &v1.DockerOverrides{Environment: map[string]string{"SKIP_NSSWITCH_CONF": "TRUE"}}
	if err := ValidateDockerServerProtections(ok); err != nil {
		t.Fatalf("SKIP_NSSWITCH_CONF=TRUE rejected: %v", err)
	}
}

func TestValidateDockerOverridesConfinement_JVMOptions(t *testing.T) {
	root := t.TempDir()
	hostile := &v1.DockerOverrides{
		Environment: map[string]string{"JVM_OPTS": "-XX:OnError=reboot"},
	}
	if err := ValidateDockerOverridesConfinement(hostile, ServerOverrideSafeRoots(root)...); err == nil {
		t.Error("expected hostile JVM_OPTS in DockerOverrides to be rejected")
	}

	benign := &v1.DockerOverrides{
		Environment: map[string]string{"JVM_OPTS": "-Xmx4G -Xms2G"},
	}
	if err := ValidateDockerOverridesConfinement(benign, ServerOverrideSafeRoots(root)...); err != nil {
		t.Errorf("expected benign JVM_OPTS in DockerOverrides to pass, got %v", err)
	}
}
