// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package mcp

import (
	"context"
	"errors"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	"carbonmine.dev/panel/gen/go/carbonpanel/v1/carbonpanelv1connect"
	"connectrpc.com/connect"
)

// stageBatchRequest is the subset of UpdateServerConfigRequest that describes
// which open batch a stage joins. The window fields are kept together so an
// adopted batch window is sent exactly as read.
type stageBatchRequest struct {
	Window           v1.ConfigApplyWindow
	ApplyAtUnix      int64
	IdleMinutes      int32
	ExpectedBatchID  string
	ExpectedRevision int64
}

// resolveStageBatch supplies the reviewed revision and window for an MCP stage.
//
// Since the batch fence landed the config RPC enforces expected_batch_revision
// for staging, so an MCP stage that sent the zero default was refused as soon
// as another surface advanced the open batch to revision 1.
// MCP is a cross-surface caller: it has no form state of its own to review.
// Read the open batch here and send its id and revision; when the caller did
// not pick a window, join that batch's current window rather than retargeting
// it.
//
// The read and the stage are not atomic. If the batch moves in between, the
// store sees an identity, revision or window mismatch and returns
// ErrUpdateBatchConflict, which the ConfigService maps to FailedPrecondition.
// An explicit revision must name the batch it reviewed: without the id a
// replacement batch at revision zero could otherwise pass the stale check, so
// that call fails closed instead.
func resolveStageBatch(ctx context.Context, cfg carbonpanelv1connect.ConfigServiceClient, serverID string,
	requested stageBatchRequest, expectedBatchID string, expectedRevision *int64,
) (stageBatchRequest, error) {
	res, err := cfg.GetUpdateBatch(ctx, connect.NewRequest(&v1.GetUpdateBatchRequest{ServerId: serverID}))
	if err != nil {
		return stageBatchRequest{}, err
	}
	batch := res.Msg
	if expectedRevision != nil {
		if expectedBatchID == "" {
			return stageBatchRequest{}, connect.NewError(connect.CodeInvalidArgument,
				errors.New("expected_batch_id is required with expected_batch_revision"))
		}
		requested.ExpectedBatchID = expectedBatchID
		requested.ExpectedRevision = *expectedRevision
		if requested.Window == v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_UNSPECIFIED &&
			batch.GetOpen() && batch.GetBatchId() == expectedBatchID {
			requested.Window = batch.GetWindow()
			if requested.Window == v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_UNSPECIFIED {
				requested.Window = v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_NEXT_RESTART
			}
			requested.ApplyAtUnix = batch.GetApplyAtUnix()
			requested.IdleMinutes = batch.GetIdleMinutes()
		}
		return requested, nil
	}
	if !batch.GetOpen() {
		if requested.Window == v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_UNSPECIFIED {
			requested.Window = v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_NEXT_RESTART
		}
		return requested, nil
	}
	if expectedBatchID == "" {
		requested.ExpectedBatchID = batch.GetBatchId()
	} else {
		requested.ExpectedBatchID = expectedBatchID
	}
	requested.ExpectedRevision = batch.GetRevision()
	if requested.Window == v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_UNSPECIFIED {
		if requested.ExpectedBatchID == batch.GetBatchId() {
			requested.Window = batch.GetWindow()
			requested.ApplyAtUnix = batch.GetApplyAtUnix()
			requested.IdleMinutes = batch.GetIdleMinutes()
		}
		if requested.Window == v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_UNSPECIFIED {
			requested.Window = v1.ConfigApplyWindow_CONFIG_APPLY_WINDOW_NEXT_RESTART
		}
	}
	return requested, nil
}

// resolveDiscardBatch reads the open batch at call time so an MCP discard names
// the batch it is about to delete. The RPC checks that identity and revision in
// one transaction; if the batch moves in between, the discard is refused rather
// than deleting the replacement.
func resolveDiscardBatch(ctx context.Context, cfg carbonpanelv1connect.ConfigServiceClient, serverID string) (string, int64, error) {
	res, err := cfg.GetUpdateBatch(ctx, connect.NewRequest(&v1.GetUpdateBatchRequest{ServerId: serverID}))
	if err != nil {
		return "", 0, err
	}
	if !res.Msg.GetOpen() {
		return "", 0, nil
	}
	return res.Msg.GetBatchId(), res.Msg.GetRevision(), nil
}
