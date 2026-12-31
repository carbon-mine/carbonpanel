// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"connectrpc.com/connect"
	"github.com/athNdev/carbon-panel/internal/activity"
	"github.com/athNdev/carbon-panel/internal/auth"
	storage "github.com/athNdev/carbon-panel/internal/db"
	"github.com/athNdev/carbon-panel/internal/docker"
	v1 "github.com/athNdev/carbon-panel/pkg/proto/carbonpanel/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"
)

// ReplaceNodeDaemon requires nodes/update on this ID. A second fresh Info
// observation must match the operator's complete preview before any write.
func (s *NodeService) ReplaceNodeDaemon(ctx context.Context, req *connect.Request[v1.ReplaceNodeDaemonRequest]) (*connect.Response[v1.ReplaceNodeDaemonResponse], error) {
	actor := auth.GetUserFromContext(ctx)
	if actor == nil || actor.ID == "" {
		return nil, connect.NewError(connect.CodeUnauthenticated, errors.New("operator identity required"))
	}
	if req.Msg.Id == "" {
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("node ID is required"))
	}
	node, err := s.store.GetNode(ctx, req.Msg.Id)
	if err != nil {
		return nil, replacementError(err)
	}
	if s.pool == nil || s.inspectReplacement == nil || !strings.HasPrefix(node.Host, "tcp://") || isLocalDockerHost(node.Host) || node.ID == s.pool.GetDefaultNodeID() {
		return nil, replacementError(storage.ErrUnsafeReplacement)
	}
	if err := s.store.CheckDaemonReplacement(ctx, node, ""); err != nil {
		return nil, replacementError(err)
	}
	observed, err := s.inspectReplacement(ctx, node)
	if errors.Is(err, docker.ErrDaemonIdentity) {
		return nil, connect.NewError(connect.CodeFailedPrecondition, errors.New("expected a different, empty Docker daemon"))
	}
	if err != nil {
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("could not verify replacement daemon"))
	}
	preview := &v1.DaemonReplacement{
		AcceptedId: node.DaemonID, ObservedId: observed, EndpointGeneration: node.EndpointGeneration,
		NodeCreatedAt: timestamppb.New(node.CreatedAt), NodeName: node.Name,
	}
	if req.Msg.Confirmation == nil {
		if err := s.store.CheckDaemonReplacement(ctx, node, observed); err != nil {
			return nil, replacementError(err)
		}
		return connect.NewResponse(&v1.ReplaceNodeDaemonResponse{Preview: preview}), nil
	}
	if !proto.Equal(req.Msg.Confirmation, preview) {
		return nil, replacementError(storage.ErrNodeUpdateConflict)
	}
	props, err := json.Marshal(map[string]any{"previous_daemon_id": node.DaemonID, "accepted_daemon_id": observed, "endpoint_generation": node.EndpointGeneration + 1})
	if err != nil {
		return nil, replacementError(err)
	}
	err = s.store.ReplaceNodeDaemon(ctx, node, observed, func(tx *storage.Store) error {
		return activity.Log(tx.DB(), activity.Entry{
			ActorID: actor.ID, ActorName: actor.Username, Event: "node.daemon_replaced",
			SubjectTyp: "node", SubjectID: node.ID, Properties: string(props),
		})
	})
	if err != nil {
		return nil, replacementError(err)
	}
	s.pool.ForgetReplacedDaemon(node)
	return connect.NewResponse(&v1.ReplaceNodeDaemonResponse{Replaced: true}), nil
}

func replacementError(err error) error {
	switch {
	case errors.Is(err, storage.ErrNodeNotFound):
		return connect.NewError(connect.CodeNotFound, storage.ErrNodeNotFound)
	case errors.Is(err, storage.ErrUnsafeReplacement):
		return connect.NewError(connect.CodeFailedPrecondition, storage.ErrUnsafeReplacement)
	case errors.Is(err, storage.ErrNodeUpdateConflict):
		return connect.NewError(connect.CodeAborted, errors.New("node or daemon changed, review the replacement again"))
	default:
		return connect.NewError(connect.CodeInternal, errors.New("could not verify or record daemon replacement"))
	}
}
