#!/usr/bin/env python3
# SPDX-License-Identifier: MPL-2.0
# Offline, scoped fixture for the portable Linux node installer (OSS-379).
# Builds the installer once, then exercises the exported CLI surface inside a
# temporary directory. No live host, no service, no network, no global config.
# Also checks the standalone installer and command launchers.

import base64
import hashlib
import json
import os
import pathlib
import shutil
import subprocess
import sys
import tempfile

ROOT = pathlib.Path(__file__).resolve().parents[3]
WRAPPER = pathlib.Path(__file__).with_name("install-node.sh")
GOCMD = ["go", "build"]
NOW = "2026-11-18T12:00:00Z"
# render-daemon looks up the real path /run/user/<uid>. A uid no host is likely
# to use keeps a login session on this machine from changing the result.
ROOTLESS_UID = 987654
ROOTLESS_RUN = f"/run/user/{ROOTLESS_UID}"

results = []


def check(name, fn):
    try:
        fn()
    except Exception as exc:  # noqa: BLE001 - fixture reports all failures
        import traceback

        detail = str(exc) + "\n" + traceback.format_exc(limit=4)
        results.append((name, False, detail))
    else:
        results.append((name, True, ""))


def run(binary, verb, *flags, expect=0):
    proc = subprocess.run(
        [str(binary), verb, *flags], cwd=ROOT, capture_output=True, text=True
    )
    if proc.returncode != expect:
        raise AssertionError(
            f"{verb} exit {proc.returncode} (want {expect}): {proc.stderr.strip()}"
        )
    return proc


def jout(proc):
    return json.loads(proc.stdout)


def write(path, content):
    path = pathlib.Path(path)
    path.parent.mkdir(parents=True, exist_ok=True)
    path.write_text(content, encoding="utf-8")


def make_artifact(root, version, content):
    art = pathlib.Path(root) / ("artifact-" + version)
    write(art / "bin" / "carbon-node", content)
    digest = hashlib.sha256(content.encode()).hexdigest()
    manifest = {
        "schema": "carbon-panel-node-artifact/v1",
        "name": "carbon-node",
        "version": version,
        "os": "linux",
        "arch": "amd64",
        "files": {"bin/carbon-node": digest},
    }
    write(art / "manifest.json", json.dumps(manifest, indent=2))
    return art


def build_binary(tmp):
    out = pathlib.Path(tmp) / "carbon-node-installer"
    proc = subprocess.run(
        GOCMD + ["-o", str(out), "./cmd/carbon-node-installer"],
        cwd=ROOT,
        capture_output=True,
        text=True,
    )
    if proc.returncode != 0:
        raise AssertionError(f"go build failed: {proc.stderr}")
    return out


def test_standalone_installer():
    # Guests may receive just scripts/install-node.sh and a compiled binary.
    # Only the source-tree fallback has a different checkout depth.
    source = WRAPPER.read_bytes()
    deep = b'$(dirname "$0")/../../..'
    assert source.count(deep) == 1, "expected one checkout root in the installer"
    standalone = ROOT / "scripts" / "install-node.sh"
    assert standalone.read_bytes() == source.replace(deep, b'$(dirname "$0")/..'), (
        "refresh scripts/install-node.sh from deploy/node/installer and adjust ROOT"
    )


def test_command_launchers():
    # Exercise forwarding without ever invoking the systemd fixture itself.
    with tempfile.TemporaryDirectory(prefix="installer checkout ") as directory:
        root = pathlib.Path(directory)
        caller = root / "caller"
        write(caller / "sentinel", "")
        (root / "scripts").mkdir()
        target = root / "deploy/node/installer"
        target.mkdir(parents=True)
        args = ["--preflight", "two words", "", "literal $HOME"]
        for name in ("build-runtime-installer.sh", "qualify-node-installer-systemd.sh"):
            shutil.copyfile(ROOT / "scripts" / name, root / "scripts" / name)
            (target / name).write_bytes(
                b'[[ -f sentinel ]] || exit 1\nprintf "%s\\n" "${0##*/}" "$@"\nexit 37\n'
            )
            result = subprocess.run(
                [shutil.which("bash") or "bash", f"../scripts/{name}", *args],
                cwd=caller, text=True, capture_output=True, timeout=15,
            )
            assert result.returncode == 37, (name, result.returncode, result.stderr)
            assert result.stdout.splitlines() == [name, *args], (name, result.stdout)


def test_wrapper_syntax_and_guard():
    text = WRAPPER.read_text(encoding="utf-8")
    try:
        from tree_sitter import Language, Parser
        import tree_sitter_bash

        parser = Parser(Language(tree_sitter_bash.language()))
        tree = parser.parse(text.encode("utf-8"))

        def has_error(node):
            if node.type == "ERROR" or node.is_missing:
                return True
            return any(has_error(child) for child in node.children)

        assert not has_error(tree.root_node), "tree-sitter found a shell syntax error"
    except ImportError:
        # Fall back to structural checks if no parser is installed.
        assert "#!/usr/bin/env bash" in text
        assert "set -euo pipefail" in text
    forbidden = ["systemctl", "rm -rf /", "chmod 777", " >>/etc/", " >/etc/"]
    for token in forbidden:
        assert token not in text, f"wrapper contains forbidden global action: {token}"
    assert "set -euo pipefail" in text
    assert "--apply" in text and 'APPLY=true' in text
    assert "DRY RUN" in text
    for flag in ("--state-dir", "--data-dir", "--artifact", "--backup-dir"):
        assert flag in text, f"wrapper does not expose {flag}"
    # render-daemon is read-only and must stay in the no-apply allowlist.
    assert "verify | status | render-daemon)" in text
    assert "--daemon-spec" in text
    for global_path in ("/etc/docker", "/var/lib/docker", "/var/run/docker.sock"):
        assert global_path not in text, f"wrapper contains a global host path: {global_path}"


def main():
    with tempfile.TemporaryDirectory(prefix="node-installer-fixture-") as tmp:
        binary = build_binary(tmp)
        state = pathlib.Path(tmp) / "state"
        data = pathlib.Path(tmp) / "data"

        def t_identity_and_bundle():
            one = jout(run(binary, "init", "-state-dir", str(state)))
            two = jout(run(binary, "init", "-state-dir", str(state)))
            assert one["node_id"] == two["node_id"], "identity regenerated"
            other = jout(run(binary, "init", "-state-dir", str(pathlib.Path(tmp) / "state2")))
            assert other["node_id"] != one["node_id"], "identities collide"

            bundle = jout(
                run(
                    binary,
                    "bundle",
                    "-state-dir",
                    str(state),
                    "-label",
                    "node-fixture",
                    "-capabilities",
                    "ROOTLESS,PRIVATE_SOCKET",
                    "-ttl",
                    "10m",
                )
            )
            assert bundle["node_id"] == one["node_id"]
            assert bundle["scope"]["node_id"] == one["node_id"]
            assert bundle["scope"]["capabilities"] == ["ROOTLESS", "PRIVATE_SOCKET"]
            assert bundle["approved_public_key_spki"] == one["approved_public_key_spki"]

            secret = (state / "enrollment.secret").read_text(encoding="utf-8").strip()
            assert len(secret) >= 32
            salt = base64.b64decode(bundle["enrollment_salt"])
            want = hashlib.sha256(salt + secret.encode()).digest()
            assert base64.b64encode(want).decode() == bundle["enrollment_secret_digest"], "digest mismatch"
            for name in ("bundle.json", "create_enrollment_request.json", "identity.json"):
                text = (state / name).read_text(encoding="utf-8")
                assert secret not in text, f"{name} leaked the secret"
                assert "PRIVATE KEY" not in text, f"{name} leaked a private key"
            create_req = json.loads((state / "create_enrollment_request.json").read_text())
            for field in (
                "nodeId",
                "approvedPublicKeySpki",
                "approvedKeyFingerprint",
                "enrollmentSecretDigest",
                "enrollmentSalt",
                "csrPre",
            ):
                assert field in create_req, f"shared proto field missing: {field}"
            return bundle

        bundle = {}

        def t_claim():
            challenge = {
                "challenge_id": "chal-fixture",
                "server_nonce": base64.b64encode(b"0123456789abcdef0123456789abcdef").decode(),
                "expires_at": "2026-11-18T12:05:00Z",
                "node_id": bundle["node_id"],
                "enrollment_id": "enr-fixture",
                "channel_context": base64.b64encode(b"server-derived-channel").decode(),
            }
            chfile = pathlib.Path(tmp) / "challenge.json"
            write(chfile, json.dumps(challenge))
            proc = run(
                binary,
                "claim",
                "-state-dir",
                str(state),
                "-challenge",
                str(chfile),
                "-now",
                NOW,
            )
            claim = jout(proc)
            assert claim["enrollmentToken"] == (state / "enrollment.secret").read_text().strip()
            assert claim["challengeId"] == "chal-fixture"
            assert claim["freshClaimSignature"], "missing fresh claim signature"
            replay = run(
                binary,
                "claim",
                "-state-dir",
                str(state),
                "-challenge",
                str(chfile),
                "-now",
                NOW,
                expect=1,
            )
            assert "already consumed" in replay.stderr, replay.stderr

        def t_artifact_upgrade_rollback():
            write(data / "world" / "level.dat", "precious-world")
            a1 = make_artifact(tmp, "1.0.0", "binary-v1")
            a2 = make_artifact(tmp, "2.0.0", "binary-v2")
            run(
                binary,
                "verify",
                "-artifact",
                str(a1),
                "-target-os",
                "linux",
                "-target-arch",
                "amd64",
            )
            write(a1 / "bin" / "carbon-node", "tampered")
            bad = run(
                binary,
                "verify",
                "-artifact",
                str(a1),
                "-target-os",
                "linux",
                "-target-arch",
                "amd64",
                expect=1,
            )
            assert "integrity" in bad.stderr.lower(), bad.stderr
            write(a1 / "bin" / "carbon-node", "binary-v1")

            up = jout(
                run(
                    binary,
                    "upgrade",
                    "-state-dir",
                    str(state),
                    "-artifact",
                    str(a1),
                    "-target-os",
                    "linux",
                    "-target-arch",
                    "amd64",
                )
            )
            assert up["active_version"] == "1.0.0"
            up2 = jout(
                run(
                    binary,
                    "upgrade",
                    "-state-dir",
                    str(state),
                    "-artifact",
                    str(a2),
                    "-target-os",
                    "linux",
                    "-target-arch",
                    "amd64",
                )
            )
            assert up2["active_version"] == "2.0.0"
            rb = jout(run(binary, "rollback", "-state-dir", str(state)))
            assert rb["active_version"] == "1.0.0"
            assert (data / "world" / "level.dat").read_text() == "precious-world"

        def t_volume():
            binding = jout(
                run(binary, "import", "-state-dir", str(state), "-data-dir", str(data))
            )
            assert binding["file_count"] >= 1 and binding["volume_id"]
            backup = pathlib.Path(tmp) / "snapshot"
            run(binary, "backup", "-data-dir", str(data), "-backup-dir", str(backup))
            again = run(
                binary,
                "backup",
                "-data-dir",
                str(data),
                "-backup-dir",
                str(backup),
                expect=1,
            )
            assert "already exists" in again.stderr
            write(data / "world" / "level.dat", "damaged")
            write(data / "keep-me.txt", "unrelated")
            run(
                binary,
                "recover",
                "-data-dir",
                str(data),
                "-backup-dir",
                str(backup),
            )
            assert (data / "world" / "level.dat").read_text() == "precious-world"
            assert (data / "keep-me.txt").exists(), "recovery deleted unrelated data"
            write(backup / "world" / "level.dat", "tampered")
            bad = run(
                binary,
                "recover",
                "-data-dir",
                str(data),
                "-backup-dir",
                str(backup),
                expect=1,
            )
            assert "integrity" in bad.stderr.lower()
            assert (data / "world" / "level.dat").read_text() == "precious-world"

        def t_daemon_render():
            def spec(mode, socket, uid):
                return {
                    "node_id": "node-daemon-cli",
                    "mode": mode,
                    "config_path": "/srv/carbon-node/state/daemon.json",
                    "socket_path": socket,
                    "pidfile": socket.rsplit("/", 1)[0] + "/docker.pid",
                    "data_root": "/srv/carbon-node/state/docker/data",
                    "exec_root": "/srv/carbon-node/state/docker/exec",
                    "containerd_namespace": "carbon-node-cli",
                    "bridge_cidr": "10.231.0.1/24",
                    "port_range": "30000-31000",
                    "storage_driver": "overlay2",
                    "runtime_uid": uid,
                    "runtime_root": ROOTLESS_RUN + "/carbon-node" if mode == "rootless" else "/run/carbon-node",
                    "state_root": "/srv/carbon-node/state",
                }

            for mode, socket, uid in (
                ("rootless", ROOTLESS_RUN + "/carbon-node/docker.sock", ROOTLESS_UID),
                ("rootful", "/run/carbon-node/docker.sock", 0),
            ):
                specfile = pathlib.Path(tmp) / ("daemon-" + mode + ".json")
                write(specfile, json.dumps(spec(mode, socket, uid)))
                rendered = jout(run(binary, "render-daemon", "-daemon-spec", str(specfile)))
                assert rendered["mode"] == mode
                unit, config = rendered["unit"], rendered["config"]
                cfg = json.loads(config)
                # One source of options: config keys appear exactly once, and
                # the unit repeats no option flag (only --config-file).
                assert len(cfg) == len(set(cfg))
                assert "bridge" not in cfg, "canonical config must not emit bridge=none with bip"
                assert '"bridge"' not in config
                for key in ("hosts", "data-root", "exec-root", "storage-driver", "bip"):
                    assert config.count('"' + key + '"') == 1, key
                assert config.count('"no-new-privileges"') == 1
                assert "--config-file=/srv/carbon-node/state/daemon.json" in unit
                for flag in ("--host=", "--data-root=", "--storage-driver=", "--bip="):
                    assert flag not in unit, f"unit duplicates {flag}"
                assert unit.count("ExecStart=") == 1
                if mode == "rootless":
                    assert "WantedBy=default.target" in unit
                    assert "ExecStart=/usr/bin/dockerd-rootless.sh" in unit
                    assert "XDG_RUNTIME_DIR=" + ROOTLESS_RUN in unit
                    assert "\nUser=" not in unit
                    assert "systemctl --user" in rendered["install_hint"]
                else:
                    # Canonical explicit-root unit runs as root by default and
                    # carries an ordered, non-empty capability bound.
                    assert "\nUser=" not in unit
                    assert "CapabilityBoundingSet=" in unit
                    assert "CAP_SYS_ADMIN" in unit and "CAP_NET_ADMIN" in unit
                    assert "AmbientCapabilities=" in unit
                    assert "WantedBy=multi-user.target" in unit
                    assert "CapabilityBoundingSet=\n" not in unit
            # Specs that target global config or public sockets are refused.
            bad = spec("rootless", ROOTLESS_RUN + "/carbon-node/docker.sock", ROOTLESS_UID)
            bad["config_path"] = "/etc/docker/daemon.json"
            badfile = pathlib.Path(tmp) / "daemon-bad.json"
            write(badfile, json.dumps(bad))
            ref = run(binary, "render-daemon", "-daemon-spec", str(badfile), expect=1)
            assert "caller-owned" in ref.stderr or "unsafe" in ref.stderr, ref.stderr
            # Shared daemon paths and traversal are refused before rendering.
            for field, value in (
                ("socket_path", "/var/run/docker.sock"),
                ("data_root", "/var/lib/docker/data"),
                ("state_root", "/srv/carbon-node/../docker"),
                ("runtime_root", "/etc/docker"),
            ):
                bad2 = spec("rootless", ROOTLESS_RUN + "/carbon-node/docker.sock", ROOTLESS_UID)
                bad2[field] = value
                f = pathlib.Path(tmp) / ("daemon-refuse-" + field)
                write(f, json.dumps(bad2))
                out = run(binary, "render-daemon", "-daemon-spec", str(f), expect=1)
                assert "refused" in out.stderr.lower() or "unsafe" in out.stderr.lower() or "invalid input" in out.stderr.lower(), out.stderr

        check("standalone installer matches the deployment source", test_standalone_installer)
        check("command launchers preserve cwd, arguments and exit status", test_command_launchers)
        check("wrapper syntax and dry-run guard", test_wrapper_syntax_and_guard)

        # Bundle must be built before the claim test consumes the secret.
        def t_bundle_only():
            bundle.update(t_identity_and_bundle())

        check("first-boot identity and secret-free bundle", t_bundle_only)
        check("challenge-bound claim and replay refusal", t_claim)
        check("artifact verify / upgrade / rollback", t_artifact_upgrade_rollback)
        check("persistent volume import / backup / recover", t_volume)
        check("daemon one-source options, per-user rootless, rootful capabilities", t_daemon_render)

    failed = [r for r in results if not r[1]]
    for name, ok, detail in results:
        print(("PASS  " if ok else "FAIL  ") + name + ("" if ok else " :: " + detail))
    print(f"{len(results) - len(failed)}/{len(results)} offline installer fixtures passed")
    return 1 if failed else 0


if __name__ == "__main__":
    sys.exit(main())
