// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package module

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/activity"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"github.com/stretchr/testify/require"
)

func hostExtensionTemplate(id string) *storage.ModuleTemplate {
	return &storage.ModuleTemplate{
		ID: id, Name: id, DockerImage: "example/extension:test",
		Type: storage.ModuleTemplateTypeCustom,
		Metadata: map[string]string{
			docker.ModuleSecurityProfileMetadataKey: docker.ModuleProfileHostExtension,
		},
	}
}

func baselineTemplate(id string) *storage.ModuleTemplate {
	return &storage.ModuleTemplate{
		ID: id, Name: id, DockerImage: "example/baseline:test",
		Type: storage.ModuleTemplateTypeCustom,
	}
}

func decodeApproval(t *testing.T, raw string) HostExtensionApproval {
	t.Helper()
	var approval HostExtensionApproval
	require.NoError(t, json.Unmarshal([]byte(raw), &approval))
	return approval
}

func TestHostExtensionProvisioningRequiresMatchingMarker(t *testing.T) {
	hostTemplate := hostExtensionTemplate("host-tmpl")
	baseline := baselineTemplate("baseline-tmpl")
	validRaw, ok := BuildHostExtensionApproval(hostTemplate, "user-1", "operator", false)
	require.True(t, ok)

	cases := []struct {
		name     string
		template *storage.ModuleTemplate
		marker   string
		granted  bool
		reason   string
	}{
		{name: "baseline needs no marker", template: baseline},
		{name: "host missing marker", template: hostTemplate, reason: HostExtensionDenialApprovalMissing},
		{name: "host valid marker", template: hostTemplate, marker: validRaw},
		{name: "host fresh user grant", template: hostTemplate, granted: true},
		{name: "host malformed marker", template: hostTemplate, marker: "{", reason: HostExtensionDenialApprovalMalformed},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mod := &storage.Module{ID: "mod-1", TemplateID: tc.template.ID, ServerID: "srv-1", HostExtensionApproval: tc.marker}
			denial := checkHostExtensionProvisioning(mod, tc.template, tc.granted)
			if tc.reason == "" {
				require.Nil(t, denial)
				return
			}
			require.NotNil(t, denial)
			require.Equal(t, tc.reason, denial.Reason)
			require.Equal(t, "mod-1", denial.ModuleID)
			require.Equal(t, "srv-1", denial.ServerID)
			require.Equal(t, tc.template.ID, denial.TemplateID)
		})
	}
}

func TestHostExtensionProvisioningRejectsStaleMarkerFields(t *testing.T) {
	template := hostExtensionTemplate("host-tmpl")
	validRaw, ok := BuildHostExtensionApproval(template, "user-1", "operator", false)
	require.True(t, ok)

	mutate := func(t *testing.T, change func(*HostExtensionApproval)) string {
		t.Helper()
		approval := decodeApproval(t, validRaw)
		change(&approval)
		raw, err := json.Marshal(approval)
		require.NoError(t, err)
		return string(raw)
	}

	cases := []struct {
		name   string
		marker string
		reason string
	}{
		{name: "wrong scope", marker: mutate(t, func(a *HostExtensionApproval) { a.Scope = "other" }), reason: HostExtensionDenialScopeMismatch},
		{name: "other template", marker: mutate(t, func(a *HostExtensionApproval) { a.TemplateID = "other" }), reason: HostExtensionDenialTemplateMismatch},
		{name: "other profile", marker: mutate(t, func(a *HostExtensionApproval) { a.Profile = docker.ModuleProfileHardened }), reason: HostExtensionDenialProfileMismatch},
		{name: "stale digest", marker: mutate(t, func(a *HostExtensionApproval) { a.Digest = "deadbeef" }), reason: HostExtensionDenialDigestMismatch},
		{name: "no actor", marker: mutate(t, func(a *HostExtensionApproval) { a.ActorID = "" }), reason: HostExtensionDenialActorMissing},
		{name: "no timestamp", marker: mutate(t, func(a *HostExtensionApproval) { a.ApprovedAt = time.Time{} }), reason: HostExtensionDenialTimestampMissing},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mod := &storage.Module{ID: "mod-1", TemplateID: template.ID, ServerID: "srv-1", HostExtensionApproval: tc.marker}
			denial := checkHostExtensionProvisioning(mod, template, false)
			require.NotNil(t, denial)
			require.Equal(t, tc.reason, denial.Reason)
		})
	}
}

func TestApprovalDigestChangesWithProfile(t *testing.T) {
	template := hostExtensionTemplate("host-tmpl")
	before := HostExtensionProfileDigest(template)
	template.Metadata[docker.ModuleSecurityProfileMetadataKey] = docker.ModuleProfileHardened
	after := HostExtensionProfileDigest(template)
	require.NotEqual(t, before, after)

	template = hostExtensionTemplate("host-tmpl")
	beforeImage := HostExtensionProfileDigest(template)
	template.DockerImage = "example/extension:other"
	require.NotEqual(t, beforeImage, HostExtensionProfileDigest(template))
}

func TestMigrateHostExtensionApprovalsGrandfathersOnlyProvisionedModules(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.CreateServer(ctx, &storage.Server{ID: "srv", Name: "server", NodeID: "local", Status: storage.StatusStopped}))
	require.NoError(t, store.CreateModuleTemplate(ctx, hostExtensionTemplate("host-tmpl")))
	require.NoError(t, store.CreateModuleTemplate(ctx, baselineTemplate("baseline-tmpl")))

	alreadyProvisioned := &storage.Module{
		ID: "host-provisioned", Name: "extension", ServerID: "srv", TemplateID: "host-tmpl",
		NodeID: "local", ContainerID: "live-container", Status: storage.ModuleStatusRunning,
	}
	neverProvisioned := &storage.Module{
		ID: "host-never", Name: "extension", ServerID: "srv", TemplateID: "host-tmpl",
		NodeID: "local", Status: storage.ModuleStatusStopped,
	}
	baseline := &storage.Module{
		ID: "baseline", Name: "baseline", ServerID: "srv", TemplateID: "baseline-tmpl",
		NodeID: "local", ContainerID: "baseline-container", Status: storage.ModuleStatusRunning,
	}
	require.NoError(t, store.CreateModule(ctx, alreadyProvisioned))
	require.NoError(t, store.CreateModule(ctx, neverProvisioned))
	require.NoError(t, store.CreateModule(ctx, baseline))

	require.NoError(t, MigrateHostExtensionApprovals(ctx, store, logger.New()))

	got, err := store.GetModule(ctx, alreadyProvisioned.ID)
	require.NoError(t, err)
	approval := decodeApproval(t, got.HostExtensionApproval)
	require.True(t, approval.Legacy)
	require.Equal(t, HostExtensionProvisionScope, approval.Scope)
	require.Equal(t, HostExtensionLegacyActorID, approval.ActorID)
	require.Equal(t, HostExtensionLegacyActorName, approval.ActorName)
	require.Equal(t, "host-tmpl", approval.TemplateID)

	got, err = store.GetModule(ctx, neverProvisioned.ID)
	require.NoError(t, err)
	require.Empty(t, got.HostExtensionApproval, "a module without provisioning history must need a fresh grant")

	got, err = store.GetModule(ctx, baseline.ID)
	require.NoError(t, err)
	require.Empty(t, got.HostExtensionApproval, "baseline modules are unaffected")
}

func TestMigrateHostExtensionApprovalsLeavesExistingMarkerAndFailsClosedOnMissingTemplate(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.CreateServer(ctx, &storage.Server{ID: "srv", Name: "server", NodeID: "local", Status: storage.StatusStopped}))
	require.NoError(t, store.CreateModuleTemplate(ctx, hostExtensionTemplate("host-tmpl")))

	existing := &storage.Module{
		ID: "existing", Name: "extension", ServerID: "srv", TemplateID: "host-tmpl",
		NodeID: "local", ContainerID: "live", Status: storage.ModuleStatusRunning,
		HostExtensionApproval: "keep-me",
	}
	unresolved := &storage.Module{
		ID: "unresolved", Name: "extension", ServerID: "srv", TemplateID: "missing-tmpl",
		NodeID: "local", ContainerID: "live", Status: storage.ModuleStatusRunning,
	}
	require.NoError(t, store.CreateModule(ctx, existing))
	require.NoError(t, store.CreateModule(ctx, unresolved))

	err := MigrateHostExtensionApprovals(ctx, store, logger.New())
	require.Error(t, err)

	got, getErr := store.GetModule(ctx, existing.ID)
	require.NoError(t, getErr)
	require.Equal(t, "keep-me", got.HostExtensionApproval)
	got, getErr = store.GetModule(ctx, unresolved.ID)
	require.NoError(t, getErr)
	require.Empty(t, got.HostExtensionApproval, "unresolved profile must fail closed")
}

// The preflight form audits the same denial but leaves the module row alone,
// so a staged batch can be refused before any live mutation. The enforcing
// form keeps its existing "leave the module stopped" behavior.
func TestCheckHostExtensionProvisioningIsReadOnlyAndAudits(t *testing.T) {
	ctx := context.Background()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })
	require.NoError(t, store.CreateServer(ctx, &storage.Server{ID: "srv", Name: "server", NodeID: "local", Status: storage.StatusStopped}))
	require.NoError(t, store.CreateModuleTemplate(ctx, hostExtensionTemplate("host-tmpl")))
	require.NoError(t, store.CreateModule(ctx, &storage.Module{
		ID: "host-preflight", Name: "extension", ServerID: "srv", TemplateID: "host-tmpl",
		NodeID: "local", ContainerID: "live", Status: storage.ModuleStatusRunning,
	}))

	err := CheckHostExtensionProvisioning(ctx, store, "host-preflight", logger.New())
	require.Error(t, err)
	require.True(t, IsHostExtensionProvisioningDenied(err))
	requireAuditDenial(t, store, "host-preflight", HostExtensionDenialApprovalMissing)

	got, getErr := store.GetModule(ctx, "host-preflight")
	require.NoError(t, getErr)
	require.Equal(t, storage.ModuleStatusRunning, got.Status, "the read-only preflight must not write the module row")

	err = EnforceHostExtensionProvisioning(ctx, store, "host-preflight", logger.New())
	require.Error(t, err)
	got, getErr = store.GetModule(ctx, "host-preflight")
	require.NoError(t, getErr)
	require.Equal(t, storage.ModuleStatusStopped, got.Status, "the enforcing gate keeps leaving a denial stopped")
}

func TestReconcileMissingHostExtensionContainerDeniedWithoutApproval(t *testing.T) {
	daemon := newModuleDaemon()
	daemon.setEmpty()
	manager, store := newDriftFixture(t, daemon)
	_, mod := seedHostExtensionSidecar(t, store, "host-missing", "gone", storage.ModuleStatusRunning)

	outcome, err := manager.ReconcileModule(context.Background(), mod.ID)
	require.Error(t, err)
	require.True(t, IsHostExtensionProvisioningDenied(err))
	require.Equal(t, ReconcileSkipped, outcome)

	creates, deletes, volumeDeletes := daemon.snapshot()
	require.Zero(t, creates, "denial must not create a container")
	require.Zero(t, deletes)
	require.Zero(t, volumeDeletes)

	got, getErr := store.GetModule(context.Background(), mod.ID)
	require.NoError(t, getErr)
	require.Equal(t, storage.ModuleStatusStopped, got.Status, "denied module must be left stopped")
	requireAuditDenial(t, store, mod.ID, HostExtensionDenialApprovalMissing)
}

func TestReconcileMissingHostExtensionContainerRecreatesWithMatchingApproval(t *testing.T) {
	daemon := newModuleDaemon()
	daemon.setEmpty()
	manager, store := newDriftFixture(t, daemon)
	_, mod := seedHostExtensionSidecar(t, store, "host-approved", "gone", storage.ModuleStatusRunning)
	template, err := store.GetModuleTemplate(context.Background(), mod.TemplateID)
	require.NoError(t, err)
	approval, ok := BuildHostExtensionApproval(template, "user-1", "operator", false)
	require.True(t, ok)
	require.NoError(t, store.UpdateModuleHostExtensionApproval(context.Background(), mod.ID, approval))

	outcome, err := manager.ReconcileModule(context.Background(), mod.ID)
	require.NoError(t, err)
	require.Equal(t, ReconcileRecreated, outcome)
	creates, _, _ := daemon.snapshot()
	require.GreaterOrEqual(t, creates, 1, "a matching marker allows the background restore")
}

func TestRecreateHostExtensionDeniedWithoutApproval(t *testing.T) {
	daemon := newModuleDaemon()
	daemon.setRunning("old-container", "/carbon-panel-module-host-recreate", 0)
	manager, store := newDriftFixture(t, daemon)
	_, mod := seedHostExtensionSidecar(t, store, "host-recreate", "old-container", storage.ModuleStatusRunning)

	err := manager.RecreateModule(context.Background(), mod.ID)
	require.Error(t, err)
	require.True(t, IsHostExtensionProvisioningDenied(err))

	creates, deletes, volumeDeletes := daemon.snapshot()
	require.Zero(t, creates)
	require.Zero(t, deletes)
	require.Zero(t, volumeDeletes)
	require.Zero(t, daemon.stopCount(), "denial must not stop or remove the existing container")
	requireAuditDenial(t, store, mod.ID, HostExtensionDenialApprovalMissing)
}

func TestEventHookStartHostExtensionDeniedWithoutApproval(t *testing.T) {
	daemon := newModuleDaemon()
	daemon.setEmpty()
	manager, store := newDriftFixture(t, daemon)
	server, mod := seedHostExtensionSidecar(t, store, "host-hook", "", storage.ModuleStatusStopped)

	manager.executeHook(context.Background(), mod, &v1.ModuleEventHook{
		Event:  v1.TriggeredEventType_TRIGGERED_EVENT_TYPE_SERVER_START,
		Action: v1.ModuleEventAction_MODULE_EVENT_ACTION_START,
	}, server.ID)

	creates, deletes, volumeDeletes := daemon.snapshot()
	require.Zero(t, creates, "an event hook must not provision an unapproved host-extension module")
	require.Zero(t, deletes)
	require.Zero(t, volumeDeletes)
	got, err := store.GetModule(context.Background(), mod.ID)
	require.NoError(t, err)
	require.Equal(t, storage.ModuleStatusStopped, got.Status)
	requireAuditDenial(t, store, mod.ID, HostExtensionDenialApprovalMissing)
}

func TestReconcileMissingBaselineContainerNeedsNoApproval(t *testing.T) {
	daemon := newModuleDaemon()
	daemon.setEmpty()
	manager, store := newDriftFixture(t, daemon)
	_, mod := seedBaselineSidecar(t, store, "baseline-missing", "gone", storage.ModuleStatusRunning)

	outcome, err := manager.ReconcileModule(context.Background(), mod.ID)
	require.NoError(t, err)
	require.Equal(t, ReconcileRecreated, outcome)
	creates, _, _ := daemon.snapshot()
	require.GreaterOrEqual(t, creates, 1, "baseline modules keep their existing behavior")
}

// seedHostExtensionSidecar creates a server and a module whose template names
// the host-extension profile.
func seedHostExtensionSidecar(t *testing.T, store *storage.Store, moduleID, containerID string, status storage.ModuleStatus) (*storage.Server, *storage.Module) {
	t.Helper()
	return seedSidecarWithTemplate(t, store, moduleID, containerID, status, hostExtensionTemplate(moduleID+"-template"))
}

func seedBaselineSidecar(t *testing.T, store *storage.Store, moduleID, containerID string, status storage.ModuleStatus) (*storage.Server, *storage.Module) {
	t.Helper()
	return seedSidecarWithTemplate(t, store, moduleID, containerID, status, baselineTemplate(moduleID+"-template"))
}

func seedSidecarWithTemplate(t *testing.T, store *storage.Store, moduleID, containerID string, status storage.ModuleStatus, template *storage.ModuleTemplate) (*storage.Server, *storage.Module) {
	t.Helper()
	server := &storage.Server{
		ID: moduleID + "-server", Name: "server", Status: storage.StatusRunning, NodeID: "local",
		ModLoader: storage.ModLoaderVanilla, MCVersion: "1.21", DataPath: t.TempDir(),
	}
	require.NoError(t, store.DB().Create(server).Error)
	require.NoError(t, store.DB().Create(template).Error)
	mod := &storage.Module{
		ID: moduleID, Name: "extension", ServerID: server.ID, NodeID: "local",
		TemplateID: template.ID, ContainerID: containerID, Status: status,
	}
	require.NoError(t, store.DB().Create(mod).Error)
	return server, mod
}

func requireAuditDenial(t *testing.T, store *storage.Store, moduleID, reason string) {
	t.Helper()
	var rows []storage.ActivityLog
	require.NoError(t, store.DB().Where("event = ? AND subject_id = ?", activity.EventModuleHostExtensionProvisionDenied, moduleID).Find(&rows).Error)
	require.NotEmpty(t, rows, "denial must be written to the activity audit trail")
	var props map[string]string
	require.NoError(t, json.Unmarshal([]byte(rows[0].Properties), &props))
	require.Equal(t, moduleID, props["module_id"])
	require.Equal(t, reason, props["reason"])
	require.NotEmpty(t, props["template_id"])
	require.NotEmpty(t, props["server_id"])
}
