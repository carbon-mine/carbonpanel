//go:build linux

// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package rpc

import (
	"context"
	"crypto/tls"
	"errors"
	"net/http"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	conn "carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"carbonmine.dev/panel/internal/noderuntime/enroll"
	"connectrpc.com/connect"
)

// These declarations are test-only seam helpers for the shared OSS-377 managed
// fixture. Production node control enrollment lives in
// internal/transport/connect/nodecontrol.

type nodeEnrollmentTLSKey struct{}

type nodeEnrollmentService struct {
	conn.UnimplementedNodeControlServiceHandler
	boundary *enroll.Boundary
}

func (s *nodeEnrollmentService) BeginEnrollmentChallenge(ctx context.Context, req *connect.Request[v1.BeginEnrollmentChallengeRequest]) (*connect.Response[v1.BeginEnrollmentChallengeResponse], error) {
	state, err := bootstrapTLSState(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	reply, err := s.boundary.BeginTLSEnrollment(ctx, enroll.Credential{Kind: enroll.CredentialBootstrap}, req.Msg.GetEnrollmentId(), state)
	return nodeEnrollmentResponse(reply, err)
}

func (s *nodeEnrollmentService) ClaimEnrollment(ctx context.Context, req *connect.Request[v1.ClaimEnrollmentRequest]) (*connect.Response[v1.ClaimEnrollmentResponse], error) {
	state, err := bootstrapTLSState(ctx, req.Header())
	if err != nil {
		return nil, err
	}
	reply, err := s.boundary.ClaimTLSEnrollment(ctx, enroll.Credential{Kind: enroll.CredentialBootstrap}, req.Msg, state)
	return nodeEnrollmentResponse(reply, err)
}

func bootstrapTLSState(ctx context.Context, header http.Header) (*tls.ConnectionState, error) {
	state, _ := ctx.Value(nodeEnrollmentTLSKey{}).(*tls.ConnectionState)
	if state == nil || len(state.PeerCertificates) != 0 || header.Get("Authorization") != "" || header.Get("Cookie") != "" {
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("bootstrap domain required"))
	}
	return state, nil
}

func nodeEnrollmentResponse[T any](reply *T, err error) (*connect.Response[T], error) {
	if err == nil {
		return connect.NewResponse(reply), nil
	}
	switch {
	case errors.Is(err, enroll.ErrRateLimited):
		return nil, connect.NewError(connect.CodeResourceExhausted, errors.New("enrollment challenge limit reached"))
	case errors.Is(err, enroll.ErrMissingProof):
		return nil, connect.NewError(connect.CodeInvalidArgument, errors.New("required enrollment proof missing"))
	case errors.Is(err, enroll.ErrTopology), errors.Is(err, enroll.ErrScope), errors.Is(err, enroll.ErrRefused),
		errors.Is(err, enroll.ErrMismatchedKey), errors.Is(err, enroll.ErrStaleNonce),
		errors.Is(err, enroll.ErrReplay), errors.Is(err, enroll.ErrRevoked):
		return nil, connect.NewError(connect.CodePermissionDenied, errors.New("enrollment refused"))
	case errors.Is(err, context.Canceled):
		return nil, connect.NewError(connect.CodeCanceled, context.Canceled)
	case errors.Is(err, context.DeadlineExceeded):
		return nil, connect.NewError(connect.CodeDeadlineExceeded, context.DeadlineExceeded)
	default:
		return nil, connect.NewError(connect.CodeUnavailable, errors.New("enrollment unavailable"))
	}
}
