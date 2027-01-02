// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/internal/auth"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/docker"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rbac"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
)

const (
	templateEditorRole = "template-editor"
	templateAdminRole  = "template-admin"
)

// newTemplateSecurityFixture seeds the real Casbin enforcer with the two roles
// this rule distinguishes: a delegated template editor holding only
// module_templates/update, and an elevated holder that also has
// servers/manage_docker_privileged. It stores one custom template.
func newTemplateSecurityFixture(t *testing.T, metadata map[string]string) (*ModuleService, *storage.Store, string) {
	t.Helper()
	store := setupTestStore(t)
	t.Cleanup(func() { _ = store.Close() })

	enforcer, err := rbac.NewEnforcer(store.DB())
	require.NoError(t, err)
	require.NoError(t, enforcer.SetPermissionsForRole(templateEditorRole, []rbac.Permission{
		{Resource: rbac.ResourceModuleTemplates, Action: rbac.ActionUpdate, ObjectID: "*"},
	}))
	require.NoError(t, enforcer.SetPermissionsForRole(templateAdminRole, []rbac.Permission{
		{Resource: rbac.ResourceModuleTemplates, Action: rbac.ActionUpdate, ObjectID: "*"},
		{Resource: rbac.ResourceServers, Action: rbac.ActionManageDockerPrivileged, ObjectID: "*"},
	}))

	const templateID = "security-template"
	require.NoError(t, store.CreateModuleTemplate(context.Background(), &storage.ModuleTemplate{
		ID:          templateID,
		Name:        "Extension",
		Description: "original",
		DockerImage: "alpine:3.20",
		Metadata:    metadata,
	}))

	return &ModuleService{store: store, enforcer: enforcer, log: logger.New()}, store, templateID
}

func templateRoleContext(role string) context.Context {
	return auth.WithUser(context.Background(), &auth.AuthenticatedUser{
		ID: "u-1", Username: "editor", Roles: []string{role},
	})
}

func storedTemplate(t *testing.T, store *storage.Store, id string) *storage.ModuleTemplate {
	t.Helper()
	template, err := store.GetModuleTemplate(context.Background(), id)
	require.NoError(t, err)
	return template
}

func requireTemplateSecurityUnchanged(t *testing.T, store *storage.Store, id, image string, metadata map[string]string) {
	t.Helper()
	template := storedTemplate(t, store, id)
	require.Equal(t, image, template.DockerImage)
	require.Equal(t, metadata, template.Metadata)
}

// Introducing the named host-extension profile through a template edit is an
// indirect provisioning privilege. A delegated editor must be refused and the
// stored template must keep the baseline profile; the elevated holder may
// perform the same edit.
func TestUpdateModuleTemplateIntroducesHostExtensionRequiresElevatedPermission(t *testing.T) {
	baseline := map[string]string{"note": "baseline"}

	t.Run("no grant refused", func(t *testing.T) {
		svc, store, templateID := newTemplateSecurityFixture(t, baseline)
		_, err := svc.UpdateModuleTemplate(templateRoleContext(templateEditorRole), connect.NewRequest(&v1.UpdateModuleTemplateRequest{
			Id:       templateID,
			Metadata: hostExtensionMetadata(),
		}))
		require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err), "UpdateModuleTemplate must gate the named profile (%v)", err)
		requireTemplateSecurityUnchanged(t, store, templateID, "alpine:3.20", baseline)
		require.Equal(t, docker.ModuleProfileHardened, docker.ModuleSecurityProfile(storedTemplate(t, store, templateID)))
	})

	t.Run("granted allowed", func(t *testing.T) {
		svc, store, templateID := newTemplateSecurityFixture(t, baseline)
		_, err := svc.UpdateModuleTemplate(templateRoleContext(templateAdminRole), connect.NewRequest(&v1.UpdateModuleTemplateRequest{
			Id:       templateID,
			Metadata: hostExtensionMetadata(),
		}))
		require.NoError(t, err)
		template := storedTemplate(t, store, templateID)
		require.Equal(t, docker.ModuleProfileHostExtension, docker.ModuleSecurityProfile(template))
	})
}

// Removing the named profile is gated in the other direction too: narrowing the
// boundary changes how existing modules are rebuilt from the template.
func TestUpdateModuleTemplateRemovesHostExtensionRequiresElevatedPermission(t *testing.T) {
	hostExtension := hostExtensionMetadata()

	t.Run("no grant refused", func(t *testing.T) {
		svc, store, templateID := newTemplateSecurityFixture(t, hostExtension)
		baseline := map[string]string{"note": "narrowed"}
		_, err := svc.UpdateModuleTemplate(templateRoleContext(templateEditorRole), connect.NewRequest(&v1.UpdateModuleTemplateRequest{
			Id:       templateID,
			Metadata: baseline,
		}))
		require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err), "UpdateModuleTemplate must gate profile removal (%v)", err)
		requireTemplateSecurityUnchanged(t, store, templateID, "alpine:3.20", hostExtension)
	})

	t.Run("granted allowed", func(t *testing.T) {
		svc, store, templateID := newTemplateSecurityFixture(t, hostExtension)
		baseline := map[string]string{"note": "narrowed"}
		_, err := svc.UpdateModuleTemplate(templateRoleContext(templateAdminRole), connect.NewRequest(&v1.UpdateModuleTemplateRequest{
			Id:       templateID,
			Metadata: baseline,
		}))
		require.NoError(t, err)
		template := storedTemplate(t, store, templateID)
		require.Equal(t, map[string]string{"note": "narrowed"}, template.Metadata)
		require.Equal(t, docker.ModuleProfileHardened, docker.ModuleSecurityProfile(template))
	})
}

// On a template that already resolves to host-extension, a digest-relevant
// edit redefines the privileged boundary. It must be refused without the grant
// and persisted with it.
func TestUpdateModuleTemplateHostExtensionDigestEditRequiresElevatedPermission(t *testing.T) {
	cases := []struct {
		name   string
		apply  func(*v1.UpdateModuleTemplateRequest)
		verify func(*testing.T, *storage.ModuleTemplate)
	}{
		{
			name:  "docker image",
			apply: func(req *v1.UpdateModuleTemplateRequest) { req.DockerImage = strPtr("alpine:3.21") },
			verify: func(t *testing.T, template *storage.ModuleTemplate) {
				require.Equal(t, "alpine:3.21", template.DockerImage)
			},
		},
		{
			name: "capability set",
			apply: func(req *v1.UpdateModuleTemplateRequest) {
				req.Metadata = map[string]string{
					docker.ModuleSecurityProfileMetadataKey: docker.ModuleProfileHostExtension,
					docker.ModuleSecurityCapAddMetadataKey:  "NET_RAW",
				}
			},
			verify: func(t *testing.T, template *storage.ModuleTemplate) {
				require.Equal(t, "NET_RAW", template.Metadata[docker.ModuleSecurityCapAddMetadataKey])
			},
		},
		{
			name: "writable root",
			apply: func(req *v1.UpdateModuleTemplateRequest) {
				req.Metadata = map[string]string{
					docker.ModuleSecurityProfileMetadataKey:      docker.ModuleProfileHostExtension,
					docker.ModuleSecurityWritableRootMetadataKey: "true",
				}
			},
			verify: func(t *testing.T, template *storage.ModuleTemplate) {
				require.Equal(t, "true", template.Metadata[docker.ModuleSecurityWritableRootMetadataKey])
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name+"/no grant refused", func(t *testing.T) {
			svc, store, templateID := newTemplateSecurityFixture(t, hostExtensionMetadata())
			req := &v1.UpdateModuleTemplateRequest{Id: templateID}
			tc.apply(req)

			_, err := svc.UpdateModuleTemplate(templateRoleContext(templateEditorRole), connect.NewRequest(req))
			require.Equal(t, connect.CodePermissionDenied, connect.CodeOf(err), "UpdateModuleTemplate must gate digest-relevant edits (%v)", err)
			requireTemplateSecurityUnchanged(t, store, templateID, "alpine:3.20", hostExtensionMetadata())
		})

		t.Run(tc.name+"/granted allowed", func(t *testing.T) {
			svc, store, templateID := newTemplateSecurityFixture(t, hostExtensionMetadata())
			req := &v1.UpdateModuleTemplateRequest{Id: templateID}
			tc.apply(req)

			_, err := svc.UpdateModuleTemplate(templateRoleContext(templateAdminRole), connect.NewRequest(req))
			require.NoError(t, err)
			tc.verify(t, storedTemplate(t, store, templateID))
		})
	}
}

// Presentation edits do not move the confinement boundary, so a caller holding
// only module_templates/update may make them even on a host-extension template.
func TestUpdateModuleTemplatePresentationEditNeedsNoElevation(t *testing.T) {
	svc, store, templateID := newTemplateSecurityFixture(t, hostExtensionMetadata())

	_, err := svc.UpdateModuleTemplate(templateRoleContext(templateEditorRole), connect.NewRequest(&v1.UpdateModuleTemplateRequest{
		Id:          templateID,
		Name:        strPtr("Renamed extension"),
		Description: strPtr("new description"),
	}))
	require.NoError(t, err)

	template := storedTemplate(t, store, templateID)
	require.Equal(t, "Renamed extension", template.Name)
	require.Equal(t, "new description", template.Description)
	require.Equal(t, docker.ModuleProfileHostExtension, docker.ModuleSecurityProfile(template))
}

// Baseline templates stay fully editable with only module_templates/update:
// the named profile is what turns these fields into a privilege boundary.
func TestUpdateModuleTemplateBaselineEditNeedsNoElevation(t *testing.T) {
	original := map[string]string{"note": "old"}
	svc, store, templateID := newTemplateSecurityFixture(t, original)

	_, err := svc.UpdateModuleTemplate(templateRoleContext(templateEditorRole), connect.NewRequest(&v1.UpdateModuleTemplateRequest{
		Id:          templateID,
		DockerImage: strPtr("alpine:3.22"),
		Metadata:    map[string]string{"note": "new", "docs": "https://example.invalid"},
	}))
	require.NoError(t, err)

	template := storedTemplate(t, store, templateID)
	require.Equal(t, "alpine:3.22", template.DockerImage)
	require.Equal(t, map[string]string{"note": "new", "docs": "https://example.invalid"}, template.Metadata)
	require.Equal(t, docker.ModuleProfileHardened, docker.ModuleSecurityProfile(template))
}

// The identity used by the entry-point decision binds exactly the fields the
// host-extension approval digest binds. A template ID change is unreachable
// through UpdateModuleTemplate, so it is covered here to keep the helper honest
// if it is reused.
func TestModuleTemplateSecurityIdentityTracksDigestFields(t *testing.T) {
	base := &storage.ModuleTemplate{
		ID:          "template-1",
		Name:        "Extension",
		DockerImage: "alpine:3.20",
		Metadata: map[string]string{
			docker.ModuleSecurityProfileMetadataKey:      docker.ModuleProfileHostExtension,
			docker.ModuleSecurityCapAddMetadataKey:       "NET_RAW",
			docker.ModuleSecurityWritableRootMetadataKey: "true",
		},
	}

	same := *base
	same.Name = "Renamed"
	same.Description = "presentation only"
	require.Equal(t, moduleTemplateSecurityIdentity(base), moduleTemplateSecurityIdentity(&same),
		"name and description must not be digest-relevant")

	changes := map[string]func(*storage.ModuleTemplate){
		"template id": func(template *storage.ModuleTemplate) { template.ID = "template-2" },
		"profile": func(template *storage.ModuleTemplate) {
			template.Metadata[docker.ModuleSecurityProfileMetadataKey] = docker.ModuleProfileHardened
		},
		"docker image": func(template *storage.ModuleTemplate) { template.DockerImage = "alpine:3.21" },
		"cap add": func(template *storage.ModuleTemplate) {
			template.Metadata[docker.ModuleSecurityCapAddMetadataKey] = "SYS_PTRACE"
		},
		"writable root": func(template *storage.ModuleTemplate) {
			template.Metadata[docker.ModuleSecurityWritableRootMetadataKey] = "false"
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			copied := *base
			copied.Metadata = map[string]string{}
			for k, v := range base.Metadata {
				copied.Metadata[k] = v
			}
			change(&copied)
			require.True(t, moduleTemplateUpdateNeedsSecurityGrant(base, &copied),
				"%s must require the grant", name)
		})
	}
}

// A nil template cannot prove the confinement boundary and fails closed.
func TestModuleTemplateSecurityIdentityFailsClosed(t *testing.T) {
	require.Equal(t, "", moduleTemplateSecurityIdentity(nil))
	require.True(t, moduleTemplateUpdateNeedsSecurityGrant(nil, &storage.ModuleTemplate{}))
	require.True(t, moduleTemplateUpdateNeedsSecurityGrant(&storage.ModuleTemplate{}, nil))
}
