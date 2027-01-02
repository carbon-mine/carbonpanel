// SPDX-License-Identifier: MPL-2.0
// This Source Code Form is subject to the terms of the Mozilla Public
// License, v. 2.0. If a copy of the MPL was not distributed with this
// file, You can obtain one at https://mozilla.org/MPL/2.0/.

package minecraft

import (
	"archive/zip"
	"os"
	"path/filepath"
	"testing"

	models "carbonmine.dev/panel/internal/db"
)

func writeJarWithEntry(t *testing.T, path, entryName, content string) {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatalf("create jar: %v", err)
	}
	defer func() { _ = f.Close() }()

	zw := zip.NewWriter(f)
	w, err := zw.Create(entryName)
	if err != nil {
		t.Fatalf("zip create: %v", err)
	}
	if _, err := w.Write([]byte(content)); err != nil {
		t.Fatalf("zip write: %v", err)
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}
}

// TestInspectModSideFabric locks the ME-04 client-only detection for Fabric
// jars, whose `environment` field decides the side.
func TestInspectModSideFabric(t *testing.T) {
	cases := []struct {
		name string
		json string
		want ModSide
	}{
		{"client only", `{"environment": "client"}`, SideClient},
		{"server only", `{"environment": "server"}`, SideServer},
		{"wildcard is both", `{"environment": "*"}`, SideBoth},
		{"empty is both", `{}`, SideBoth},
		{"missing environment is both", `{"id": "x", "version": "1.0"}`, SideBoth},
		{"case insensitive", `{"environment": "CLIENT"}`, SideClient},
	}

	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			jar := filepath.Join(dir, "mod.jar")
			writeJarWithEntry(t, jar, "fabric.mod.json", c.json)

			got, err := InspectModSide(jar)
			if err != nil {
				t.Fatalf("InspectModSide: %v", err)
			}
			if got != c.want {
				t.Errorf("InspectModSide(%s) = %q, want %q", c.json, got, c.want)
			}
		})
	}
}

// TestInspectModSideQuilt checks Quilt's nested quilt_loader.environment.
func TestInspectModSideQuilt(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "quilt.jar")
	writeJarWithEntry(t, jar, "quilt.mod.json", `{"quilt_loader": {"environment": "client"}}`)

	got, err := InspectModSide(jar)
	if err != nil {
		t.Fatalf("InspectModSide: %v", err)
	}
	if got != SideClient {
		t.Errorf("quilt client = %q, want %q", got, SideClient)
	}
}

// TestIsClientOnly is the convenience predicate used by upload guards.
func TestIsClientOnly(t *testing.T) {
	dir := t.TempDir()

	client := filepath.Join(dir, "client.jar")
	writeJarWithEntry(t, client, "fabric.mod.json", `{"environment": "client"}`)
	if ok, err := IsClientOnly(client); err != nil || !ok {
		t.Errorf("IsClientOnly(client) = %v, %v; want true, nil", ok, err)
	}

	server := filepath.Join(dir, "server.jar")
	writeJarWithEntry(t, server, "fabric.mod.json", `{"environment": "server"}`)
	if ok, err := IsClientOnly(server); err != nil || ok {
		t.Errorf("IsClientOnly(server) = %v, %v; want false, nil", ok, err)
	}
}

// TestInspectModSideUnknownForForge: Forge/NeoForge jars declare nothing
// reliable, so they must be "unknown" rather than a wrong guess.
func TestInspectModSideUnknownForForge(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "forge.jar")
	writeJarWithEntry(t, jar, "META-INF/mods.toml", "modLoader=\"javafml\"")

	got, err := InspectModSide(jar)
	if err != nil {
		t.Fatalf("InspectModSide: %v", err)
	}
	if got != SideUnknown {
		t.Errorf("forge jar = %q, want %q", got, SideUnknown)
	}
}

// TestInspectModSidePlugin: Bukkit/Paper plugins are identified by their
// descriptor (plugin.yml / paper-plugin.yml at the jar root), regardless of
// whether the YAML is parseable.
func TestInspectModSidePlugin(t *testing.T) {
	cases := []struct {
		name  string
		entry string
	}{
		{"bukkit plugin", "plugin.yml"},
		{"paper plugin", "paper-plugin.yml"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			jar := filepath.Join(dir, "plugin.jar")
			writeJarWithEntry(t, jar, c.entry, "name: TestPlugin\nversion: 1.0\n")

			got, err := InspectModSide(jar)
			if err != nil {
				t.Fatalf("InspectModSide: %v", err)
			}
			if got != SidePlugin {
				t.Errorf("%s jar = %q, want %q", c.entry, got, SidePlugin)
			}
		})
	}

	// A nested descriptor is not at the jar root and must not count.
	dir := t.TempDir()
	jar := filepath.Join(dir, "nested.jar")
	writeJarWithEntry(t, jar, "sub/dir/plugin.yml", "name: TestPlugin\n")
	if got, err := InspectModSide(jar); err != nil || got != SideUnknown {
		t.Errorf("nested descriptor = %q, %v; want %q, nil", got, err, SideUnknown)
	}
}

// TestInspectModSideForLoader pins the loader-aware plugin descriptor rules:
// plugin.yml is valid on every Bukkit/Paper-family loader, while
// paper-plugin.yml is valid only on Paper and its forks. A non-plugin loader
// recognises neither, so a plugin jar aimed at it stays non-plugin.
func TestInspectModSideForLoader(t *testing.T) {
	pluginLoaders := []models.ModLoader{
		models.ModLoaderBukkit,
		models.ModLoaderSpigot,
		models.ModLoaderPaper,
		models.ModLoaderPurpur,
		models.ModLoaderPufferfish,
		models.ModLoaderFolia,
	}
	paperLoaders := []models.ModLoader{
		models.ModLoaderPaper,
		models.ModLoaderPurpur,
		models.ModLoaderPufferfish,
		models.ModLoaderFolia,
	}

	for _, loader := range pluginLoaders {
		t.Run("plugin.yml/"+string(loader), func(t *testing.T) {
			jar := filepath.Join(t.TempDir(), "plugin.jar")
			writeJarWithEntry(t, jar, "plugin.yml", "name: TestPlugin\n")

			got, err := InspectModSideForLoader(jar, loader)
			if err != nil {
				t.Fatalf("InspectModSideForLoader: %v", err)
			}
			if got != SidePlugin {
				t.Errorf("plugin.yml on %s = %q, want %q", loader, got, SidePlugin)
			}
		})
	}

	for _, loader := range paperLoaders {
		t.Run("paper-plugin.yml/"+string(loader), func(t *testing.T) {
			jar := filepath.Join(t.TempDir(), "paper.jar")
			writeJarWithEntry(t, jar, "paper-plugin.yml", "name: PaperPlugin\n")

			got, err := InspectModSideForLoader(jar, loader)
			if err != nil {
				t.Fatalf("InspectModSideForLoader: %v", err)
			}
			if got != SidePlugin {
				t.Errorf("paper-plugin.yml on %s = %q, want %q", loader, got, SidePlugin)
			}
		})
	}

	for _, loader := range []models.ModLoader{models.ModLoaderBukkit, models.ModLoaderSpigot} {
		t.Run("paper-plugin.yml/"+string(loader)+"/refused", func(t *testing.T) {
			jar := filepath.Join(t.TempDir(), "paper.jar")
			writeJarWithEntry(t, jar, "paper-plugin.yml", "name: PaperPlugin\n")

			got, err := InspectModSideForLoader(jar, loader)
			if err != nil {
				t.Fatalf("InspectModSideForLoader: %v", err)
			}
			if got == SidePlugin {
				t.Errorf("paper-plugin.yml on %s = %q, want non-plugin", loader, got)
			}
		})
	}

	// Mod metadata keeps its existing classification, and a plugin descriptor
	// alone does not make a jar a plugin for a mod loader.
	modJar := filepath.Join(t.TempDir(), "mod.jar")
	writeJarWithEntry(t, modJar, "fabric.mod.json", `{"environment": "*"}`)
	if got, err := InspectModSideForLoader(modJar, models.ModLoaderPaper); err != nil || got != SideBoth {
		t.Errorf("fabric mod on Paper = %q, %v; want %q, nil", got, err, SideBoth)
	}

	pluginJar := filepath.Join(t.TempDir(), "bukkit.jar")
	writeJarWithEntry(t, pluginJar, "plugin.yml", "name: TestPlugin\n")
	if got, err := InspectModSideForLoader(pluginJar, models.ModLoaderFabric); err != nil || got == SidePlugin {
		t.Errorf("plugin.yml on Fabric = %q, %v; want non-plugin, nil", got, err)
	}
}

// TestInspectModSidePluginDescriptorWins: a multi-loader jar (e.g. LuckPerms)
// ships plugin and mod descriptors together; on any loader the jar is a plugin
// artifact first.
func TestInspectModSidePluginDescriptorWins(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "multi.jar")

	f, err := os.Create(jar)
	if err != nil {
		t.Fatalf("create jar: %v", err)
	}
	defer func() { _ = f.Close() }()
	zw := zip.NewWriter(f)
	for _, entry := range []struct{ name, content string }{
		{"fabric.mod.json", `{"environment": "client"}`},
		{"plugin.yml", "name: MultiLoader\n"},
	} {
		w, err := zw.Create(entry.name)
		if err != nil {
			t.Fatalf("zip create: %v", err)
		}
		if _, err := w.Write([]byte(entry.content)); err != nil {
			t.Fatalf("zip write: %v", err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatalf("zip close: %v", err)
	}

	got, err := InspectModSide(jar)
	if err != nil {
		t.Fatalf("InspectModSide: %v", err)
	}
	if got != SidePlugin {
		t.Errorf("multi-loader jar = %q, want %q", got, SidePlugin)
	}
	// A plugin-classified jar is never client-only: the upload guard must
	// keep accepting it.
	if ok, err := IsClientOnly(jar); err != nil || ok {
		t.Errorf("IsClientOnly(multi-loader) = %v, %v; want false, nil", ok, err)
	}
}

// TestInspectModSideMalformedJSON: a corrupt descriptor must not be trusted as
// "both"; it is an error so the caller can reject the upload.
func TestInspectModSideMalformedJSON(t *testing.T) {
	dir := t.TempDir()
	jar := filepath.Join(dir, "bad.jar")
	writeJarWithEntry(t, jar, "fabric.mod.json", "{not json")

	if _, err := InspectModSide(jar); err == nil {
		t.Fatal("expected an error for malformed fabric.mod.json")
	}
}

// TestInspectModSideNotAZip guards the error path.
func TestInspectModSideNotAZip(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "notajar.jar")
	if err := os.WriteFile(path, []byte("plain text"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := InspectModSide(path); err == nil {
		t.Fatal("expected an error for a non-zip file")
	}
}
