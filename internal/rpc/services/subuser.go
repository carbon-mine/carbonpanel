// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"encoding/json"
	"fmt"

	"connectrpc.com/connect"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/activity"
	"carbonmine.dev/panel/internal/auth"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
)

var _ carbonpanelv1connect.SubuserServiceHandler = (*SubuserService)(nil)

// SubuserService manages per-server grants (MINE-139).
type SubuserService struct {
	store *storage.Store
	log   *logger.Logger
}

func NewSubuserService(store *storage.Store, log *logger.Logger) *SubuserService {
	return &SubuserService{store: store, log: log}
}

func (s *SubuserService) ListSubusers(ctx context.Context, req *connect.Request[v1.ListSubusersRequest]) (*connect.Response[v1.ListSubusersResponse], error) {
	subs, err := s.store.ListSubusers(ctx, req.Msg.ServerId)
	if err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to list subusers"))
	}
	out := make([]*v1.SubuserGrant, 0, len(subs))
	for _, sub := range subs {
		username := ""
		if u, err := s.store.GetUser(ctx, sub.UserID); err == nil && u != nil {
			username = u.Username
		}
		out = append(out, &v1.SubuserGrant{
			ServerId: sub.ServerID, UserId: sub.UserID,
			Username: username, Permissions: s.store.SubuserPermissions(ctx, sub.ServerID, sub.UserID),
		})
	}
	return connect.NewResponse(&v1.ListSubusersResponse{Grants: out}), nil
}

func (s *SubuserService) SetSubuser(ctx context.Context, req *connect.Request[v1.SetSubuserRequest]) (*connect.Response[v1.SetSubuserResponse], error) {
	msg := req.Msg
	if _, err := s.store.GetUser(ctx, msg.UserId); err != nil {
		return nil, connect.NewError(connect.CodeNotFound, fmt.Errorf("user not found"))
	}
	if err := s.store.UpsertSubuser(ctx, msg.ServerId, msg.UserId, msg.Permissions); err != nil {
		return nil, connect.NewError(connect.CodeInvalidArgument, err)
	}
	s.auditSubuser(ctx, activity.EventSubuserSet, msg.ServerId, map[string]any{
		"user_id":     msg.UserId,
		"permissions": msg.Permissions,
	})
	return connect.NewResponse(&v1.SetSubuserResponse{Grant: &v1.SubuserGrant{
		ServerId: msg.ServerId, UserId: msg.UserId, Permissions: msg.Permissions,
	}}), nil
}

func (s *SubuserService) RemoveSubuser(ctx context.Context, req *connect.Request[v1.RemoveSubuserRequest]) (*connect.Response[v1.RemoveSubuserResponse], error) {
	if err := s.store.RemoveSubuser(ctx, req.Msg.ServerId, req.Msg.UserId); err != nil {
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to remove subuser"))
	}
	s.auditSubuser(ctx, activity.EventSubuserRemove, req.Msg.ServerId, map[string]any{
		"user_id": req.Msg.UserId,
	})
	return connect.NewResponse(&v1.RemoveSubuserResponse{Success: true}), nil
}

// auditSubuserPermissionsMax bounds the recorded grant list so a very large
// permission set cannot bloat the audit table.
const auditSubuserPermissionsMax = 64

// auditSubuser records a subuser grant change in the Activity tab. Auditing is
// best-effort: a write failure is logged and never changes the RPC result.
// Properties are limited to the target user id and, for a set, the granted
// permissions, with string values capped like every other audit property.
func (s *SubuserService) auditSubuser(ctx context.Context, event, serverID string, props map[string]any) {
	actorID, actorName := "", ""
	if u := auth.GetUserFromContext(ctx); u != nil {
		actorID, actorName = u.ID, u.Username
	}
	bounded := make(map[string]any, len(props))
	for key, value := range props {
		switch typed := value.(type) {
		case string:
			bounded[key] = boundAuditString(typed)
		case []string:
			if len(typed) > auditSubuserPermissionsMax {
				typed = typed[:auditSubuserPermissionsMax]
				bounded["permissions_truncated"] = true
			}
			list := make([]string, len(typed))
			for i, item := range typed {
				list[i] = boundAuditString(item)
			}
			bounded[key] = list
		default:
			bounded[key] = value
		}
	}
	propsJSON := ""
	if encoded, err := json.Marshal(bounded); err != nil {
		// Keep the row even when a value cannot be encoded; the event and
		// subject still matter for the audit trail.
		s.log.Error("Audit properties could not be encoded for %s: %v", event, err)
	} else {
		propsJSON = string(encoded)
	}
	if err := activity.Log(s.store.DB(), activity.Entry{
		ActorID:    actorID,
		ActorName:  actorName,
		Event:      event,
		SubjectTyp: "server",
		SubjectID:  serverID,
		ServerID:   serverID,
		Properties: propsJSON,
	}); err != nil {
		s.log.Error("Audit log failed for %s: %v", event, err)
	}
}
