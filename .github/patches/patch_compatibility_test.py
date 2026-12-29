"""Standalone compatibility gate for the generator's source patches
(Issue #43 review P1/P2).

The generator workflows apply these patches to the checked-out rustdesk source
with `git apply` under `set -euo pipefail`, so a patch whose context has
drifted against an official rustdesk release ABORTS the client build:

- removeSetupServerTip.diff — applied on every build;
- xoffline.diff / cycle_monitor.diff — applied when the user enables the
  matching generator option (cycleMonitor / xOffline reach the workflow as
  env vars via the encrypted build config).

This script downloads the official source tarball for every GATED version and
verifies each patch applies cleanly (`git apply --check`). It ABORTS on
upstream context drift so a drifted patch cannot silently break client builds
— the same contract as allowCustom_test.py, extended from one upstream file
to every gated release.

Scope: GATED_VERSIONS below is the release matrix verified for this change
(the review matrix plus the 1.4.9 default). Older selectable tags
(1.3.x–1.4.8) predate this verification and are NOT gated; when a new
release is added to rdgen/rdgenerator/forms.py RUSTDESK_VERSIONS, add it to
GATED_VERSIONS after verifying the patches apply to it (the script warns
about ungated versions). `master` (nightly) is never gated: it moves with
every upstream merge and a gate pinned to it would be flaky.

Needs network access and git; no Django/Go runtime:
    python3 .github/patches/patch_compatibility_test.py

Offline verification (air-gapped / flaky proxy): point RDGEN_PATCH_SRC_DIR at
a directory containing pre-extracted `src-<version>/` source trees for the
gated versions; downloads are then skipped:
    RDGEN_PATCH_SRC_DIR=/path/to/srcs python3 .github/patches/patch_compatibility_test.py
"""
import ast
import os
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import urllib.request

HERE = os.path.dirname(os.path.abspath(__file__))
REPO_ROOT = os.path.abspath(os.path.join(HERE, "..", ".."))
FORMS_PY = os.path.join(REPO_ROOT, "rdgen", "rdgenerator", "forms.py")

# Patches the workflows apply to the rustdesk source (git apply, -p1 from the
# source root). Keep in sync with the `git apply` steps in
# .github/workflows/generator-*.yml.
PATCHES = [
    "removeSetupServerTip.diff",
    "xoffline.diff",
    "cycle_monitor.diff",
]

# Releases verified for this change (review matrix + default). Keep in sync
# with RUSTDESK_VERSIONS when new releases are added.
GATED_VERSIONS = ["1.4.9", "1.5.0", "1.5.1", "1.5.3", "1.5.4", "1.5.5"]

TARBALL_URL = "https://api.github.com/repos/rustdesk/rustdesk/tarball/{}"
USER_AGENT = "rustdesk-api-patch-compatibility-check"
DOWNLOAD_TIMEOUT = 180
DOWNLOAD_ATTEMPTS = 3


def selectable_versions():
    """Versions selectable in the generator form (single source of truth)."""
    with open(FORMS_PY, encoding="utf-8") as f:
        src = f.read()
    m = re.search(r"^RUSTDESK_VERSIONS = (\[.*?^\])", src, re.S | re.M)
    if not m:
        raise RuntimeError("could not locate RUSTDESK_VERSIONS in forms.py")
    versions = ast.literal_eval(m.group(1))
    return [v for v, _label in versions if v != "master"]


def download(tag, dest):
    url = TARBALL_URL.format(tag)
    last_exc = None
    for attempt in range(1, DOWNLOAD_ATTEMPTS + 1):
        try:
            req = urllib.request.Request(url, headers={"User-Agent": USER_AGENT})
            with urllib.request.urlopen(req, timeout=DOWNLOAD_TIMEOUT) as resp:
                data = resp.read()
            if not data:
                raise RuntimeError("empty response")
            with open(dest, "wb") as f:
                f.write(data)
            return
        except Exception as exc:  # noqa: BLE001 - retry any transport failure
            last_exc = exc
    raise RuntimeError(f"download failed for {tag}: {last_exc}")


def extract(tgz, root):
    """Extract the tarball stripping its single top-level component."""
    with tarfile.open(tgz) as tf:
        for member in tf.getmembers():
            parts = member.name.split("/", 1)
            if len(parts) < 2 or not parts[1]:
                continue  # top-level dir entry itself
            member.name = parts[1]
            tf.extract(member, root)


def resolve_source(version, tmp):
    """Return a source tree for `version`: pre-extracted dir or fresh download."""
    src_dir = os.environ.get("RDGEN_PATCH_SRC_DIR")
    if src_dir:
        local = os.path.join(src_dir, f"src-{version}")
        if os.path.isdir(local):
            return local
        raise RuntimeError(
            f"RDGEN_PATCH_SRC_DIR set but {local} does not exist"
        )
    tgz = os.path.join(tmp, "src.tar.gz")
    download(version, tgz)
    src = os.path.join(tmp, "src")
    os.makedirs(src)
    extract(tgz, src)
    return src


def check_version(version):
    """git apply --check every patch against one official release."""
    failures = []
    with tempfile.TemporaryDirectory(prefix=f"rdgate_{version}_") as tmp:
        src = resolve_source(version, tmp)
        # git apply works outside a repository, but init keeps the gate
        # independent of that detail across git versions. Only needed for
        # downloaded trees (pre-extracted dirs are used in place).
        if not os.environ.get("RDGEN_PATCH_SRC_DIR"):
            subprocess.run(["git", "init", "-q"], cwd=src, check=True)
        for patch in PATCHES:
            proc = subprocess.run(
                ["git", "apply", "--check", os.path.join(HERE, patch)],
                cwd=src,
                capture_output=True,
                text=True,
            )
            if proc.returncode != 0:
                detail = (proc.stderr or proc.stdout).strip().splitlines()
                failures.append(
                    f"{version}: {patch} does NOT apply "
                    f"({detail[0] if detail else 'unknown error'})"
                )
    return failures


def main():
    selectable = selectable_versions()
    ungated = [v for v in selectable if v not in GATED_VERSIONS]
    if ungated:
        print(
            "WARNING: selectable versions not covered by this gate: "
            + ", ".join(ungated)
            + " — verify the patches apply and add them to GATED_VERSIONS",
            file=sys.stderr,
        )
    missing = [v for v in GATED_VERSIONS if v not in selectable]
    if missing:
        print(
            f"WARNING: gated versions no longer selectable: {', '.join(missing)}",
            file=sys.stderr,
        )
    mode = "offline (RDGEN_PATCH_SRC_DIR)" if os.environ.get("RDGEN_PATCH_SRC_DIR") else "download"
    print(f"checking {len(PATCHES)} patches against {len(GATED_VERSIONS)} "
          f"releases [{mode}]: " + ", ".join(GATED_VERSIONS))
    all_failures = []
    for version in GATED_VERSIONS:
        failures = check_version(version)
        if failures:
            all_failures.extend(failures)
            for f in failures:
                print(f"FAIL {f}", file=sys.stderr)
        else:
            print(f"OK   {version}: all patches apply cleanly")
    if all_failures:
        print(
            "\npatch compatibility FAILED — regenerate the failing patch "
            "against the reported release before merging.",
            file=sys.stderr,
        )
        sys.exit(1)
    print("patch compatibility check passed")


if __name__ == "__main__":
    main()
