// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"fmt"

	"connectrpc.com/connect"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/activity"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"google.golang.org/protobuf/types/known/timestamppb"
)

var _ carbonpanelv1connect.ActivityServiceHandler = (*ActivityService)(nil)

// ActivityService serves the audit-trail read API (MINE-141).
type ActivityService struct {
	store *storage.Store
	log   *logger.Logger
}

func NewActivityService(store *storage.Store, log *logger.Logger) *ActivityService {
	return &ActivityService{store: store, log: log}
}

func (s *ActivityService) ListActivityLogs(ctx context.Context, req *connect.Request[v1.ListActivityLogsRequest]) (*connect.Response[v1.ListActivityLogsResponse], error) {
	msg := req.Msg
	entries, err := activity.List(s.store.DB().WithContext(ctx), msg.ServerId, msg.Actor, msg.Since.AsTime(), clampLimit(int(msg.Limit)))
	if err != nil {
		s.log.Error("Failed to list activity logs: %v", err)
		return nil, connect.NewError(connect.CodeInternal, fmt.Errorf("failed to list activity logs"))
	}
	out := make([]*v1.ActivityLogEntry, len(entries))
	for i, e := range entries {
		out[i] = &v1.ActivityLogEntry{
			Id: e.ID, ActorId: e.ActorID, ActorName: e.ActorName, Ip: e.IP,
			Event: e.Event, SubjectType: e.SubjectTyp, SubjectId: e.SubjectID,
			Properties: e.Properties, CreatedAt: timestamppb.New(e.CreatedAt),
			RequestId: e.RequestID,
		}
	}
	return connect.NewResponse(&v1.ListActivityLogsResponse{Entries: out}), nil
}
