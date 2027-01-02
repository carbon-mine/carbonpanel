// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package services

import (
	"context"
	"os"
	"testing"

	v1 "carbonmine.dev/panel/gen/go/carbonpanel/v1"
	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/platform/logger"
	"carbonmine.dev/panel/internal/platform/upload"
	"connectrpc.com/connect"
	"github.com/stretchr/testify/require"
)

// TestImportUploadedModPluginGate covers the stageUploadedMod plugins/ gate:
// a Paper-family server stages only jars it can actually load, and a refusal
// removes both the temp file and the upload session before any bytes land in
// the staged tree.
func TestImportUploadedModPluginGate(t *testing.T) {
	ctx := context.Background()

	newService := func(t *testing.T, id string, loader storage.ModLoader) (*ModService, *storage.Server, *upload.Manager) {
		t.Helper()
		store, server, um := newContentStageFixture(t, id, storage.StatusRunning)
		server.ModLoader = loader
		require.NoError(t, store.UpdateServer(ctx, server))
		return NewModService(store, nil, um, logger.New()), server, um
	}

	t.Run("paper plugin is staged on Paper", func(t *testing.T) {
		svc, server, um := newService(t, "plugin-gate-ok", storage.ModLoaderPaper)
		jar := zipArchiveBytes(t, map[string]string{"paper-plugin.yml": "name: PaperOnly\n"})
		session := uploadSession(t, um, "paperonly.jar", jar)

		res, err := svc.ImportUploadedMod(ctx, connect.NewRequest(&v1.ImportUploadedModRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
			Stage:           true,
		}))
		require.NoError(t, err)
		require.True(t, res.Msg.GetStaged())
		require.Len(t, stagedFiles(t, server.DataPath), 1)
	})

	t.Run("mod-only jar is refused on Paper", func(t *testing.T) {
		svc, server, um := newService(t, "plugin-gate-mod", storage.ModLoaderPaper)
		jar := zipArchiveBytes(t, map[string]string{"fabric.mod.json": `{"environment": "*"}`})
		session := uploadSession(t, um, "modonly.jar", jar)
		tempPath, _, err := um.GetTempPathFor(session, uploadOwnerID(ctx))
		require.NoError(t, err)

		_, err = svc.ImportUploadedMod(ctx, connect.NewRequest(&v1.ImportUploadedModRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
			Stage:           true,
		}))
		require.Error(t, err)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
		require.Contains(t, err.Error(), "not a recognised plugin")
		require.Empty(t, stagedFiles(t, server.DataPath), "refused upload must not stage bytes")
		requireTempAndSessionCleaned(t, um, session, tempPath)
	})

	t.Run("corrupt jar is refused without leaking the staging path", func(t *testing.T) {
		svc, server, um := newService(t, "plugin-gate-corrupt", storage.ModLoaderPaper)
		session := uploadSession(t, um, "corrupt.jar", []byte("not a zip archive"))
		tempPath, _, err := um.GetTempPathFor(session, uploadOwnerID(ctx))
		require.NoError(t, err)

		_, err = svc.ImportUploadedMod(ctx, connect.NewRequest(&v1.ImportUploadedModRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
			Stage:           true,
		}))
		require.Error(t, err)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
		require.Contains(t, err.Error(), "plugin jar could not be read")
		require.NotContains(t, err.Error(), tempPath)
		require.NotContains(t, err.Error(), "corrupt.jar")
		require.Empty(t, stagedFiles(t, server.DataPath), "refused upload must not stage bytes")
		requireTempAndSessionCleaned(t, um, session, tempPath)
	})

	t.Run("paper-only jar is refused on Spigot", func(t *testing.T) {
		svc, server, um := newService(t, "plugin-gate-spigot", storage.ModLoaderSpigot)
		jar := zipArchiveBytes(t, map[string]string{"paper-plugin.yml": "name: PaperOnly\n"})
		session := uploadSession(t, um, "paperonly.jar", jar)
		tempPath, _, err := um.GetTempPathFor(session, uploadOwnerID(ctx))
		require.NoError(t, err)

		_, err = svc.ImportUploadedMod(ctx, connect.NewRequest(&v1.ImportUploadedModRequest{
			ServerId:        server.ID,
			UploadSessionId: session,
			Stage:           true,
		}))
		require.Error(t, err)
		require.Equal(t, connect.CodeInvalidArgument, connect.CodeOf(err))
		require.Empty(t, stagedFiles(t, server.DataPath), "refused upload must not stage bytes")
		requireTempAndSessionCleaned(t, um, session, tempPath)
	})
}

func requireTempAndSessionCleaned(t *testing.T, um *upload.Manager, session, tempPath string) {
	t.Helper()
	_, _, err := um.GetTempPathFor(session, "")
	require.Error(t, err, "refused upload session must be cleaned up")
	_, statErr := os.Stat(tempPath)
	require.True(t, os.IsNotExist(statErr), "refused upload temp file must be removed")
}
