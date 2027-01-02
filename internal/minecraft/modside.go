// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package minecraft

import (
	"archive/zip"
	"encoding/json"
	"fmt"
	"io"
	"strings"

	models "carbonmine.dev/panel/internal/db"
)

// ModSide describes which Minecraft side a mod artifact targets.
type ModSide string

const (
	// SideClient means the mod is client-only and will crash a dedicated server.
	SideClient ModSide = "client"
	// SideServer means the mod targets the server side only.
	SideServer ModSide = "server"
	// SideBoth means the mod runs on both sides (the Fabric default).
	SideBoth ModSide = "both"
	// SideUnknown means the metadata declares nothing reliable (e.g. Forge).
	SideUnknown ModSide = "unknown"
	// SidePlugin means the jar is a Bukkit/Paper plugin: it carries a
	// plugin.yml or paper-plugin.yml descriptor at the jar root instead of
	// mod metadata. Multi-loader jars (e.g. LuckPerms) may carry both plugin
	// and mod descriptors; the plugin descriptor wins because it names the
	// content type a Paper-family server loads.
	SidePlugin ModSide = "plugin"
)

// InspectModSide reads a mod jar's metadata to determine whether it targets the
// client, the server, or both. Client-only mods crash dedicated servers at class
// load, so a panel must catch them before installing (ME-04).
//
// Bukkit/Paper plugins are identified by descriptor presence (plugin.yml or
// paper-plugin.yml at the jar root) rather than parsed contents. Fabric and
// Quilt declare an explicit environment; Forge and NeoForge have no reliable
// equivalent, so those return SideUnknown rather than guessing.
func InspectModSide(jarPath string) (ModSide, error) {
	return inspectModSide(jarPath, []string{"plugin.yml", "paper-plugin.yml"})
}

// InspectModSideForLoader is InspectModSide with the loader's plugin metadata
// rules applied. Every Bukkit/Paper-family loader (the loaders whose content
// directory is "plugins") accepts plugin.yml, but only Paper and its forks
// understand paper-plugin.yml. A jar with a descriptor this loader cannot read
// therefore stays non-plugin instead of being accepted by the loader-agnostic
// inspection. Mod metadata is unchanged.
func InspectModSideForLoader(jarPath string, loader models.ModLoader) (ModSide, error) {
	return inspectModSide(jarPath, pluginDescriptorsForLoader(loader))
}

// pluginDescriptorsForLoader returns the plugin descriptors the loader
// recognises. A loader with no plugin directory recognises none, which lets
// callers use the result to reject a plugin jar aimed at a mod loader.
func pluginDescriptorsForLoader(loader models.ModLoader) []string {
	if GetModLoaderInfo(loader).ModsDirectory != "plugins" {
		return nil
	}
	switch loader {
	case models.ModLoaderPaper, models.ModLoaderPurpur, models.ModLoaderFolia, models.ModLoaderPufferfish:
		return []string{"plugin.yml", "paper-plugin.yml"}
	default:
		return []string{"plugin.yml"}
	}
}

func inspectModSide(jarPath string, pluginDescriptors []string) (ModSide, error) {
	r, err := zip.OpenReader(jarPath)
	if err != nil {
		return SideUnknown, fmt.Errorf("open mod jar: %w", err)
	}
	defer func() { _ = r.Close() }()

	for _, name := range pluginDescriptors {
		if findZipEntry(&r.Reader, name) != nil {
			return SidePlugin, nil
		}
	}

	for _, name := range []string{"fabric.mod.json", "quilt.mod.json"} {
		f := findZipEntry(&r.Reader, name)
		if f == nil {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return SideUnknown, fmt.Errorf("read %s: %w", name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			return SideUnknown, fmt.Errorf("read %s: %w", name, err)
		}

		var meta struct {
			Environment string `json:"environment"`
			QuiltLoader struct {
				Environment string `json:"environment"`
			} `json:"quilt_loader"`
		}
		if err := json.Unmarshal(data, &meta); err != nil {
			return SideUnknown, fmt.Errorf("parse %s: %w", name, err)
		}

		env := meta.Environment
		if env == "" {
			env = meta.QuiltLoader.Environment
		}
		return sideFromEnvironment(env), nil
	}

	return SideUnknown, nil
}

// IsClientOnly reports whether the jar targets the client exclusively. It
// returns false for unknown metadata; callers that must be strict should check
// InspectModSide directly.
func IsClientOnly(jarPath string) (bool, error) {
	side, err := InspectModSide(jarPath)
	if err != nil {
		return false, err
	}
	return side == SideClient, nil
}

// sideFromEnvironment maps a Fabric/Quilt environment string to a ModSide. An
// empty or "*" environment means both sides.
func sideFromEnvironment(env string) ModSide {
	switch strings.ToLower(strings.TrimSpace(env)) {
	case "client":
		return SideClient
	case "server":
		return SideServer
	default:
		return SideBoth
	}
}

func findZipEntry(r *zip.Reader, name string) *zip.File {
	for _, f := range r.File {
		if strings.EqualFold(f.Name, name) {
			return f
		}
	}
	return nil
}
