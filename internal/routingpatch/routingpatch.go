// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

// Package routingpatch defines the typed per-instance routing patch used by a
// shared staged update batch. The patch owns only the Server row's player-facing
// hostname and proxy listener. It never edits ServerConfig, global proxy
// settings, listeners, module routes or Docker state.
package routingpatch

import (
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sort"
	"strings"

	"carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/rbac"
)

const (
	// BatchKind is the StagedUpdateItem kind for a routing patch. It stays
	// separate from config, runtime, content and module items.
	BatchKind = "routing"

	// FieldHostname and FieldListenerID identify the two Server columns a
	// routing patch may carry. They are deliberately not ServerConfig JSON keys.
	FieldHostname   = "proxy_hostname"
	FieldListenerID = "proxy_listener_id"

	// DomainResource is the RBAC resource that owns per-instance routing
	// intent. A server_config grant alone must not stage, read, edit or delete
	// this item; the shared batch endpoint permission is additive.
	DomainResource = rbac.ResourceProxy
	// DomainReadAction gates review of a staged routing item.
	DomainReadAction = rbac.ActionRead
	// DomainWriteAction gates staging, rescheduling and removal.
	DomainWriteAction = rbac.ActionUpdate
)

// Fields lists every field a routing patch may carry.
var Fields = []string{FieldHostname, FieldListenerID}

// ErrBaseMoved reports a routing value that changed after a patch was staged.
var ErrBaseMoved = errors.New("routing changed since it was recorded")

// Patch is a typed routing change with field presence. A nil field was not
// supplied; a non-nil empty Hostname explicitly clears routing and its listener.
// The struct is the canonical form; Map and FromMap are the batch codec.
type Patch struct {
	Hostname   *string
	ListenerID *string
}

// Empty reports whether the caller supplied no routing field.
func (p Patch) Empty() bool {
	return p.Hostname == nil && p.ListenerID == nil
}

// Normalize trims the listener and lowercases/trims a supplied hostname. It does
// not validate; call Validate or ValidateFor before applying a patch.
func (p Patch) Normalize() Patch {
	out := Patch{}
	if p.Hostname != nil {
		value := strings.ToLower(strings.TrimSpace(*p.Hostname))
		out.Hostname = &value
	}
	if p.ListenerID != nil {
		value := strings.TrimSpace(*p.ListenerID)
		out.ListenerID = &value
	}
	return out
}

// Validate checks the patch's own shape. Contextual checks that need the live
// server belong to ValidateFor. A hostname requires a listener; clearing the
// hostname clears the listener, so an explicit listener alongside a clear is
// refused instead of leaving an unreachable route.
func (p Patch) Validate() error {
	if p.Empty() {
		return errors.New("no routing changes supplied")
	}
	if p.Hostname != nil {
		hostname := strings.TrimSpace(*p.Hostname)
		if hostname == "" {
			if p.ListenerID != nil && strings.TrimSpace(*p.ListenerID) != "" {
				return errors.New("clearing the proxy hostname also clears its listener")
			}
			return nil
		}
		if err := ValidateHostname(hostname); err != nil {
			return err
		}
		if p.ListenerID != nil && strings.TrimSpace(*p.ListenerID) == "" {
			return errors.New("a proxy hostname requires a proxy listener")
		}
	}
	if p.Hostname == nil && p.ListenerID != nil && strings.TrimSpace(*p.ListenerID) == "" {
		return errors.New("a proxy listener cannot be cleared while routing remains enabled")
	}
	return nil
}

// ValidateFor checks a patch against the live server so a listener-only change
// cannot enable routing without a hostname, and an enabled route always names a
// listener. Callers resolve a default listener before validating when the
// hosting patch omits one.
func (p Patch) ValidateFor(server *db.Server) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if server == nil {
		return errors.New("server is required")
	}
	if p.Hostname == nil && p.ListenerID != nil && strings.TrimSpace(server.ProxyHostname) == "" {
		return errors.New("a proxy listener cannot be set without a proxy hostname")
	}
	hostname := server.ProxyHostname
	if p.Hostname != nil {
		hostname = strings.TrimSpace(*p.Hostname)
	}
	listenerID := server.ProxyListenerID
	if p.ListenerID != nil {
		listenerID = strings.TrimSpace(*p.ListenerID)
	}
	if hostname == "" {
		return nil
	}
	if listenerID == "" {
		return errors.New("a proxy hostname requires a proxy listener")
	}
	return nil
}

// ApplyTo mutates the Server row in memory. Persistence and base comparison
// belong to the staging publisher. An explicit hostname clear also clears the
// listener, matching the direct routing path.
func (p Patch) ApplyTo(server *db.Server) error {
	if server == nil {
		return errors.New("server is required")
	}
	if err := p.ValidateFor(server); err != nil {
		return err
	}
	normalized := p.Normalize()
	if normalized.Hostname != nil {
		server.ProxyHostname = *normalized.Hostname
		if server.ProxyHostname == "" {
			server.ProxyListenerID = ""
			return nil
		}
	}
	if normalized.ListenerID != nil && server.ProxyHostname != "" {
		server.ProxyListenerID = *normalized.ListenerID
	}
	return nil
}

// Map renders the effective change as the JSON-keyed payload stored in a staged
// item. An explicit hostname clear also records the listener clear so a later
// apply does not depend on the live row still carrying the old listener.
func (p Patch) Map() map[string]any {
	normalized := p.Normalize()
	out := map[string]any{}
	if normalized.Hostname != nil {
		out[FieldHostname] = *normalized.Hostname
		if *normalized.Hostname == "" {
			out[FieldListenerID] = ""
		} else if normalized.ListenerID != nil {
			out[FieldListenerID] = *normalized.ListenerID
		}
		return out
	}
	if normalized.ListenerID != nil {
		out[FieldListenerID] = *normalized.ListenerID
	}
	return out
}

// FromMap decodes a stored payload. Unknown keys, non-string values and JSON
// null are refused; explicit empty strings stay meaningful.
func FromMap(payload string) (Patch, error) {
	if strings.TrimSpace(payload) == "" {
		return Patch{}, errors.New("routing patch is empty")
	}
	var raw map[string]any
	if err := json.Unmarshal([]byte(payload), &raw); err != nil {
		return Patch{}, fmt.Errorf("routing patch is not a JSON object: %w", err)
	}
	if raw == nil {
		return Patch{}, errors.New("routing patch must be a JSON object")
	}
	out := Patch{}
	for key, value := range raw {
		text, ok := value.(string)
		if !ok {
			return Patch{}, fmt.Errorf("routing field %q must be a string", key)
		}
		switch key {
		case FieldHostname:
			out.Hostname = &text
		case FieldListenerID:
			out.ListenerID = &text
		default:
			return Patch{}, fmt.Errorf("unknown routing field %q", key)
		}
	}
	if err := out.Validate(); err != nil {
		return Patch{}, err
	}
	return out, nil
}

// FromServer snapshots the live routing fields for an item-level base compare.
func FromServer(server *db.Server) map[string]any {
	if server == nil {
		return map[string]any{}
	}
	return map[string]any{
		FieldHostname:   server.ProxyHostname,
		FieldListenerID: server.ProxyListenerID,
	}
}

// BaseStillMatches reports whether the live routing fields still hold the values
// captured when the patch was staged. A field that moved is never overwritten.
// A blank, empty, non-string or unknown-key base is corrupt: it cannot prove
// what the item was staged against, so it is refused rather than treated as a
// wildcard.
func BaseStillMatches(server *db.Server, basePayload string) error {
	if strings.TrimSpace(basePayload) == "" {
		return errors.New("staged routing base payload is required")
	}
	var expected map[string]any
	if err := json.Unmarshal([]byte(basePayload), &expected); err != nil {
		return fmt.Errorf("staged routing base payload is corrupt: %w", err)
	}
	if len(expected) == 0 {
		return errors.New("staged routing base payload is empty")
	}
	for key, want := range expected {
		if _, ok := want.(string); !ok {
			return fmt.Errorf("staged routing base field %q is not a string", key)
		}
		switch key {
		case FieldHostname, FieldListenerID:
		default:
			return fmt.Errorf("staged routing base has unknown field %q", key)
		}
	}
	for _, key := range Fields {
		if _, ok := expected[key]; !ok {
			return fmt.Errorf("staged routing base is missing %q", key)
		}
	}
	live := FromServer(server)
	for key, want := range expected {
		have, ok := live[key]
		if !ok {
			have = nil
		}
		if !reflect.DeepEqual(have, want) {
			return fmt.Errorf("%w: %s", ErrBaseMoved, key)
		}
	}
	return nil
}

// ApplyStored applies a validated stored payload to a Server row in memory.
// It is caller-checked: it does not compare a staged base, so a publisher must
// call BaseStillMatches against the recorded base before applying the payload.
// Use FromMap/ApplyTo directly when no stored base exists.
func ApplyStored(server *db.Server, payload string) error {
	patch, err := FromMap(payload)
	if err != nil {
		return err
	}
	return patch.ApplyTo(server)
}

// Summary renders the touched field names for a batch item, matching the same
// stable shape as config and runtime summaries.
func Summary(payload string) string {
	patch, err := FromMap(payload)
	if err != nil || patch.Empty() {
		return "routing update"
	}
	fields := patch.Map()
	keys := make([]string, 0, len(fields))
	for key := range fields {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return "routing: " + strings.Join(keys, ", ")
}

// ValidateHostname accepts the same label shape the routing editor presents and
// rejects schemes, whitespace, underscores and labels with leading or trailing
// hyphens. The caller lowercases the value before storage.
func ValidateHostname(value string) error {
	value = strings.TrimSpace(value)
	if value == "" {
		return errors.New("proxy hostname is required")
	}
	if len(value) > 253 {
		return errors.New("proxy hostname is too long")
	}
	if strings.Contains(value, "://") || strings.ContainsAny(value, " \t\r\n/\\") {
		return errors.New("invalid hostname format")
	}
	for _, label := range strings.Split(value, ".") {
		if label == "" {
			return errors.New("invalid hostname format")
		}
		if len(label) > 63 {
			return errors.New("invalid hostname format")
		}
		for i, r := range label {
			valid := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || r == '-'
			if !valid {
				return errors.New("invalid hostname format")
			}
			if r == '-' && (i == 0 || i == len(label)-1) {
				return errors.New("invalid hostname format")
			}
		}
	}
	return nil
}

// Plan describes the live route work for a routing transition. It mirrors the
// direct UpdateServerRouting decision so the staged publisher and the immediate
// path cannot disagree about when a container recreation is required.
type Plan struct {
	HostnameChanged  bool
	ListenerChanged  bool
	ProxyModeChanged bool
	NeedsRecreation  bool
	AddRoute         bool
	RemoveOldRoute   bool
}

// PlanFor compares normalized before/after routing values.
func PlanFor(oldHostname, oldListenerID, newHostname, newListenerID string) Plan {
	oldHostname = strings.TrimSpace(oldHostname)
	oldListenerID = strings.TrimSpace(oldListenerID)
	newHostname = strings.TrimSpace(newHostname)
	newListenerID = strings.TrimSpace(newListenerID)

	plan := Plan{
		HostnameChanged:  oldHostname != newHostname,
		ListenerChanged:  oldListenerID != newListenerID,
		ProxyModeChanged: (oldHostname == "") != (newHostname == ""),
	}
	plan.NeedsRecreation = plan.ProxyModeChanged ||
		(plan.ListenerChanged && newHostname != "" && oldHostname != "")
	plan.AddRoute = newHostname != "" && (plan.HostnameChanged || plan.ListenerChanged)
	plan.RemoveOldRoute = oldHostname != "" && (plan.HostnameChanged || plan.ListenerChanged)
	return plan
}
