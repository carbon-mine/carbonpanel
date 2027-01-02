// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package handlers

import (
	"context"
	"fmt"
	"os"
	"strings"

	storage "carbonmine.dev/panel/internal/db"
	"carbonmine.dev/panel/internal/minecraft"
	"carbonmine.dev/panel/internal/nodestorage"
)

// serverStorageNode returns the storage view of the server's node and whether
// that node's data root is reachable only through the node storage transport.
// The classification is read-only: callers open an accessor rather than
// treating a transport-only data root as a controller-side directory.
func serverStorageNode(ctx context.Context, store *storage.Store, server *storage.Server) (nodestorage.NodeInfo, bool, error) {
	if server == nil {
		return nodestorage.NodeInfo{}, false, fmt.Errorf("server is required")
	}
	if nodestorage.IsLegacyLocalNodeID(server.NodeID) {
		return nodestorage.LocalNode(), false, nil
	}
	if store == nil {
		return nodestorage.NodeInfo{}, false, fmt.Errorf("store is required to resolve node storage")
	}
	node, err := store.GetNode(ctx, server.NodeID)
	if err != nil {
		return nodestorage.NodeInfo{}, false, fmt.Errorf("resolve storage node %q: %w", server.NodeID, err)
	}
	info := node.StorageInfo()
	return info, nodestorage.RequiresRemoteTransport(info), nil
}

// resolverFrom picks the resolver a variadic caller supplied. A nil resolver
// keeps the transport fail-closed because the resolver methods refuse it.
func resolverFrom(resolvers []*nodestorage.Resolver) *nodestorage.Resolver {
	if len(resolvers) > 0 {
		return resolvers[0]
	}
	return nil
}

// serverDataDirectory is the server's data root on the node's mapped storage.
// A remote node with no reachable storage returns ErrUnavailable.
func serverDataDirectory(ctx context.Context, store *storage.Store, server *storage.Server, write bool, resolvers ...*nodestorage.Resolver) (string, error) {
	if server == nil {
		return "", fmt.Errorf("server is required")
	}
	root := server.DataPath
	if !nodestorage.IsLegacyLocalNodeID(server.NodeID) {
		info, _, err := serverStorageNode(ctx, store, server)
		if err != nil {
			return "", err
		}
		if write {
			root, err = nodestorage.EnsureDataRoot(info, server.DataPath, resolvers...)
		} else {
			root, err = nodestorage.MapDataPath(info, server.DataPath, resolvers...)
		}
		if err != nil {
			return "", err
		}
	}
	return root, nil
}

// modsDirectory is the mods folder on the node's mapped storage. An empty
// string means this loader has no mods directory.
func modsDirectory(ctx context.Context, store *storage.Store, server *storage.Server, write bool, resolvers ...*nodestorage.Resolver) (string, error) {
	root, err := serverDataDirectory(ctx, store, server, write, resolvers...)
	if err != nil {
		return "", err
	}
	return minecraft.GetModsPath(root, server.ModLoader), nil
}

// installedModJars lists jar names already present for a server. An
// unreachable remote node yields an empty set so a controller copy of the
// data path is not reported as installed.
func installedModJars(ctx context.Context, store *storage.Store, server *storage.Server, resolvers ...*nodestorage.Resolver) map[string]bool {
	installed := map[string]bool{}
	info, transport, err := serverStorageNode(ctx, store, server)
	if err != nil {
		return installed
	}
	if transport {
		modsDir := minecraft.GetModsPath("", server.ModLoader)
		if modsDir == "" {
			return installed
		}
		accessor, err := resolverFrom(resolvers).ForExisting(ctx, info, server.DataPath)
		if err != nil {
			return installed
		}
		defer func() { _ = accessor.Close() }()
		files, err := accessor.ReadDir(modsDir)
		if err != nil {
			return installed
		}
		for _, f := range files {
			if !f.IsDir() && strings.HasSuffix(f.Name(), ".jar") {
				installed[strings.ToLower(f.Name())] = true
			}
		}
		return installed
	}
	modsDir, err := modsDirectory(ctx, store, server, false, resolvers...)
	if err != nil || modsDir == "" {
		return installed
	}
	files, err := os.ReadDir(modsDir)
	if err != nil {
		return installed
	}
	for _, f := range files {
		if !f.IsDir() && strings.HasSuffix(f.Name(), ".jar") {
			installed[strings.ToLower(f.Name())] = true
		}
	}
	return installed
}
