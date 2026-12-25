import hashlib
import json
import logging
import os
import re
import secrets
import shutil
import time
import zipfile
from pathlib import Path

import requests
from django.conf import settings

from .artifact_crypto import ARTIFACT_ARCHIVE_NAME, decrypt_archive

logger = logging.getLogger(__name__)


SUPPORTED_OUTPUTS = {
    ".apk",
    ".appimage",
    ".deb",
    ".dmg",
    ".exe",
    ".flatpak",
    ".msi",
    ".rpm",
    ".zst",
}
SAFE_OUTPUT_NAME = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]*$")
COMPLETION_MARKER = ".complete.json"
TERMINAL_FAILURES = {
    "action_required",
    "cancelled",
    "failure",
    "neutral",
    "skipped",
    "stale",
    "timed_out",
}

# Issue #30 finding 28: capacity limits and retention policy for artifacts.
# A malicious or compromised artifact source must not be able to exhaust the
# disk (download size, extracted size, zip bombs) or keep plaintext build
# outputs forever (local retention).
MAX_ARTIFACT_DOWNLOAD_BYTES = 2 * 1024 * 1024 * 1024  # per artifact zip
MAX_EXTRACTED_BYTES_PER_FILE = 2 * 1024 * 1024 * 1024  # single output
MAX_TOTAL_EXTRACTED_BYTES = 4 * 1024 * 1024 * 1024  # all outputs combined
MAX_COMPRESSION_RATIO = 100  # zip-bomb guard
MIN_FREE_DISK_BYTES = 256 * 1024 * 1024  # refuse downloads below this
DISK_WARN_FREE_BYTES = 512 * 1024 * 1024  # warn below this
ARTIFACT_RETENTION_SECONDS = 30 * 24 * 3600  # local retention window
ARTIFACT_KEEP_LATEST = 5  # never prune the newest build directories


def _headers():
    return {
        "Accept": "application/vnd.github+json",
        "Authorization": f"Bearer {settings.GHBEARER}",
        "X-GitHub-Api-Version": "2026-03-10",
    }


def _api_url(path):
    return (
        f"https://api.github.com/repos/{settings.GHUSER}/"
        f"{settings.REPONAME}{path}"
    )


def _valid_output_name(value):
    name = str(value or "")
    return bool(
        name
        and Path(name).name == name
        and SAFE_OUTPUT_NAME.fullmatch(name)
        and Path(name).suffix.lower() in SUPPORTED_OUTPUTS
    )


def _required_output_names(github_run):
    filename = str(github_run.filename or "").strip()
    if not _valid_output_name(f"{filename}.exe"):
        raise ValueError("Build record contains an invalid output filename")
    required = {
        "windows": {f"{filename}.exe", f"{filename}.msi"},
        "windows-x86": {f"{filename}.exe"},
        "android": {
            f"{filename}-aarch64.apk",
            f"{filename}-armv7.apk",
            f"{filename}-x86_64.apk",
        },
        "linux": {
            f"{filename}-aarch64.deb",
            f"{filename}-x86_64.deb",
        },
        "macos": {
            f"{filename}-aarch64.dmg",
            f"{filename}-x86_64.dmg",
        },
    }.get(github_run.platform)
    if required is None:
        raise ValueError("Build record contains an unsupported platform")
    return required


def _valid_output_for_run(value, github_run):
    name = str(value or "")
    if not _valid_output_name(name):
        return False
    filename = re.escape(str(github_run.filename or "").strip())
    patterns = {
        "windows": rf"{filename}\.(?:exe|msi)",
        "windows-x86": rf"{filename}\.exe",
        "android": rf"{filename}-(?:aarch64|armv7|x86_64)\.apk",
        "linux": (
            rf"{filename}-(?:suse-)?(?:aarch64|x86_64)\."
            rf"(?:AppImage|deb|flatpak|rpm|pkg\.tar\.zst)"
        ),
        "macos": rf"{filename}-(?:aarch64|x86_64)\.dmg",
    }
    pattern = patterns.get(github_run.platform)
    return bool(pattern and re.fullmatch(pattern, name))


def _has_downloaded_outputs(github_run):
    directory = Path(settings.ARTIFACT_ROOT) / str(github_run.uuid)
    marker = directory / COMPLETION_MARKER
    if not marker.is_file() or marker.is_symlink():
        return False
    try:
        payload = json.loads(marker.read_text(encoding="utf-8"))
    except (OSError, ValueError, TypeError):
        return False
    names = payload.get("files")
    if not isinstance(names, list) or not names:
        return False
    saved = set(names)
    if len(saved) != len(names) or not _required_output_names(github_run) <= saved:
        return False
    return all(
        (directory / name).is_file()
        and not (directory / name).is_symlink()
        and (directory / name).stat().st_size > 0
        and _valid_output_for_run(name, github_run)
        for name in names
    )


def _request_json(path):
    response = requests.get(
        _api_url(path),
        headers=_headers(),
        timeout=30,
    )
    response.raise_for_status()
    payload = response.json()
    if not isinstance(payload, dict):
        raise ValueError("GitHub returned an invalid JSON response")
    return payload


def _delete_artifact(artifact_id):
    if not isinstance(artifact_id, int) or artifact_id <= 0:
        raise ValueError("GitHub returned an invalid artifact ID")
    response = requests.delete(
        _api_url(f"/actions/artifacts/{artifact_id}"),
        headers=_headers(),
        timeout=30,
    )
    if response.status_code not in {204, 404}:
        response.raise_for_status()


def _delete_run_artifacts(artifacts):
    for artifact in artifacts:
        if not isinstance(artifact, dict):
            raise ValueError("GitHub returned an invalid artifact record")
        artifact_id = artifact.get("id")
        if artifact_id:
            _delete_artifact(artifact_id)


def _check_disk_space(root):
    """Issue #30 finding 28: refuse downloads that would exhaust the disk and
    warn when free space is running low."""
    usage = shutil.disk_usage(root)
    if usage.free < MIN_FREE_DISK_BYTES:
        raise ValueError(
            f"insufficient disk space for artifacts: {usage.free} bytes free, "
            f"minimum {MIN_FREE_DISK_BYTES} bytes required"
        )
    if usage.free < DISK_WARN_FREE_BYTES:
        logger.warning(
            "artifact disk space low: %d bytes free (warning threshold %d)",
            usage.free,
            DISK_WARN_FREE_BYTES,
        )


def _check_extraction_limits(members, remaining_total=None):
    """Issue #30 finding 28: declared-size and compression-ratio bounds that
    reject oversized outputs and zip bombs before any bytes are written.

    Issue #30 re-review b3b7138e P2-1 follow-up: remaining_total lets the
    caller share the total budget across a run's archives — the declared bound
    then reflects what earlier archives left, not a fresh full budget."""
    budget = MAX_TOTAL_EXTRACTED_BYTES if remaining_total is None else remaining_total
    total = 0
    for member in members:
        name = Path(member.filename).name
        if member.file_size > MAX_EXTRACTED_BYTES_PER_FILE:
            raise ValueError(
                f"GitHub artifact output {name} exceeds the per-file capacity limit"
            )
        total += member.file_size
        if total > budget:
            raise ValueError(
                "GitHub artifact extraction exceeds the total capacity limit"
            )
        if (
            member.compress_size > 0
            and member.file_size / member.compress_size > MAX_COMPRESSION_RATIO
        ):
            raise ValueError(
                f"GitHub artifact output {name} has an implausible compression ratio"
            )


def _directory_size(path):
    """Total bytes of the files under path. Issue #30 re-review b3b7138e
    P2-1 follow-up: the download loop tracks how much decrypted output earlier
    archives already wrote into the shared staging directory, so later
    archives only get the remaining budget."""
    total = 0
    for entry in Path(path).rglob("*"):
        if entry.is_file():
            total += entry.stat().st_size
    return total


def _sanity_check_archive(archive_path):
    """Issue #30 re-review 3d77c1f8 #28: minimal alternative verification when
    GitHub provides no digest — the archive must exist and be non-empty. This
    is NOT a cryptographic guarantee; official releases should set
    ARTIFACT_REQUIRE_DIGEST so a missing digest is rejected instead."""
    path = Path(archive_path)
    if not path.is_file():
        raise ValueError(f"artifact archive is missing: {path}")
    if path.stat().st_size == 0:
        raise ValueError(f"artifact archive is empty: {path}")


def _verify_archive_digest(archive_path, artifact):
    """Issue #30 finding 28: verify the downloaded archive against the
    artifact's SHA-256 digest when GitHub provides one. A malformed or
    mismatching digest fails the build. Issue #30 re-review 3d77c1f8 #28: a
    MISSING digest is no longer silently skipped — strict mode
    (ARTIFACT_REQUIRE_DIGEST, used for official releases) rejects it; otherwise
    the gap is logged and a basic sanity check stands in for the digest."""
    digest = artifact.get("digest") if isinstance(artifact, dict) else None
    if not digest:
        if getattr(settings, "ARTIFACT_REQUIRE_DIGEST", False):
            raise ValueError(
                "GitHub returned no artifact digest and ARTIFACT_REQUIRE_DIGEST "
                "is set; refusing to accept an unverified release artifact"
            )
        logger.warning(
            "GitHub returned no artifact digest for %s; skipping SHA-256 "
            "verification (set ARTIFACT_REQUIRE_DIGEST=true to reject such "
            "artifacts in official releases)", archive_path,
        )
        _sanity_check_archive(archive_path)
        return
    digest = str(digest).strip()
    if digest.lower().startswith("sha256:"):
        digest = digest.split(":", 1)[1]
    digest = digest.strip().lower()
    if not re.fullmatch(r"[0-9a-f]{64}", digest):
        raise ValueError("GitHub returned an invalid artifact digest")
    sha256 = hashlib.sha256()
    with archive_path.open("rb") as source:
        while chunk := source.read(1024 * 1024):
            sha256.update(chunk)
    if not secrets.compare_digest(sha256.hexdigest(), digest):
        raise ValueError("GitHub artifact failed SHA-256 integrity verification")


def prune_old_artifacts(root=None, max_age_seconds=ARTIFACT_RETENTION_SECONDS,
                        keep_latest=ARTIFACT_KEEP_LATEST):
    """Issue #30 finding 28: local retention policy. Build directories older
    than max_age_seconds are deleted, always keeping the newest keep_latest
    directories. Dotted staging names (in-progress downloads) and symlinks
    are never touched. Returns the list of deleted directory names."""
    artifact_root = Path(root or settings.ARTIFACT_ROOT)
    if not artifact_root.is_dir():
        return []
    now = time.time()
    candidates = []
    for entry in artifact_root.iterdir():
        if not entry.is_dir() or entry.is_symlink() or entry.name.startswith("."):
            continue
        try:
            candidates.append((entry.stat().st_mtime, entry))
        except OSError:
            continue
    candidates.sort(key=lambda item: item[0], reverse=True)
    deleted = []
    for index, (mtime, entry) in enumerate(candidates):
        if index < keep_latest:
            continue
        if now - mtime <= max_age_seconds:
            continue
        shutil.rmtree(entry, ignore_errors=True)
        deleted.append(entry.name)
    if deleted:
        logger.info("pruned %d old artifact directories", len(deleted))
    return deleted


def _download_artifacts(artifacts, github_run):
    artifact_root = Path(settings.ARTIFACT_ROOT)
    artifact_root.mkdir(parents=True, exist_ok=True)
    # Issue #30 finding 28: refuse the download when the disk is already too
    # full (and warn when it is running low).
    _check_disk_space(artifact_root)
    destination = artifact_root / str(github_run.uuid)
    token = secrets.token_hex(8)
    staging = artifact_root / f".{github_run.uuid}.{token}.download"
    archive_path = artifact_root / f".{github_run.uuid}.{token}.zip"
    encrypted_path = artifact_root / f".{github_run.uuid}.{token}.aes.zip"
    marker_temp = destination / f"{COMPLETION_MARKER}.{token}.tmp"
    staging.mkdir()
    saved = set()
    try:
        for artifact in artifacts:
            archive_url = artifact.get("archive_download_url")
            if not isinstance(archive_url, str) or not archive_url:
                raise ValueError("GitHub artifact has no download URL")
            response = requests.get(
                archive_url,
                headers=_headers(),
                stream=True,
                timeout=(30, 900),
            )
            response.raise_for_status()
            # Issue #30 finding 28: reject oversized downloads before any
            # bytes are written (Content-Length is advisory; the streamed
            # counter below is authoritative).
            headers = getattr(response, "headers", None)
            declared = headers.get("Content-Length") if headers is not None else None
            if (
                isinstance(declared, str)
                and declared.isdigit()
                and int(declared) > MAX_ARTIFACT_DOWNLOAD_BYTES
            ):
                raise ValueError(
                    "GitHub artifact download exceeds the capacity limit"
                )
            downloaded = 0
            try:
                with archive_path.open("wb") as target:
                    for chunk in response.iter_content(chunk_size=1024 * 1024):
                        if chunk:
                            downloaded += len(chunk)
                            if downloaded > MAX_ARTIFACT_DOWNLOAD_BYTES:
                                raise ValueError(
                                    "GitHub artifact download exceeds the capacity limit"
                                )
                            target.write(chunk)

                # Issue #30 finding 28: integrity check against GitHub's
                # digest before extracting or decrypting anything.
                _verify_archive_digest(archive_path, artifact)

                try:
                    with zipfile.ZipFile(archive_path) as outer_archive:
                        encrypted_members = [
                            member
                            for member in outer_archive.infolist()
                            if not member.is_dir()
                            and member.filename == ARTIFACT_ARCHIVE_NAME
                        ]
                        if len(encrypted_members) != 1:
                            raise ValueError(
                                "GitHub artifact must contain exactly one encrypted build archive"
                            )
                        # Issue #30 re-review b3b7138e P2-1 follow-up: share
                        # the total extraction budget across the run's archives
                        # — each archive gets only what earlier ones left, so
                        # the combined decrypted output stays within
                        # MAX_TOTAL_EXTRACTED_BYTES (previously each archive
                        # got a fresh full budget).
                        remaining_budget = (
                            MAX_TOTAL_EXTRACTED_BYTES - _directory_size(staging)
                        )
                        if remaining_budget <= 0:
                            raise ValueError(
                                "GitHub artifact extraction exceeds the total capacity limit"
                            )
                        # Issue #30 finding 28: bound the encrypted-archive
                        # extraction before writing — declared size and
                        # zip-bomb ratio (encrypted payloads are incompressible,
                        # so the ratio bound stays meaningful).
                        _check_extraction_limits(
                            encrypted_members, remaining_total=remaining_budget
                        )
                        # Issue #30 finding 28: streamed write with a counter —
                        # defense against forged zip headers.
                        written = 0
                        with (
                            outer_archive.open(encrypted_members[0], "r") as source,
                            encrypted_path.open("wb") as target,
                        ):
                            while chunk := source.read(1024 * 1024):
                                written += len(chunk)
                                if written > MAX_EXTRACTED_BYTES_PER_FILE:
                                    raise ValueError(
                                        "GitHub artifact extraction exceeds the capacity limit"
                                    )
                                target.write(chunk)
                except (zipfile.BadZipFile, EOFError) as exc:
                    raise ValueError(
                        "GitHub artifact is not a valid ZIP archive"
                    ) from exc

                try:
                    names = decrypt_archive(
                        encrypted_path,
                        staging,
                        github_run.uuid,
                        settings.ZIP_PASSWORD,
                        validate_name=lambda name: _valid_output_for_run(name, github_run),
                        max_total_bytes=remaining_budget,
                    )
                except (OSError, ValueError) as exc:
                    raise ValueError(
                        f"GitHub artifact decryption failed: {exc}"
                    ) from exc

                duplicates = saved.intersection(names)
                if duplicates:
                    raise ValueError(
                        "GitHub artifact contains duplicate output "
                        + ", ".join(sorted(duplicates))
                    )
                saved.update(names)
            finally:
                archive_path.unlink(missing_ok=True)
                encrypted_path.unlink(missing_ok=True)

        required = _required_output_names(github_run)
        missing = required - saved
        if missing:
            raise ValueError(
                "GitHub artifact is incomplete; missing " + ", ".join(sorted(missing))
            )
        empty = {name for name in saved if (staging / name).stat().st_size == 0}
        if empty:
            raise ValueError(
                "GitHub artifact contains empty output files: "
                + ", ".join(sorted(empty))
            )

        destination.mkdir(parents=True, exist_ok=True)
        for name in saved:
            os.replace(staging / name, destination / name)
        marker_temp.write_text(
            json.dumps({"files": sorted(saved)}, separators=(",", ":")),
            encoding="utf-8",
        )
        os.replace(marker_temp, destination / COMPLETION_MARKER)
        return sorted(saved)
    finally:
        archive_path.unlink(missing_ok=True)
        encrypted_path.unlink(missing_ok=True)
        marker_temp.unlink(missing_ok=True)
        shutil.rmtree(staging, ignore_errors=True)

def sync_github_run(github_run):
    if not github_run.github_run_id:
        return False
    outputs_downloaded = _has_downloaded_outputs(github_run)

    if not outputs_downloaded:
        run = _request_json(f"/actions/runs/{github_run.github_run_id}")
        if run.get("status") != "completed":
            status = run.get("status") or "in_progress"
            if github_run.status != status:
                github_run.status = status
                github_run.save(update_fields=["status"])
            return False

        conclusion = run.get("conclusion") or "failure"
        if conclusion != "success":
            github_run.status = conclusion
            github_run.save(update_fields=["status"])
            return False

    payload = _request_json(
        f"/actions/runs/{github_run.github_run_id}/artifacts?per_page=100"
    )
    expected_name = f"rdgen-{github_run.uuid}"
    artifacts = payload.get("artifacts", [])
    if not isinstance(artifacts, list):
        raise ValueError("GitHub returned an invalid artifact list")
    if any(not isinstance(item, dict) for item in artifacts):
        raise ValueError("GitHub returned an invalid artifact record")
    output_artifacts = [
        item
        for item in artifacts
        if not item.get("expired")
        and (
            item.get("name") == expected_name
            or str(item.get("name") or "").startswith(f"{expected_name}-")
        )
    ]
    if outputs_downloaded:
        if output_artifacts:
            github_run.status = "deleting_artifact"
            github_run.save(update_fields=["status"])
        _delete_run_artifacts(artifacts)
        github_run.status = "success"
        github_run.save(update_fields=["status"])
        return True

    if not output_artifacts:
        if github_run.status != "artifact_pending":
            github_run.status = "artifact_pending"
            github_run.save(update_fields=["status"])
        return False

    github_run.status = "downloading_artifacts"
    github_run.save(update_fields=["status"])
    _download_artifacts(output_artifacts, github_run)
    github_run.status = "deleting_artifact"
    github_run.save(update_fields=["status"])
    _delete_run_artifacts(artifacts)
    github_run.status = "success"
    github_run.save(update_fields=["status"])
    return True
