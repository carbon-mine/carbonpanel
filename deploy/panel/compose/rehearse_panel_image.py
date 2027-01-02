# SPDX-License-Identifier: MPL-2.0
"""Recreate the PR's source image over disposable binds, not a live Compose project."""

from contextlib import closing
import json
import os
from pathlib import Path
import secrets
import sqlite3
import subprocess
import tarfile
import tempfile
import time

from scripts.ci.ci_scope import verified_pr_paths


HERE = Path(__file__).resolve().parent
BINDS = ("data", "backups", "tmp")
SERVER = "/app/data/servers/disposable"


def require(condition, message):
    if not condition:
        raise RuntimeError(message)


def docker(*args):
    return subprocess.check_output(["docker", *args], text=True, timeout=45).strip()


def verify_runner():
    env = os.environ
    hosted = env.get("RUNNER_ENVIRONMENT") == "github-hosted" or env.get("RUNNER_NAME", "").startswith("blacksmith-")
    require(hosted and env.get("GITHUB_ACTIONS") == "true" and env.get("GITHUB_EVENT_NAME") == "pull_request"
            and env.get("RUNNER_OS") == "Linux", "requires a disposable panel-image runner")
    pr = json.loads(Path(env["GITHUB_EVENT_PATH"]).read_text())["pull_request"]
    base, head, merge = pr["base"]["sha"], pr["head"]["sha"], env["GITHUB_SHA"]
    require(pr["base"]["repo"]["full_name"] == pr["head"]["repo"]["full_name"] == env["GITHUB_REPOSITORY"]
            and verified_pr_paths(merge, base, head), "expected the exact same-repository PR merge tree")
    endpoint = "unix:///var/run/docker.sock"
    require(os.getuid() != 0 and env.get("DOCKER_HOST", "") in ("", endpoint)
            and docker("context", "show") == "default"
            and docker("context", "inspect", "default", "--format", "{{.Endpoints.docker.Host}}") == endpoint,
            "requires an unprivileged runner and local Docker")
    print(f"base={base} head={head} tested merge={merge}", flush=True)
    return base


def build_base(work, base):
    source = work / "base"
    source.mkdir()
    archive = work / "base.tar"
    subprocess.run(["git", "archive", "--output", archive, base], check=True, timeout=60)
    with tarfile.open(archive) as files:
        files.extractall(source, filter="data")
    # Only the previous revision may still have the pre-move layout.
    recipes = [source / owner / "Dockerfile.carbon-panel" for owner in ("deploy/panel", "docker")]
    for path in (source / "docker", source / "deploy", source / "deploy/panel", *recipes):
        require(not path.is_symlink(), f"linked base recipe path: {path}")
    recipe, = [path for path in recipes if path.is_file()]
    tag = "carbon-panel:base-" + secrets.token_hex(8)
    subprocess.run(["docker", "buildx", "build", "--load", "--platform", "linux/amd64", "--tag", tag,
                    "--build-arg", f"APP_COMMIT={base}", "--file", recipe, source], check=True, timeout=1200)
    return tag


def image_id(tag):
    image, = json.loads(docker("image", "inspect", tag))
    config = image["Config"]
    require(image["Os"] == "linux" and image["Architecture"] == "amd64" and config["WorkingDir"] == "/app"
            and config["Cmd"] == ["./carbon-panel"] and not config.get("Entrypoint") and not config.get("Volumes")
            and not config.get("Healthcheck") and config.get("User", "") in ("", "0", "root", "0:0")
            and "APP_VERSION=dev" in config["Env"]
            and set(config["ExposedPorts"]) == {"8080/tcp"}, f"unexpected image configuration: {tag}")
    return image["Id"]


def check_container(container, image, user, work):
    host = container["HostConfig"]
    mounts = sorted((m["Source"], m["Destination"], m["Type"], m["RW"]) for m in container["Mounts"])
    expected = sorted((str(work / name), f"/app/{name}", "bind", True) for name in BINDS)
    require(container["Image"] == image and container["Config"]["User"] == user and mounts == expected
            and host["NetworkMode"] == "none" and not host["PortBindings"] and not host["PublishAllPorts"]
            and not host["Privileged"] and not host["CapAdd"] and host["CapDrop"] == ["ALL"]
            and not host["Devices"] and not host["DeviceRequests"] and host["ReadonlyRootfs"]
            and host["SecurityOpt"] in (["no-new-privileges"], ["no-new-privileges=true"], ["no-new-privileges:true"]),
            "unexpected effective isolation, image or mounts")


def boot(work, image, phase, *, interrupt=False):
    user = f"{os.getuid()}:{os.getgid()}"
    mounts = [arg for name in BINDS for arg in ("--mount", f"type=bind,src={work / name},dst=/app/{name}")]
    cid = docker("create", "--pull=never", "--network=none", "--read-only", "--user", user, "--cap-drop=ALL",
                 "--security-opt=no-new-privileges", *mounts, image)
    try:
        check_container(json.loads(docker("inspect", cid))[0], image, user, work)
        docker("start", cid)
        deadline = time.monotonic() + 90
        while True:
            require(docker("inspect", "--format", "{{.State.Running}}", cid) == "true", f"{phase}: panel exited")
            probe = subprocess.run(["docker", "exec", cid, "/app/carbon-panel", "-healthcheck"],
                                   timeout=10, capture_output=True)
            if probe.returncode == 0:
                break
            require(time.monotonic() < deadline, f"{phase}: native health probe timed out")
            time.sleep(1)
        docker("kill" if interrupt else "stop", cid)
        require(docker("wait", cid) == ("137" if interrupt else "0"), f"{phase}: unexpected exit status")
        print(f"{phase}: healthy container={cid} image={image}", flush=True)
    finally:
        docker("rm", "--force", cid)
    # Never follow a link left by either image in a host-side copy-back or SQLite operation.
    for name in BINDS:
        require(not any(p.is_symlink() for p in (work / name).rglob("*")), "link in disposable storage")


def check_database(path, name="before"):
    with closing(sqlite3.connect(path.as_uri() + "?mode=ro", uri=True)) as db:
        require(db.execute("PRAGMA integrity_check").fetchall() == [("ok",)], "SQLite integrity failure")
        rows = db.execute("SELECT id, name, data_path FROM servers").fetchall()
        require(rows == [("disposable", name, SERVER)], "seeded inventory changed")


def rehearse(work, base, candidate):
    require(base != candidate, "expected distinct base and candidate images")
    for name in BINDS:
        (work / name).mkdir()
    data = work / "data"
    live = data / "carbon-panel.db"
    world = data / "servers/disposable/world/level.dat"
    world.parent.mkdir(parents=True)
    markers = {world: secrets.token_bytes(128), work / "backups/world.marker": secrets.token_bytes(128)}
    for path, content in markers.items():
        path.write_bytes(content)
    boot(work, base, "initialize base schema")
    identity = data / "installation-id"
    markers[identity] = identity.read_bytes()
    require(markers[identity].strip(), "missing installation identity")
    with closing(sqlite3.connect(live.as_uri() + "?mode=rw", uri=True)) as db, db:
        db.execute("""INSERT INTO servers
                      (id, name, mod_loader, mc_version, status, data_path, created_at, updated_at)
                      VALUES ('disposable', 'before', 'vanilla', '1.21.1', 'stopped', ?,
                              CURRENT_TIMESTAMP, CURRENT_TIMESTAMP)""", (SERVER,))

    def check_files():
        for path, content in markers.items():
            require(path.read_bytes() == content, f"persistent bytes changed: {path.name}")

    def restart(image, phase, *, interrupt=False):
        # A healthy panel using another database could leave the old backup intact.
        pre_migrate = data / "carbon-panel.db.pre-migrate.bak"
        if pre_migrate.exists():
            pre_migrate.rename(work / f"before-{phase}.bak")
        boot(work, image, phase, interrupt=interrupt)
        check_files()
        require(pre_migrate.is_file(), f"{phase}: missing fresh pre-migration backup")
        check_database(pre_migrate)
        if not interrupt:  # Leave crash recovery to the next panel.
            check_database(live)

    restart(base, "seeded base")
    subprocess.run(["bash", HERE / "snapshot-panel-db.sh", "--data-dir", data], check=True, timeout=30)
    snapshot, = work.glob("carbon-panel-db-*.sqlite")
    check_database(snapshot)

    restart(candidate, "interrupt candidate", interrupt=True)
    restart(candidate, "recover candidate")

    # Make a no-op restore observable. Only the stopped fixture's DB is copied back.
    with closing(sqlite3.connect(live)) as db, db:
        db.execute("UPDATE servers SET name = 'after' WHERE id = 'disposable'")
    check_database(live, "after")
    rollback = ["bash", HERE / "compose-upgrade-rollback.sh", "--apply", "--data-dir", data, "--snapshot"]
    refused = subprocess.run([*rollback, work / "missing"], capture_output=True, timeout=30)
    require(refused.returncode == 1 and b"snapshot not found" in refused.stderr, "missing snapshot not refused")
    check_database(live, "after")
    check_files()
    subprocess.run([*rollback, snapshot], check=True, timeout=30)
    require(live.read_bytes() == snapshot.read_bytes(), "copy-back mismatch")
    restart(base, "rollback base")
    print("PASS seeded SQLite inventory, identity, world and backup survived recreation, recovery and rollback")


def main():
    base = verify_runner()
    with tempfile.TemporaryDirectory(dir=os.environ["RUNNER_TEMP"], prefix="panel-upgrade-") as temp:
        work = Path(temp).resolve()
        candidate = image_id("carbon-panel:smoke")
        previous = image_id(build_base(work, base))
        rehearse(work, previous, candidate)


if __name__ == "__main__":
    main()
