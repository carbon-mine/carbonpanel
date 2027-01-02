// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package module

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"carbonmine.dev/panel/internal/activity"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
)

const (
	// HostExtensionProvisionScope is the persisted approval scope. It records
	// consent for provisioning a module from the named host-extension profile,
	// not a second permission scheme.
	HostExtensionProvisionScope = "host_extension_provision"

	// HostExtensionLegacyActorID attributes the one-time startup marker for a
	// module that was already provisioned before this gate existed.
	HostExtensionLegacyActorID   = "system"
	HostExtensionLegacyActorName = "legacy-migration"

	// hostExtensionApprovalPolicyVersion invalidates markers when the digest
	// policy changes, even if the template id and profile look unchanged.
	hostExtensionApprovalPolicyVersion = 1
)

// Reasons recorded on a host-extension provisioning denial. They are part of
// the audit properties and the returned error, so keep them stable.
const (
	HostExtensionDenialApprovalMissing    = "approval_missing"
	HostExtensionDenialApprovalMalformed  = "approval_malformed"
	HostExtensionDenialScopeMismatch      = "approval_scope_mismatch"
	HostExtensionDenialTemplateMismatch   = "approval_template_mismatch"
	HostExtensionDenialProfileMismatch    = "approval_profile_mismatch"
	HostExtensionDenialDigestMismatch     = "approval_digest_mismatch"
	HostExtensionDenialActorMissing       = "approval_actor_missing"
	HostExtensionDenialTimestampMissing   = "approval_timestamp_missing"
	HostExtensionDenialTemplateUnresolved = "template_unresolved"
	HostExtensionDenialModuleUnresolved   = "module_unresolved"
)

// HostExtensionApproval is the persisted module-scoped marker. It is bound to
// the template id and the named profile digest so a template/profile change
// invalidates the grant instead of silently reusing it.
type HostExtensionApproval struct {
	Scope      string    `json:"scope"`
	TemplateID string    `json:"template_id"`
	Profile    string    `json:"profile"`
	Digest     string    `json:"digest"`
	ActorID    string    `json:"actor_id"`
	ActorName  string    `json:"actor_name,omitempty"`
	ApprovedAt time.Time `json:"approved_at"`
	Legacy     bool      `json:"legacy,omitempty"`
}

// HostExtensionProvisioningDeniedError is returned when a host-extension module
// needs a container provision/recreate but no current approval is persisted.
// It carries the identifiers needed by the audit trail and by an operator
// looking at why a module stayed stopped.
type HostExtensionProvisioningDeniedError struct {
	ModuleID   string
	TemplateID string
	ServerID   string
	Reason     string
}

func (e *HostExtensionProvisioningDeniedError) Error() string {
	return fmt.Sprintf("host-extension provisioning for module %s is denied: %s", e.ModuleID, e.Reason)
}

// IsHostExtensionProvisioningDenied reports whether err is the fail-closed
// background/user denial for a host-extension provision or recreate.
func IsHostExtensionProvisioningDenied(err error) bool {
	var denied *HostExtensionProvisioningDeniedError
	return errors.As(err, &denied)
}

// HostExtensionProfileDigest binds an approval to the resolved template
// identity and named profile. Security-relevant template fields are included,
// so swapping the image or widening the exception invalidates the marker. The
// policy version is included so a future digest rule invalidates older markers
// rather than reusing them.
func HostExtensionProfileDigest(template *storage.ModuleTemplate) string {
	if template == nil {
		return ""
	}
	identity := strings.Join([]string{
		fmt.Sprintf("v%d", hostExtensionApprovalPolicyVersion),
		template.ID,
		docker.ModuleSecurityProfile(template),
		strings.TrimSpace(template.DockerImage),
		strings.TrimSpace(template.Metadata[docker.ModuleSecurityCapAddMetadataKey]),
		strings.TrimSpace(template.Metadata[docker.ModuleSecurityWritableRootMetadataKey]),
	}, "\x00")
	sum := sha256.Sum256([]byte(identity))
	return hex.EncodeToString(sum[:])
}

// BuildHostExtensionApproval renders a marker for a template that resolves to
// the named host-extension profile. It returns false for every other template
// so callers never write a marker for the hardened baseline.
func BuildHostExtensionApproval(template *storage.ModuleTemplate, actorID, actorName string, legacy bool) (string, bool) {
	if template == nil || docker.ModuleSecurityProfile(template) != docker.ModuleProfileHostExtension {
		return "", false
	}
	raw, err := json.Marshal(HostExtensionApproval{
		Scope:      HostExtensionProvisionScope,
		TemplateID: template.ID,
		Profile:    docker.ModuleProfileHostExtension,
		Digest:     HostExtensionProfileDigest(template),
		ActorID:    strings.TrimSpace(actorID),
		ActorName:  strings.TrimSpace(actorName),
		ApprovedAt: time.Now().UTC(),
		Legacy:     legacy,
	})
	if err != nil {
		// The struct is fixed and contains no unsupported values; this branch is
		// unreachable but keeps the helper fail-closed if it ever changes.
		return "", false
	}
	return string(raw), true
}

type hostExtensionGrantContextKey struct{}

// WithHostExtensionProvisioningGrant marks a caller that has already passed the
// user-facing named-profile permission check in this request. Background
// contexts never carry it, so they must rely on the persisted marker.
func WithHostExtensionProvisioningGrant(ctx context.Context) context.Context {
	return context.WithValue(ctx, hostExtensionGrantContextKey{}, true)
}

func hasHostExtensionProvisioningGrant(ctx context.Context) bool {
	granted, _ := ctx.Value(hostExtensionGrantContextKey{}).(bool)
	return granted
}

// CheckHostExtensionProvisioning is the read-only form of
// EnforceHostExtensionProvisioning. It resolves the stored module and template,
// validates the persisted marker and writes exactly one audited denial when the
// module may not be provisioned, but never mutates a module row. A preflight
// can therefore refuse a staged batch before any live file, config or module
// row changes. Non-host-extension modules return nil unchanged.
func CheckHostExtensionProvisioning(ctx context.Context, store *storage.Store, moduleID string, log *logger.Logger) error {
	if store == nil {
		return errors.New("module store is not configured")
	}
	_, err := evaluateHostExtensionProvisioning(ctx, store, moduleID, log)
	return err
}

// EnforceHostExtensionProvisioning is the background fail-closed gate. A module
// whose template resolves to host-extension may only be provisioned or
// recreated when its persisted marker matches the current template/profile.
// Non-host-extension modules return nil unchanged. A denial is written to the
// activity trail with module, template, server and reason before returning, and
// the module is left stopped so the same unapproved create is not retried.
func EnforceHostExtensionProvisioning(ctx context.Context, store *storage.Store, moduleID string, log *logger.Logger) error {
	if store == nil {
		return errors.New("module store is not configured")
	}
	mod, err := evaluateHostExtensionProvisioning(ctx, store, moduleID, log)
	if err != nil {
		markHostExtensionProvisioningDenied(ctx, store, mod, log)
		return err
	}
	return nil
}

// evaluateHostExtensionProvisioning loads the module and template, applies the
// marker decision and audits a denial. It returns the loaded module so the
// enforcing caller can stage its status without a second lookup; a nil module
// means the row could not be loaded.
func evaluateHostExtensionProvisioning(ctx context.Context, store *storage.Store, moduleID string, log *logger.Logger) (*storage.Module, error) {
	mod, err := store.GetModule(ctx, moduleID)
	if err != nil {
		return nil, fmt.Errorf("failed to get module: %w", err)
	}
	template, err := store.GetModuleTemplate(ctx, mod.TemplateID)
	if err != nil {
		denial := newHostExtensionDenial(mod, nil, HostExtensionDenialTemplateUnresolved)
		auditHostExtensionDenial(store, denial, log)
		return mod, denial
	}
	if denial := checkHostExtensionProvisioning(mod, template, hasHostExtensionProvisioningGrant(ctx)); denial != nil {
		auditHostExtensionDenial(store, denial, log)
		return mod, denial
	}
	return mod, nil
}

func newHostExtensionDenial(mod *storage.Module, template *storage.ModuleTemplate, reason string) *HostExtensionProvisioningDeniedError {
	denial := &HostExtensionProvisioningDeniedError{Reason: reason}
	if mod != nil {
		denial.ModuleID = mod.ID
		denial.ServerID = mod.ServerID
		denial.TemplateID = mod.TemplateID
	}
	if template != nil {
		denial.TemplateID = template.ID
	}
	return denial
}

// checkHostExtensionProvisioning validates the marker against the currently
// resolved module/template. granted is only set by a user request that already
// passed the elevated permission check; it is never inferred from a marker.
func checkHostExtensionProvisioning(mod *storage.Module, template *storage.ModuleTemplate, granted bool) *HostExtensionProvisioningDeniedError {
	if mod == nil {
		return newHostExtensionDenial(nil, template, HostExtensionDenialModuleUnresolved)
	}
	if template == nil {
		return newHostExtensionDenial(mod, nil, HostExtensionDenialTemplateUnresolved)
	}
	if docker.ModuleSecurityProfile(template) != docker.ModuleProfileHostExtension {
		return nil
	}
	if granted {
		return nil
	}
	raw := strings.TrimSpace(mod.HostExtensionApproval)
	if raw == "" {
		return newHostExtensionDenial(mod, template, HostExtensionDenialApprovalMissing)
	}
	var approval HostExtensionApproval
	if err := json.Unmarshal([]byte(raw), &approval); err != nil {
		return newHostExtensionDenial(mod, template, HostExtensionDenialApprovalMalformed)
	}
	if approval.Scope != HostExtensionProvisionScope {
		return newHostExtensionDenial(mod, template, HostExtensionDenialScopeMismatch)
	}
	if approval.TemplateID != template.ID {
		return newHostExtensionDenial(mod, template, HostExtensionDenialTemplateMismatch)
	}
	if approval.Profile != docker.ModuleProfileHostExtension {
		return newHostExtensionDenial(mod, template, HostExtensionDenialProfileMismatch)
	}
	if approval.Digest != HostExtensionProfileDigest(template) {
		return newHostExtensionDenial(mod, template, HostExtensionDenialDigestMismatch)
	}
	if strings.TrimSpace(approval.ActorID) == "" {
		return newHostExtensionDenial(mod, template, HostExtensionDenialActorMissing)
	}
	if approval.ApprovedAt.IsZero() {
		return newHostExtensionDenial(mod, template, HostExtensionDenialTimestampMissing)
	}
	return nil
}

// markHostExtensionProvisioningDenied leaves the module record stopped so a
// background pass does not keep retrying the same unapproved create. It writes
// only the status column; existing containers and volumes are not stopped,
// removed or purged.
func markHostExtensionProvisioningDenied(ctx context.Context, store *storage.Store, mod *storage.Module, log *logger.Logger) {
	if store == nil || mod == nil || mod.ID == "" {
		return
	}
	if err := store.UpdateModuleStatus(ctx, mod.ID, storage.ModuleStatusStopped); err != nil && log != nil {
		log.Error("Failed to record denied host-extension module %s as stopped: %v", mod.ID, err)
	}
}

func auditHostExtensionDenial(store *storage.Store, denial *HostExtensionProvisioningDeniedError, log *logger.Logger) {
	if store == nil || denial == nil {
		return
	}
	if log != nil {
		log.Warn("Host-extension provisioning denied for module %s (template %s, server %s): %s",
			denial.ModuleID, denial.TemplateID, denial.ServerID, denial.Reason)
	}
	props, err := json.Marshal(map[string]string{
		"module_id":   denial.ModuleID,
		"template_id": denial.TemplateID,
		"server_id":   denial.ServerID,
		"reason":      denial.Reason,
		"scope":       HostExtensionProvisionScope,
	})
	if err != nil {
		return
	}
	if auditErr := activity.Log(store.DB(), activity.Entry{
		Event:      activity.EventModuleHostExtensionProvisionDenied,
		SubjectTyp: "module",
		SubjectID:  denial.ModuleID,
		ServerID:   denial.ServerID,
		Properties: string(props),
	}); auditErr != nil && log != nil {
		log.Error("Audit log failed for host-extension provisioning denial: %v", auditErr)
	}
}

// MigrateHostExtensionApprovals grandfathers modules that were already
// provisioned before the gate existed. It writes exactly one system-attributed
// legacy marker per eligible module and never provisions a container. Existing
// markers are left alone. An unresolved template is skipped (fail closed) and
// returned as an error so startup can report it.
func MigrateHostExtensionApprovals(ctx context.Context, store *storage.Store, log *logger.Logger) error {
	if store == nil {
		return errors.New("module store is not configured")
	}
	modules, err := store.ListModules(ctx)
	if err != nil {
		return fmt.Errorf("list modules for host-extension approval migration: %w", err)
	}
	var failed error
	for _, mod := range modules {
		if mod == nil || strings.TrimSpace(mod.HostExtensionApproval) != "" {
			continue
		}
		template, err := store.GetModuleTemplate(ctx, mod.TemplateID)
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("module %s template %s is unresolved: %w", mod.ID, mod.TemplateID, err))
			if log != nil {
				log.Error("Host-extension approval migration left module %s fail-closed: template %s unresolved: %v", mod.ID, mod.TemplateID, err)
			}
			continue
		}
		if docker.ModuleSecurityProfile(template) != docker.ModuleProfileHostExtension {
			continue
		}
		// Only modules with provisioning history are grandfathered. A row that
		// never had a container must obtain a fresh explicit grant.
		if strings.TrimSpace(mod.ContainerID) == "" {
			continue
		}
		approval, ok := BuildHostExtensionApproval(template, HostExtensionLegacyActorID, HostExtensionLegacyActorName, true)
		if !ok {
			continue
		}
		if err := store.UpdateModuleHostExtensionApproval(ctx, mod.ID, approval); err != nil {
			failed = errors.Join(failed, fmt.Errorf("persist legacy host-extension approval for module %s: %w", mod.ID, err))
			continue
		}
		if log != nil {
			log.Info("Grandfathered host-extension module %s with a legacy system approval", mod.ID)
		}
	}
	return failed
}
