// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package docker

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	models "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/nodestorage"
	"github.com/moby/moby/api/types/container"
)

func quotaDaemon(driver string, rootless, userns, xfs bool) *DaemonEnforcement {
	return &DaemonEnforcement{
		Rootless:                    rootless,
		UsernsRemap:                 userns,
		StorageDriver:               driver,
		WritableLayerQuotaSupported: driver == "overlay2" && xfs && !rootless && !userns,
	}
}

func TestApplyDiskQuotaIfSupportedAppliesOnOverlay2XFS(t *testing.T) {
	hc := &container.HostConfig{}
	capability, err := ApplyDiskQuotaIfSupported(hc, 512, true, quotaDaemon("overlay2", false, false, true))
	if err != nil {
		t.Fatalf("ApplyDiskQuotaIfSupported() error = %v", err)
	}
	if !capability.Supported || !capability.Applied {
		t.Fatalf("capability = %+v, want supported and applied", capability)
	}
	if got := hc.StorageOpt["size"]; got != "512M" {
		t.Fatalf("StorageOpt size = %q, want 512M", got)
	}
}

func TestApplyDiskQuotaIfSupportedFailsClosed(t *testing.T) {
	cases := []struct {
		name     string
		driver   string
		rootless bool
		userns   bool
		xfs      bool
		want     string
	}{
		{name: "vfs", driver: "vfs", want: DiskQuotaReasonStorageDriver},
		{name: "overlay2 without xfs", driver: "overlay2", want: DiskQuotaReasonBackingFilesystem},
		{name: "rootless", driver: "overlay2", rootless: true, xfs: true, want: DiskQuotaReasonRootless},
		{name: "userns", driver: "overlay2", userns: true, xfs: true, want: DiskQuotaReasonUsernsRemap},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			hc := &container.HostConfig{}
			capability, err := ApplyDiskQuotaIfSupported(hc, 1024, true, quotaDaemon(tc.driver, tc.rootless, tc.userns, tc.xfs))
			if err == nil {
				t.Fatal("ApplyDiskQuotaIfSupported() error = nil, want unsupported")
			}
			if capability.Supported || capability.Applied {
				t.Fatalf("capability = %+v, want unsupported and not applied", capability)
			}
			if capability.Reason != tc.want {
				t.Fatalf("reason = %q, want %q", capability.Reason, tc.want)
			}
			if _, ok := hc.StorageOpt["size"]; ok {
				t.Fatal("storage-opt size was set for an unsupported daemon")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want reason %q", err, tc.want)
			}
		})
	}
}

func TestApplyDiskQuotaIfSupportedReadOnlyAndUnset(t *testing.T) {
	hc := &container.HostConfig{}
	capability, err := ApplyDiskQuotaIfSupported(hc, 1024, false, nil)
	if err != nil {
		t.Fatalf("read-only root error = %v, want nil", err)
	}
	if capability.Applied || capability.Reason != DiskQuotaReasonReadOnlyRootFS {
		t.Fatalf("read-only capability = %+v", capability)
	}

	capability, err = ApplyDiskQuotaIfSupported(hc, 0, true, nil)
	if err != nil {
		t.Fatalf("unset quota error = %v, want nil", err)
	}
	if capability.Applied || capability.Reason != DiskQuotaReasonNotRequested {
		t.Fatalf("unset capability = %+v", capability)
	}
}

func TestCreateContainerAppliesWritableQuotaWhenSupported(t *testing.T) {
	f := &recreateFixture{
		imagePresent: true,
		infoJSON: `{"Driver":"overlay2","DriverStatus":[["Backing Filesystem","xfs"]],` +
			`"MemoryLimit":true,"SwapLimit":true,"PidsLimit":true,` +
			`"SecurityOptions":["name=seccomp,profile=default"],"CgroupVersion":"2"}`,
	}
	dockerClient := newRecreateClient(t, f)
	dockerClient.host = "tcp://fixture.invalid:2375"
	dockerClient.nodeStorage = nodestorage.NodeInfo{Name: "local-node", IsLocal: true}
	dockerClient.config = ClientConfig{ContainerWritableMB: 512}

	server := &models.Server{
		ID:          "srv-1",
		Port:        25565,
		DataPath:    t.TempDir(),
		DockerImage: "itzg/minecraft-server:java21",
		Memory:      1024,
		DockerOverrides: &v1.DockerOverrides{
			Environment: map[string]string{writableRootfsEnv: "1"},
		},
	}
	id, err := dockerClient.CreateContainer(context.Background(), server, &models.ServerConfig{})
	if err != nil {
		t.Fatalf("CreateContainer() error = %v", err)
	}
	if id != "replacement" {
		t.Fatalf("container id = %q, want replacement", id)
	}
	f.mu.Lock()
	body := append([]byte(nil), f.createBody...)
	f.mu.Unlock()
	var request struct {
		HostConfig struct {
			StorageOpt map[string]string `json:"StorageOpt"`
		} `json:"HostConfig"`
	}
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatalf("decode create body: %v", err)
	}
	if got := request.HostConfig.StorageOpt["size"]; got != "512M" {
		t.Fatalf("create StorageOpt size = %q, want 512M; body=%s", got, body)
	}
}

func TestCreateContainerRefusesWritableQuotaWhenUnsupported(t *testing.T) {
	f := &recreateFixture{
		imagePresent: true,
		infoJSON:     `{"Driver":"vfs","MemoryLimit":true,"SwapLimit":true,"PidsLimit":true}`,
	}
	dockerClient := newRecreateClient(t, f)
	dockerClient.host = "tcp://fixture.invalid:2375"
	dockerClient.nodeStorage = nodestorage.NodeInfo{Name: "local-node", IsLocal: true}
	dockerClient.config = ClientConfig{ContainerWritableMB: 1024}

	server := &models.Server{
		ID:          "srv-1",
		Port:        25565,
		DataPath:    t.TempDir(),
		DockerImage: "itzg/minecraft-server:java21",
		Memory:      1024,
		DockerOverrides: &v1.DockerOverrides{
			Environment: map[string]string{writableRootfsEnv: "1"},
		},
	}
	_, err := dockerClient.CreateContainer(context.Background(), server, &models.ServerConfig{})
	if err == nil {
		t.Fatal("CreateContainer() error = nil, want unsupported quota")
	}
	if !strings.Contains(err.Error(), DiskQuotaReasonStorageDriver) || !strings.Contains(err.Error(), "not enforceable") {
		t.Fatalf("CreateContainer() error = %v, want explicit unsupported capability", err)
	}
	for _, call := range f.snapshot() {
		if strings.Contains(call, "/containers/create") {
			t.Fatalf("container was created despite an unenforceable quota: %q", call)
		}
	}
}
