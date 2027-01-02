// SPDX-License-Identifier: MIT AND MPL-2.0
// This file includes DiscoPanel material under the MIT License,
// Copyright (c) 2025 Nicholas W. Heyer. The MIT license text is in LICENSE
// and still applies to that inherited material.
// Maintainer changes are licensed under the Mozilla Public License, v. 2.0.
// If a copy of the MPL was not distributed with this file, You can obtain
// one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"errors"
	"strings"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/activity"
	"carbonmine.dev/panel/internal/auth"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/rbac"
	"connectrpc.com/connect"
	"github.com/google/uuid"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ carbonpanelv1connect.RoleServiceHandler = (*RoleService)(nil)

type RoleService struct {
	store    *storage.Store
	enforcer *rbac.Enforcer
	log      *logger.Logger
}

func NewRoleService(store *storage.Store, enforcer *rbac.Enforcer, log *logger.Logger) *RoleService {
	return &RoleService{
		store:    store,
		enforcer: enforcer,
		log:      log,
	}
}

func (s *RoleService) ListRoles(ctx context.Context, req *connect.Request[v1.ListRolesRequest]) (*connect.Response[v1.ListRolesResponse], error) {
	roles, err := s.store.ListRoles(ctx)
	if err != nil {
		s.log.Error("Failed to list roles: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to list roles"))
	}

	protoRoles := make([]*v1.Role, 0, len(roles))
	for _, role := range roles {
		perms := s.enforcer.GetPermissionsForRole(role.Name)
		protoRoles = append(protoRoles, dbRoleToProto(role, perms))
	}

	return connect.NewResponse(&v1.ListRolesResponse{
		Roles: protoRoles,
	}), nil
}

func (s *RoleService) GetRole(ctx context.Context, req *connect.Request[v1.GetRoleRequest]) (*connect.Response[v1.GetRoleResponse], error) {
	msg := req.Msg
	if msg.Id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("role ID is required"))
	}

	role, err := s.store.GetRole(ctx, msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("role not found"))
	}

	perms := s.enforcer.GetPermissionsForRole(role.Name)

	return connect.NewResponse(&v1.GetRoleResponse{
		Role: dbRoleToProto(role, perms),
	}), nil
}

func (s *RoleService) CreateRole(ctx context.Context, req *connect.Request[v1.CreateRoleRequest]) (*connect.Response[v1.CreateRoleResponse], error) {
	msg := req.Msg

	if msg.Name == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("role name is required"))
	}

	// Reject before any store write. Otherwise a roles:create holder could
	// create a *:* role and assign it to themselves, bypassing the checks on
	// UpdatePermissions and AssignRole.
	if permissionsContainWildcard(protoPermsToRbac(msg.Permissions)) && !canManageWildcards(ctx, s.enforcer) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("creating a role with wildcard permissions requires roles/manage_wildcard"))
	}
	// Default roles are granted to every new user, so creating one is also a
	// privilege decision and must not be available to roles:create alone.
	if msg.IsDefault && !canManageWildcards(ctx, s.enforcer) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("creating a default role requires roles/manage_wildcard"))
	}

	role := &storage.Role{
		ID:          uuid.New().String(),
		Name:        msg.Name,
		Description: msg.Description,
		IsSystem:    false,
		IsDefault:   msg.IsDefault,
	}

	if err := s.store.CreateRole(ctx, role); err != nil {
		s.log.Error("Failed to create role: %v", err)
		return nil, connect.NewError(connect.CodeAlreadyExists, errors.New("failed to create role"))
	}

	// Set initial permissions if provided
	if len(msg.Permissions) > 0 {
		perms := protoPermsToRbac(msg.Permissions)
		if err := s.enforcer.SetPermissionsForRole(role.Name, perms); err != nil {
			s.log.Error("Failed to set permissions for role %s: %v", role.Name, err)
		}
	}

	perms := s.enforcer.GetPermissionsForRole(role.Name)

	writeAudit(ctx, s.store, s.log, auditFields{
		Event:      activity.EventRoleCreate,
		SubjectTyp: "role",
		SubjectID:  role.ID,
	}, map[string]any{
		"name":             role.Name,
		"is_default":       role.IsDefault,
		"permission_count": len(msg.Permissions),
	})

	return connect.NewResponse(&v1.CreateRoleResponse{
		Role: dbRoleToProto(role, perms),
	}), nil
}

func (s *RoleService) UpdateRole(ctx context.Context, req *connect.Request[v1.UpdateRoleRequest]) (*connect.Response[v1.UpdateRoleResponse], error) {
	msg := req.Msg

	if msg.Id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("role ID is required"))
	}

	role, err := s.store.GetRole(ctx, msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("role not found"))
	}

	if role.IsSystem {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("cannot modify system role"))
	}

	nameChanged := msg.Name != nil && *msg.Name != role.Name
	descriptionChanged := msg.Description != nil && *msg.Description != role.Description
	defaultChanged := msg.IsDefault != nil && *msg.IsDefault != role.IsDefault
	if msg.Name != nil {
		role.Name = *msg.Name
	}
	if msg.Description != nil {
		role.Description = *msg.Description
	}
	if msg.IsDefault != nil {
		role.IsDefault = *msg.IsDefault
	}

	if err := s.store.UpdateRole(ctx, role); err != nil {
		s.log.Error("Failed to update role: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to update role"))
	}

	writeAudit(ctx, s.store, s.log, auditFields{
		Event:      activity.EventRoleUpdate,
		SubjectTyp: "role",
		SubjectID:  role.ID,
	}, map[string]any{
		"name":                role.Name,
		"name_changed":        nameChanged,
		"description_changed": descriptionChanged,
		"default_changed":     defaultChanged,
	})

	perms := s.enforcer.GetPermissionsForRole(role.Name)

	return connect.NewResponse(&v1.UpdateRoleResponse{
		Role: dbRoleToProto(role, perms),
	}), nil
}

func (s *RoleService) DeleteRole(ctx context.Context, req *connect.Request[v1.DeleteRoleRequest]) (*connect.Response[v1.DeleteRoleResponse], error) {
	msg := req.Msg

	if msg.Id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("role ID is required"))
	}

	role, err := s.store.GetRole(ctx, msg.Id)
	if err != nil {
		return nil, connect.NewError(connect.CodeNotFound, errors.New("role not found"))
	}

	if role.IsSystem {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("cannot delete system role"))
	}

	// Remove all permissions for this role
	_ = s.enforcer.SetPermissionsForRole(role.Name, nil)

	if err := s.store.DeleteRole(ctx, msg.Id); err != nil {
		s.log.Error("Failed to delete role: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to delete role"))
	}

	writeAudit(ctx, s.store, s.log, auditFields{
		Event:      activity.EventRoleDelete,
		SubjectTyp: "role",
		SubjectID:  role.ID,
	}, map[string]any{
		"name": role.Name,
	})

	return connect.NewResponse(&v1.DeleteRoleResponse{
		Message: "role deleted",
	}), nil
}

func (s *RoleService) GetPermissionMatrix(ctx context.Context, req *connect.Request[v1.GetPermissionMatrixRequest]) (*connect.Response[v1.GetPermissionMatrixResponse], error) {
	matrix := s.enforcer.GetPermissionMatrix()

	rolePermsMap := make(map[string]*v1.RolePermissions)
	for roleName, perms := range matrix {
		protoPerms := make([]*v1.Permission, 0, len(perms))
		for _, p := range perms {
			protoPerms = append(protoPerms, &v1.Permission{
				Resource: p.Resource,
				Action:   p.Action,
				ObjectId: p.ObjectID,
			})
		}
		rolePermsMap[roleName] = &v1.RolePermissions{
			Permissions: protoPerms,
		}
	}

	// Build resource_actions from procedure mappings
	raEntries := rbac.ResourceActionsFromProcedures()
	protoRA := make([]*v1.ResourceActions, 0, len(raEntries))
	for _, ra := range raEntries {
		protoRA = append(protoRA, &v1.ResourceActions{
			Resource: ra.Resource,
			Actions:  ra.Actions,
		})
	}

	resp := &v1.GetPermissionMatrixResponse{
		ResourceActions: protoRA,
		RolePermissions: rolePermsMap,
	}

	// Populate available objects for scoped permissions when requested.
	// Driven entirely by ProcedurePermissions: any resource with a non-empty
	// ObjectIDField is scopeable, and the field name determines which entity
	// type provides the objects (e.g. "server_id" Ã¢â€ â€™ servers).
	if req.Msg.IncludeObjects {
		type idName struct{ id, name string }

		// Store fetchers keyed by resource constant.
		fetchers := map[string]func() []idName{
			rbac.ResourceServers: func() []idName {
				items, err := s.store.ListServers(ctx)
				if err != nil {
					return nil
				}
				out := make([]idName, len(items))
				for i, x := range items {
					out[i] = idName{x.ID, x.Name}
				}
				return out
			},
			rbac.ResourceModules: func() []idName {
				items, err := s.store.ListModules(ctx)
				if err != nil {
					return nil
				}
				out := make([]idName, len(items))
				for i, x := range items {
					out[i] = idName{x.ID, x.Name}
				}
				return out
			},
			rbac.ResourceModuleTemplates: func() []idName {
				items, err := s.store.ListModuleTemplates(ctx)
				if err != nil {
					return nil
				}
				out := make([]idName, len(items))
				for i, x := range items {
					out[i] = idName{x.ID, x.Name}
				}
				return out
			},
			rbac.ResourceProxy: func() []idName {
				items, err := s.store.GetProxyListeners(ctx)
				if err != nil {
					return nil
				}
				out := make([]idName, len(items))
				for i, x := range items {
					out[i] = idName{x.ID, x.Name}
				}
				return out
			},
			rbac.ResourceTasks: func() []idName {
				items, err := s.store.ListAllScheduledTasks(ctx)
				if err != nil {
					return nil
				}
				out := make([]idName, len(items))
				for i, x := range items {
					out[i] = idName{x.ID, x.Name}
				}
				return out
			},
			rbac.ResourceModpacks: func() []idName {
				items, _, err := s.store.ListIndexedModpacks(ctx, 0, -1)
				if err != nil {
					return nil
				}
				out := make([]idName, len(items))
				for i, x := range items {
					out[i] = idName{x.ID, x.Name}
				}
				return out
			},
		}

		// Collect needed source resources and fetch each once.
		fetched := make(map[string][]idName)
		needed := make(map[string]bool)
		for _, res := range rbac.AllResources {
			if source, ok := rbac.ResourceScopeSource[res]; ok {
				needed[source] = true
			}
		}
		for src := range needed {
			if fn, ok := fetchers[src]; ok {
				fetched[src] = fn()
			}
		}

		// Emit ScopeableObjects in stable resource order.
		var objects []*v1.ScopeableObject
		for _, resource := range rbac.AllResources {
			source, ok := rbac.ResourceScopeSource[resource]
			if !ok {
				continue
			}
			for _, obj := range fetched[source] {
				objects = append(objects, &v1.ScopeableObject{
					Id:          obj.id,
					Name:        obj.name,
					Resource:    resource,
					ScopeSource: source,
				})
			}
		}
		resp.AvailableObjects = objects
	}

	return connect.NewResponse(resp), nil
}

// canManageWildcards is an additional payload-conditional check on top of the
// procedure's roles/create or roles/update permission. A custom role holding
// roles:update must not be able to grant itself unrestricted access.
func canManageWildcards(ctx context.Context, enforcer *rbac.Enforcer) bool {
	user := auth.GetUserFromContext(ctx)
	if user == nil || enforcer == nil {
		return false
	}
	allowed, err := enforcer.Enforce(user.Roles, rbac.ResourceRoles, rbac.ActionManageWildcard, "*")
	return err == nil && allowed
}

// permissionsContainWildcard reports a grant that is equivalent to every
// permission. Shared by create and update so neither path can bypass the
// explicit capability check.
func permissionsContainWildcard(perms []rbac.Permission) bool {
	for _, perm := range perms {
		if perm.Resource == "*" || perm.Action == "*" {
			return true
		}
	}
	return false
}

func (s *RoleService) UpdatePermissions(ctx context.Context, req *connect.Request[v1.UpdatePermissionsRequest]) (*connect.Response[v1.UpdatePermissionsResponse], error) {
	msg := req.Msg

	if msg.RoleName == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("role name is required"))
	}

	perms := protoPermsToRbac(msg.Permissions)

	// A wildcard resource or action in a custom role is equivalent to granting
	// every permission. Require the explicit, non-default capability.
	if permissionsContainWildcard(perms) && !canManageWildcards(ctx, s.enforcer) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("granting wildcard permissions requires roles/manage_wildcard"))
	}

	if err := s.enforcer.SetPermissionsForRole(msg.RoleName, perms); err != nil {
		s.log.Error("Failed to update permissions for role %s: %v", msg.RoleName, err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to update permissions"))
	}

	writeAudit(ctx, s.store, s.log, auditFields{
		Event:      activity.EventRolePermissionsUpdate,
		SubjectTyp: "role",
		SubjectID:  msg.RoleName,
	}, map[string]any{
		"role_name":        msg.RoleName,
		"permission_count": len(perms),
		"wildcard":         permissionsContainWildcard(perms),
	})

	return connect.NewResponse(&v1.UpdatePermissionsResponse{
		Message: "permissions updated",
	}), nil
}

func (s *RoleService) AssignRole(ctx context.Context, req *connect.Request[v1.AssignRoleRequest]) (*connect.Response[v1.AssignRoleResponse], error) {
	msg := req.Msg

	if msg.UserId == "" || msg.RoleName == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("user ID and role name are required"))
	}

	// Assigning the built-in admin role from a roles:create grant would make
	// that grant an admin escalation. The first-admin bootstrap uses a
	// different, public path; here only the explicit capability permits it.
	if strings.EqualFold(msg.RoleName, "admin") && !canManageWildcards(ctx, s.enforcer) {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("assigning the admin role requires roles/manage_wildcard"))
	}

	if err := s.store.AssignRole(ctx, msg.UserId, msg.RoleName, "local"); err != nil {
		s.log.Error("Failed to assign role: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to assign role"))
	}

	writeAudit(ctx, s.store, s.log, auditFields{
		Event:      activity.EventRoleAssign,
		SubjectTyp: "user",
		SubjectID:  msg.UserId,
	}, map[string]any{"role_name": msg.RoleName})

	return connect.NewResponse(&v1.AssignRoleResponse{
		Message: "role assigned",
	}), nil
}

func (s *RoleService) UnassignRole(ctx context.Context, req *connect.Request[v1.UnassignRoleRequest]) (*connect.Response[v1.UnassignRoleResponse], error) {
	msg := req.Msg

	if msg.UserId == "" || msg.RoleName == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("user ID and role name are required"))
	}

	if err := s.store.UnassignRole(ctx, msg.UserId, msg.RoleName); err != nil {
		s.log.Error("Failed to unassign role: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to unassign role"))
	}

	writeAudit(ctx, s.store, s.log, auditFields{
		Event:      activity.EventRoleUnassign,
		SubjectTyp: "user",
		SubjectID:  msg.UserId,
	}, map[string]any{"role_name": msg.RoleName})

	return connect.NewResponse(&v1.UnassignRoleResponse{
		Message: "role unassigned",
	}), nil
}

func (s *RoleService) GetUserRoles(ctx context.Context, req *connect.Request[v1.GetUserRolesRequest]) (*connect.Response[v1.GetUserRolesResponse], error) {
	msg := req.Msg

	if msg.UserId == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("user ID is required"))
	}

	roles, err := s.store.GetUserRoleNames(ctx, msg.UserId)
	if err != nil {
		s.log.Error("Failed to get user roles: %v", err)
		return nil, connect.NewError(connect.CodeInternal, errors.New("failed to get user roles"))
	}

	return connect.NewResponse(&v1.GetUserRolesResponse{
		Roles: roles,
	}), nil
}

func dbRoleToProto(role *storage.Role, perms []rbac.Permission) *v1.Role {
	protoPerms := make([]*v1.Permission, 0, len(perms))
	for _, p := range perms {
		protoPerms = append(protoPerms, &v1.Permission{
			Resource: p.Resource,
			Action:   p.Action,
			ObjectId: p.ObjectID,
		})
	}

	return &v1.Role{
		Id:          role.ID,
		Name:        role.Name,
		Description: role.Description,
		IsSystem:    role.IsSystem,
		IsDefault:   role.IsDefault,
		Permissions: protoPerms,
		CreatedAt:   timestamppb.New(role.CreatedAt),
		UpdatedAt:   timestamppb.New(role.UpdatedAt),
	}
}

func protoPermsToRbac(protoPerms []*v1.Permission) []rbac.Permission {
	perms := make([]rbac.Permission, 0, len(protoPerms))
	for _, p := range protoPerms {
		objectID := p.ObjectId
		if objectID == "" {
			objectID = "*"
		}
		perms = append(perms, rbac.Permission{
			Resource: p.Resource,
			Action:   p.Action,
			ObjectID: objectID,
		})
	}
	return perms
}
