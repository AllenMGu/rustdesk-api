import io
from functools import wraps
from pathlib import Path
import binascii
import logging
import mimetypes
from django.http import FileResponse, HttpResponse, HttpResponseNotAllowed, JsonResponse
from django.shortcuts import get_object_or_404, render
from django.core.files.base import ContentFile
import os
import secrets
import re
import requests
import base64
import json
import shutil
import uuid
import pyzipper
from django.conf import settings as _settings
from django.db import IntegrityError, transaction
from django.db.models import Q
from django.utils import timezone
from .custom_config import build_custom_config
from .forms import GenerateForm
from .models import GithubRun
from PIL import Image


logger = logging.getLogger(__name__)

PASSTHROUGH_FIELDS = (
    "ui_mode",
    "updateLink",
    "unlockPin",
    "delayFix",
    "cycleMonitor",
    "xOffline",
    "removeNewVersionNotif",
    "hide_chat_voice",
    "hide_sensitive_ui",
    "hideMenuBar",
    "hideQuit",
    "addcopy",
    "applyprivacy",
    "passpolicy",
    "no_uninstall",
    "disable_install",
)

ARTIFACT_EXTENSIONS = {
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
SAFE_ARTIFACT_NAME = re.compile(r"^[A-Za-z0-9][A-Za-z0-9._+-]*$")


def _normalize_build_id(value):
    try:
        return str(uuid.UUID(str(value)))
    except (TypeError, ValueError, AttributeError):
        return None


def _safe_artifact_name(value):
    name = str(value or "")
    if (
        not name
        or Path(name).name != name
        or not SAFE_ARTIFACT_NAME.fullmatch(name)
        or Path(name).suffix.lower() not in ARTIFACT_EXTENSIONS
    ):
        return None
    return name


def _artifact_directory(build_id):
    normalized = _normalize_build_id(build_id)
    if not normalized:
        return None
    return Path(_settings.ARTIFACT_ROOT) / normalized


def _artifact_entries(build_id):
    directory = _artifact_directory(build_id)
    if directory is None or not directory.is_dir():
        return []
    entries = []
    for path in directory.iterdir():
        name = _safe_artifact_name(path.name)
        if not name or not path.is_file() or path.is_symlink():
            continue
        stat = path.stat()
        entries.append(
            {
                "name": name,
                "size": stat.st_size,
                "modified": stat.st_mtime,
            }
        )
    return sorted(entries, key=lambda entry: entry["name"].lower())


def _wants_json(request):
    return (
        request.GET.get("format") == "json"
        or "application/json" in request.headers.get("Accept", "")
    )


def _artifact_payload(build_id):
    return [
        {
            **entry,
            "download_url": (
                f"/api/admin/rdgen/download?uuid={build_id}"
                f"&filename={entry['name']}"
            ),
        }
        for entry in _artifact_entries(build_id)
    ]


def _authorized_upload(request):
    expected = _settings.UPLOAD_TOKEN
    scheme, separator, supplied = request.headers.get("Authorization", "").partition(" ")
    return bool(
        expected
        and separator
        and scheme.lower() == "bearer"
        and secrets.compare_digest(expected, supplied)
    )


def _authorized_internal(request):
    expected = _settings.RDGEN_INTERNAL_TOKEN
    supplied = request.headers.get("X-RDGEN-Token", "")
    return bool(
        expected
        and supplied
        and secrets.compare_digest(expected, supplied)
    )


def _require_internal(view):
    """Issue #30 finding 29: internal endpoints fail closed by default.

    A valid X-RDGEN-Token is always required. When RDGEN_INTERNAL_TOKEN is
    not configured, every request is rejected (503) instead of being allowed
    through — an unconfigured deployment must never expose artifact
    download/listing/status endpoints. Set RDGEN_INTERNAL_TOKEN on both the
    Go API proxy and RDGen (see docker-compose.yml and
    docs/full-s6-generator.md)."""

    @wraps(view)
    def wrapped(request, *args, **kwargs):
        if not _settings.RDGEN_INTERNAL_TOKEN:
            return JsonResponse(
                {"error": "Internal authentication is not configured"},
                status=503,
            )
        if not _authorized_internal(request):
            return JsonResponse({"error": "Invalid internal token"}, status=403)
        return view(request, *args, **kwargs)

    return wrapped


def _public_generator_url(request):
    configured_url = _settings.GENURL.strip().rstrip("/")
    if configured_url:
        if "://" not in configured_url:
            configured_url = f"{_settings.PROTOCOL}://{configured_url}"
        return configured_url
    return f"{_settings.PROTOCOL}://{request.get_host()}"


def _generator_form(request):
    is_json = request.content_type == "application/json"
    if not is_json:
        return GenerateForm(request.POST, request.FILES), False

    try:
        payload = json.loads(request.body or b"{}")
    except json.JSONDecodeError:
        return None, True
    if not isinstance(payload, dict):
        return None, True

    # Saved browser configurations use these names for base64 image data.
    for file_field, base64_field in (
        ("iconfile", "iconbase64"),
        ("logofile", "logobase64"),
        ("privacy_wallpaper", "privacybase64"),
    ):
        value = payload.get(file_field)
        if isinstance(value, str) and value.startswith("data:image/"):
            payload[base64_field] = value
    if payload.get("view_style") is False:
        payload["view_style"] = ""
    if isinstance(payload.get("privacy_wallpaper"), dict):
        payload["privacy_wallpaper"] = ""
    return GenerateForm(payload), True


def _workflow_file(platform):
    """Issue #30 re-review d2d12332 P1-3: the platform → generator workflow
    filename mapping, shared by dispatch (_workflow_url) and the dispatch_lost
    recovery command (run-ownership verification), so the two cannot drift."""
    return {
        "windows": "generator-windows.yml",
        "windows-x86": "generator-windows-x86.yml",
        "linux": "generator-linux.yml",
        "android": "generator-android.yml",
        "macos": "generator-macos.yml",
    }.get(platform, "generator-windows.yml")


def _workflow_url(platform, selfhosted):
    workflow = _workflow_file(platform)
    return (
        f"https://api.github.com/repos/{_settings.GHUSER}/{_settings.REPONAME}"
        f"/actions/workflows/{workflow}/dispatches"
    )


def _upload_input_blob(zip_path):
    encoded = base64.b64encode(Path(zip_path).read_bytes()).decode("ascii")
    response = requests.post(
        (
            f"https://api.github.com/repos/{_settings.GHUSER}/"
            f"{_settings.REPONAME}/git/blobs"
        ),
        json={"content": encoded, "encoding": "base64"},
        headers={
            "Accept": "application/vnd.github+json",
            "Authorization": f"Bearer {_settings.GHBEARER}",
            "X-GitHub-Api-Version": "2026-03-10",
        },
        timeout=60,
    )
    response.raise_for_status()
    blob_sha = response.json().get("sha")
    if not blob_sha or not re.fullmatch(r"[0-9a-f]{40,64}", blob_sha):
        raise ValueError("GitHub did not return a valid input blob SHA")
    return blob_sha


def _source_ref(version):
    if _settings.RUSTDESK_REF:
        return _settings.RUSTDESK_REF
    if _settings.RUSTDESK_REPOSITORY != "rustdesk/rustdesk":
        return "master"
    return "master" if version == "master" else f"refs/tags/{version}"


def _resolve_source_sha(repository, ref):
    """Issue #30 re-review 3d77c1f8 #33: resolve a source ref (branch or tag)
    to the concrete commit SHA so a release records the exact source used, not
    just a mutable branch/tag name. Issue #30 re-review d2d12332 P1-1: reuse the
    existing GITHUB_DISPATCH_TIMEOUT (connect, read) tuple — the two env-var
    names are NOT standalone settings — and handle request failures, malformed
    responses, and invalid SHAs. Returns "" when the ref cannot be resolved; the
    caller decides whether to abort the dispatch."""
    url = f"https://api.github.com/repos/{repository}/commits/{ref}"
    try:
        response = requests.get(
            url,
            headers={
                "Accept": "application/vnd.github+json",
                "Authorization": f"Bearer {_settings.GHBEARER}",
            },
            timeout=_settings.GITHUB_DISPATCH_TIMEOUT,
        )
        response.raise_for_status()
        payload = response.json()
    except (requests.RequestException, ValueError) as exc:
        logger.warning(
            "RDGEN: could not resolve source SHA for %s@%s: %s", repository, ref, exc
        )
        return ""
    if not isinstance(payload, dict):
        logger.warning(
            "RDGEN: GitHub returned a non-object response resolving %s@%s",
            repository, ref,
        )
        return ""
    sha = str(payload.get("sha") or "").strip().lower()
    if not re.fullmatch(r"[0-9a-f]{40,64}", sha):
        logger.warning(
            "RDGEN: GitHub returned an invalid commit SHA for %s@%s", repository, ref
        )
        return ""
    return sha


def _server_public_key():
    key_file = _settings.RUSTDESK_PUBLIC_KEY_FILE.strip()
    if not key_file:
        return ""
    try:
        key = Path(key_file).read_text(encoding="utf-8").strip()
        decoded_key = base64.b64decode(key, validate=True)
    except (OSError, ValueError, binascii.Error):
        return ""
    return key if len(decoded_key) == 32 else ""


def _apply_default_permanent_password(cleaned_data):
    if (
        not cleaned_data.get("permanentPassword")
        and _settings.DEFAULT_PERMANENT_PASSWORD
    ):
        cleaned_data["permanentPassword"] = _settings.DEFAULT_PERMANENT_PASSWORD
    return cleaned_data


def _mark_dispatch_failed(gh_run, message):
    """Persist a terminal state for a dispatch attempt (Issue #30 finding 27).

    Failed dispatches must leave a trace: the task row already exists before
    the workflow is triggered, so the failure is recorded on it instead of
    vanishing with the HTTP response.

    Issue #30 re-review 74288a16 P2-2: conditional update - only write while the
    task is still dispatching with NO run ID, so a late write-back cannot clobber
    a task that was already recovered/claimed (re-linked to a run). On a miss,
    re-read so the in-memory object reflects the authoritative claimed result.
    """
    updated = GithubRun.objects.filter(
        pk=gh_run.pk, status="dispatching", github_run_id__isnull=True
    ).update(
        status="dispatch_failed",
        last_error=str(message)[:2000],
        updated_at=timezone.now(),
    )
    if not updated:
        gh_run.refresh_from_db()


def _mark_dispatch_lost(gh_run, message):
    """Issue #30 re-review bc961bc6 P2-4: a dispatch whose outcome is UNKNOWN
    (e.g. a connection error / timeout - GitHub may or may not have received the
    request) is recorded as dispatch_lost, which recover_dispatch_lost can
    reconcile against the real workflow run. This is distinct from an explicit
    GitHub rejection, which stays the terminal dispatch_failed.

    Issue #30 re-review 74288a16 P2-2: conditional update - only write while the
    task is still dispatching with NO run ID, so a late write-back cannot clobber
    a task that was already recovered/claimed (re-linked to a run); such a task
    would otherwise be stranded as dispatch_lost-with-run-id (excluded from
    polling and rejected by recovery). On a miss, re-read to keep the claimed
    result.
    """
    GithubRun.objects.filter(
        pk=gh_run.pk, status="dispatching", github_run_id__isnull=True
    ).update(
        status="dispatch_lost",
        last_error=str(message)[:2000],
        updated_at=timezone.now(),
    )
    # Issue #30 re-review 04dcf086 P2-3: ALWAYS re-read so callers build their
    # response from the FINALLY persisted record. On a hit the in-memory status
    # would otherwise stay "dispatching" while the DB says dispatch_lost (the
    # review's 503 repro); on a miss the task was already claimed/recovered and
    # that claim result must be kept, not overwritten.
    gh_run.refresh_from_db()


def _dispatch_result_response(gh_run, myuuid, full_url):
    """Issue #30 re-review 31179b34 P3-3: build the dispatch result response from
    the FINALLY persisted record. Every late-response branch must report the task's
    persisted state, so an already-bound task always reports its bound run (202 +
    run id + log link) instead of a contradictory error (e.g. a 502/409 carrying an
    in_progress status and no run id).
    """
    persisted_run_id = gh_run.github_run_id
    log_url = ""
    if persisted_run_id:
        log_url = (
            f"https://github.com/{_settings.GHUSER}/{_settings.REPONAME}"
            f"/actions/runs/{persisted_run_id}"
        )
    return JsonResponse(
        {
            "uuid": myuuid,
            "status": gh_run.status,
            "workflow_run_id": persisted_run_id,
            "log_url": log_url,
            "artifacts_url": f"{full_url}/artifacts?build={myuuid}",
        },
        status=202,
    )


def _mark_prepare_failed(gh_run, message):
    """Persist a terminal state for a preparation failure (Issue #30 re-review
    P1-1). The task row is created before the uuid-scoped image/zip/upload
    work, so a preparation failure is recorded on it instead of vanishing with
    the HTTP response."""
    gh_run.status = "prepare_failed"
    gh_run.last_error = str(message)[:2000]
    gh_run.save(update_fields=["status", "last_error", "updated_at"])


def generator_view(request):
    if request.method == 'POST':
        form, is_json = _generator_form(request)
        if form is None:
            return JsonResponse({"error": "Request body must be a JSON object"}, status=400)

        if form.is_valid():
            cleaned_data = _apply_default_permanent_password(form.cleaned_data)
            user_secret = cleaned_data['sh_secret_field']
            selfhosted = bool(user_secret) and secrets.compare_digest(
                _settings.SH_SECRET, user_secret
            )
            platform = cleaned_data['platform']
            version = cleaned_data['version']
            server = cleaned_data['serverIP']
            key = cleaned_data['RS_PUB_KEY'] or cleaned_data['key']
            apiServer = cleaned_data['apiServer']
            urlLink = cleaned_data['urlLink']
            downloadLink = cleaned_data['downloadLink']
            updateLink = cleaned_data['updateLink']
            if not server:
                server = 'rs-ny.rustdesk.com' #default rustdesk server
            if not key and cleaned_data['serverIP']:
                key = _server_public_key()
            if not key:
                if cleaned_data['serverIP']:
                    form.add_error(
                        'RS_PUB_KEY',
                        'A RustDesk server public key is required for a custom server.',
                    )
                else:
                    key = 'OeVuKk5nlHiXp+APNn0Y3pC1Iwpwn44JGqrQCsWqmBw='
            if not apiServer:
                apiServer = server+":21114"
            if not urlLink:
                urlLink = "https://rustdesk.com"
            if not downloadLink:
                downloadLink = "https://rustdesk.com/download"
            appname = cleaned_data['appname']
            if not appname:
                appname = "rustdesk"
            filename = cleaned_data['exename']
            compname = cleaned_data['compname']
            if not compname:
                compname = "Purslane Ltd"
            androidappid = cleaned_data['androidappid']
            if not androidappid:
                androidappid = "com.carriez.flutter_hbb"
            compname = compname.replace("&","\\&")

            if all(char.isascii() for char in filename):
                filename = re.sub(r'[^\w\s-]', '_', filename).strip()
                filename = filename.replace(" ","_")
            else:
                filename = "rustdesk"
            if not all(char.isascii() for char in appname):
                appname = "rustdesk"
            if not form.is_valid():
                if is_json:
                    return JsonResponse({"errors": form.errors.get_json_data()}, status=400)
                return render(request, 'generator.html', {'form': form}, status=400)

            # Issue #30 finding 27: idempotent build requests. A client that
            # re-posts the same build_uuid receives the existing task state
            # instead of dispatching a duplicate workflow.
            requested_uuid = (cleaned_data.get('build_uuid') or '').strip().lower()
            if requested_uuid:
                existing_run = GithubRun.objects.filter(uuid=requested_uuid).first()
                if existing_run:
                    if is_json or _wants_json(request):
                        return JsonResponse(_build_state_json(existing_run), status=202)
                    return _render_build_state(request, existing_run, filename, platform)
            myuuid = requested_uuid or str(uuid.uuid4())
            # Issue #30 finding 27: persist the task BEFORE any file work or
            # dispatch. Issue #30 re-review P1-1: create the row atomically
            # here — ahead of the image writes, packaging, and blob upload that
            # all use uuid-scoped shared paths (png/<uuid>/,
            # temp_zips/secrets_<uuid>.zip). Only the request that wins the
            # insert may continue; a concurrent loser (unique violation) returns
            # the winner's task state without touching any shared file,
            # uploading, or dispatching again. The existence guard above stays
            # as a fast path for known duplicates.
            # Issue #30 re-review 1e6504d0 P2-4: the insert runs inside its own
            # atomic block (savepoint). A unique violation rolls back to the
            # savepoint and leaves the surrounding transaction usable, so the
            # re-query below cannot raise TransactionManagementError when this
            # view runs inside an outer transaction (Django TestCase, or any
            # future atomic request path).
            try:
                with transaction.atomic():
                    new_github_run = GithubRun.objects.create(
                        uuid=myuuid,
                        status="dispatching",
                        platform=platform,
                        filename=filename,
                    )
            except IntegrityError:
                existing_run = GithubRun.objects.filter(uuid=myuuid).first()
                if existing_run is None:
                    raise
                if is_json or _wants_json(request):
                    return JsonResponse(_build_state_json(existing_run), status=202)
                return _render_build_state(request, existing_run, filename, platform)
            full_url = _public_generator_url(request)
            try:
                iconfile = cleaned_data.get('iconfile')
                if not iconfile:
                    iconfile = cleaned_data.get('iconbase64')
                iconlink_url, iconlink_uuid, iconlink_file = save_png(iconfile,myuuid,full_url,"icon.png")
            except:
                print("failed to get icon, using default")
                iconlink_url = "false"
                iconlink_uuid = "false"
                iconlink_file = "false"
            try:
                logofile = cleaned_data.get('logofile')
                if not logofile:
                    logofile = cleaned_data.get('logobase64')
                logolink_url, logolink_uuid, logolink_file = save_png(logofile,myuuid,full_url,"logo.png")
            except:
                print("failed to get logo")
                logolink_url = "false"
                logolink_uuid = "false"
                logolink_file = "false"
            try:
                privacyfile = cleaned_data.get('privacyfile')
                if not privacyfile:
                    privacyfile = cleaned_data.get('privacybase64')
                privacylink_url, privacylink_uuid, privacylink_file = save_png(privacyfile,myuuid,full_url,"privacy.png")
            except:
                print("failed to get logo")
                privacylink_url = "false"
                privacylink_uuid = "false"
                privacylink_file = "false"

            try:
                decodedCustom = build_custom_config(cleaned_data)
            except ValueError as exc:
                _mark_prepare_failed(new_github_run, f"invalid build configuration: {exc}")
                if is_json:
                    return JsonResponse({"error": str(exc)}, status=400)
                form.add_error(None, str(exc))
                return render(request, 'generator.html', {'form': form}, status=400)

            decodedCustomJson = json.dumps(decodedCustom, ensure_ascii=True)
            string_bytes = decodedCustomJson.encode("ascii")
            base64_bytes = base64.b64encode(string_bytes)
            encodedCustom = base64_bytes.decode("ascii")

            url = _workflow_url(platform, selfhosted)
            # Issue #30 re-review 3d77c1f8 #33 + d2d12332 P1-2: resolve the
            # source ref to a concrete commit SHA and pin the build to it. The
            # workflow checks out `source_ref`, so the resolved SHA is passed
            # there (not as a separate, undeclared input). A build that cannot
            # be resolved to a SHA is NOT dispatched — it would build a mutable,
            # unpinned source — and the task lands in a terminal failed state.
            source_ref = _source_ref(version)
            source_sha = _resolve_source_sha(
                _settings.RUSTDESK_REPOSITORY, source_ref
            )
            if not source_sha:
                _mark_dispatch_failed(
                    new_github_run,
                    f"could not resolve source ref {source_ref!r} to a commit "
                    "SHA; refusing to dispatch an unpinned source build",
                )
                return JsonResponse(
                    {
                        "error": (
                            f"Could not resolve the rustdesk source ref to a "
                            f"commit SHA: {source_ref}"
                        )
                    },
                    status=502,
                )
            logger.info(
                "RDGEN: source %s@%s pinned to commit %s for dispatch",
                _settings.RUSTDESK_REPOSITORY, source_ref, source_sha,
            )
            inputs_raw = {
                "server":server,
                "key":key,
                "apiServer":apiServer,
                "custom":encodedCustom,
                "uuid":myuuid,
                "iconlink_url":iconlink_url,
                "iconlink_uuid":iconlink_uuid,
                "iconlink_file":iconlink_file,
                "logolink_url":logolink_url,
                "logolink_uuid":logolink_uuid,
                "logolink_file":logolink_file,
                "privacylink_url":privacylink_url,
                "privacylink_uuid":privacylink_uuid,
                "privacylink_file":privacylink_file,
                "appname":appname,
                "genurl":full_url,
                "urlLink":urlLink,
                "downloadLink":downloadLink,
                "updateLink":updateLink,
                "rdgen":'true',
                "compname": compname,
                "androidappid":androidappid,
                "filename":filename,
                "source_repository": _settings.RUSTDESK_REPOSITORY,
                # Build record: keep the original ref AND the resolved SHA.
                "source_ref": source_ref,
                "source_sha": source_sha,
            }
            for field in PASSTHROUGH_FIELDS:
                value = cleaned_data.get(field)
                if isinstance(value, bool):
                    value = "true" if value else "false"
                inputs_raw[field] = "" if value is None else str(value)

            temporary_directory = Path("temp_zips")
            temp_json_path = temporary_directory / f"data_{uuid.uuid4()}.json"
            zip_filename = f"secrets_{myuuid}.zip"
            zip_path = temporary_directory / zip_filename
            temporary_directory.mkdir(parents=True, exist_ok=True)

            try:
                with open(temp_json_path, "w") as f:
                    json.dump(inputs_raw, f)

                with pyzipper.AESZipFile(
                    zip_path,
                    'w',
                    compression=pyzipper.ZIP_LZMA,
                    encryption=pyzipper.WZ_AES,
                ) as zf:
                    zf.setpassword(_settings.ZIP_PASSWORD.encode())
                    zf.write(temp_json_path, arcname="secrets.json")
                    asset_directory = Path("png") / myuuid
                    for asset_name in ("icon.png", "logo.png", "privacy.png"):
                        asset_path = asset_directory / asset_name
                        if asset_path.is_file():
                            zf.write(asset_path, arcname=f"assets/{asset_name}")
            except Exception:
                logger.exception("Failed to prepare encrypted build inputs")
                _mark_prepare_failed(new_github_run, "failed to prepare encrypted build inputs")
                Path(zip_path).unlink(missing_ok=True)
                return JsonResponse(
                    {"error": "Failed to prepare encrypted build inputs"},
                    status=500,
                )
            finally:
                Path(temp_json_path).unlink(missing_ok=True)

            try:
                input_blob_sha = _upload_input_blob(zip_path)
            except (OSError, ValueError, requests.RequestException) as exc:
                _mark_prepare_failed(new_github_run, f"failed to upload encrypted build inputs: {exc}")
                Path(zip_path).unlink(missing_ok=True)
                return JsonResponse(
                    {"error": f"Failed to upload encrypted build inputs: {exc}"},
                    status=502,
                )

            data = {
                "ref":_settings.GHBRANCH,
                "inputs":{
                    "version":version,
                    "input_blob_sha": input_blob_sha,
                    "build_uuid": myuuid,
                    "source_repository": _settings.RUSTDESK_REPOSITORY,
                    # Issue #30 re-review d2d12332 P1-2: pin the workflow checkout
                    # to the resolved commit SHA via the existing `source_ref`
                    # input (the undeclared `source_sha` input was removed).
                    "source_ref": source_sha,
                },
                "return_run_details": True
            } 
            #print(data)
            headers = {
                'Accept':  'application/vnd.github+json',
                'Content-Type': 'application/json',
                'Authorization': 'Bearer '+_settings.GHBEARER,
                'X-GitHub-Api-Version': '2026-03-10'
            }
            try:
                response = requests.post(
                    url, json=data, headers=headers,
                    timeout=_settings.GITHUB_DISPATCH_TIMEOUT,
                )
            except Exception as e:
                _mark_dispatch_lost(new_github_run, f"Connection error: {e}")
                Path(zip_path).unlink(missing_ok=True)
                # Issue #30 re-review 9ce416e7 P3: prefer the ALREADY-BOUND result
                # when this task already has a run (the conditional dispatch_lost
                # update missed); a connection error does not unbind it.
                if new_github_run.github_run_id is not None:
                    return JsonResponse(
                        {
                            "error": f"Connection error: {str(e)}; the task is already bound to workflow run {new_github_run.github_run_id}, which this error does not change",
                            "uuid": new_github_run.uuid,
                            "status": new_github_run.status,
                            "workflow_run_id": new_github_run.github_run_id,
                        },
                        status=200,
                    )
                # Issue #30 re-review 04dcf086 P2-3: return the task uuid + the
                # persisted status so the caller does not blindly re-dispatch a
                # task whose outcome is unknown.
                return JsonResponse(
                    {
                        "error": f"Connection error: {str(e)}",
                        "uuid": new_github_run.uuid,
                        "status": new_github_run.status,
                    },
                    status=500,
                )
            if response.status_code != 200:
                # Issue #30 re-review 564f41f3 P2-3: a 5xx server/gateway error leaves the
                # dispatch outcome UNKNOWN (GitHub may or may not have created the run), so
                # record dispatch_lost (recoverable via recover_dispatch_lost) instead of the
                # terminal dispatch_failed. An explicit client rejection (4xx) stays failed.
                Path(zip_path).unlink(missing_ok=True)
                if response.status_code >= 500:
                    _mark_dispatch_lost(
                        new_github_run,
                        f"GitHub server/gateway error (HTTP {response.status_code}); dispatch outcome unknown",
                    )
                    # Issue #30 re-review 9ce416e7 P3: after the re-read, prefer the
                    # ALREADY-BOUND result when this task already has a run (the
                    # conditional dispatch_lost update missed because the task was
                    # bound/claimed concurrently) — a bound task is NOT "recorded as
                    # dispatch_lost", so report the bound run instead.
                    if new_github_run.github_run_id is not None:
                        return JsonResponse(
                            {
                                "error": f"GitHub server/gateway error (HTTP {response.status_code}); the task is already bound to workflow run {new_github_run.github_run_id}, which this 5xx response does not change",
                                "uuid": new_github_run.uuid,
                                "status": new_github_run.status,
                                "workflow_run_id": new_github_run.github_run_id,
                                "github_status": response.status_code,
                            },
                            status=200,
                        )
                    # Issue #30 re-review 74288a16 P2-2: the outcome is UNKNOWN (not an
                    # explicit rejection); say so + return the task uuid and recorded status
                    # so the caller does not blindly re-dispatch a task that may already
                    # exist on GitHub.
                    return JsonResponse(
                        {
                            "error": "GitHub dispatch outcome unknown (server/gateway error); recorded as dispatch_lost and recoverable - do not re-dispatch blindly",
                            "uuid": new_github_run.uuid,
                            "status": new_github_run.status,
                            "github_status": response.status_code,
                        },
                        status=502,
                    )
                _mark_dispatch_failed(
                    new_github_run,
                    f"GitHub rejected the dispatch request (HTTP {response.status_code})",
                )
                return JsonResponse(
                    {
                        "error": "GitHub rejected the start request",
                        "github_status": response.status_code,
                    },
                    status=502,
                )
            try:
                github_data = response.json()
            except ValueError:
                github_data = {}
            # Issue #30 re-review 564f41f3 P2-3: a 200 whose body is not a JSON object
            # leaves the outcome UNKNOWN; treat it as a missing run ID below.
            if not isinstance(github_data, dict):
                github_data = {}
            run_id = github_data.get('workflow_run_id')
            if not run_id:
                # Issue #30 re-review 564f41f3 P2-3: the run may still exist, so record
                # dispatch_lost (recoverable) instead of the terminal dispatch_failed.
                _mark_dispatch_lost(new_github_run, "GitHub returned 200 without a workflow run ID; dispatch outcome unknown")
                Path(zip_path).unlink(missing_ok=True)
                # Issue #30 re-review 31179b34 P3-3: generate the response from the
                # FINALLY persisted record. If the task was ALREADY bound (the
                # conditional dispatch_lost update missed), report the bound result —
                # not a 502 "missing run ID" carrying an in_progress status + no id.
                if new_github_run.github_run_id is not None:
                    return _dispatch_result_response(new_github_run, myuuid, full_url)
                # Issue #30 re-review 04dcf086 P2-3: return the task uuid + the
                # persisted status (the outcome is unknown, not a clean failure).
                return JsonResponse(
                    {
                        "error": "GitHub did not return a workflow run ID",
                        "uuid": new_github_run.uuid,
                        "status": new_github_run.status,
                    },
                    status=502,
                )
            # Issue #30 re-review 04dcf086 P2-3: conditional claim. Attach the run
            # while the task is still UNBOUND — either dispatching (normal) or
            # dispatch_lost with no run ID (the poller marked an outcome-unknown
            # task lost before this late success arrived; the valid run ID is real
            # evidence and must be accepted, not discarded as an empty 202). A task
            # already bound to a run (claimed/recovered) is NOT clobbered. The
            # unique constraint on github_run_id is preserved: if another task
            # claimed this run ID first, the update raises IntegrityError (rolled
            # back to the savepoint) and that claim wins instead.
            try:
                with transaction.atomic():
                    GithubRun.objects.filter(
                        pk=new_github_run.pk,
                        status__in=["dispatching", "dispatch_lost"],
                        github_run_id__isnull=True,
                    ).update(
                        github_run_id=run_id,
                        status="in_progress",
                        # Issue #30 re-review 9ce416e7 P3: a late success taking over
                        # an unbound dispatch_lost task clears the stale "outcome
                        # unknown" error — the run is now bound, the outcome known.
                        last_error="",
                        updated_at=timezone.now(),
                    )
            except IntegrityError:
                # Issue #30 re-review 31179b34 P3-2/P3-3: re-read and DISTINGUISH:
                #  * this task already has a binding (recovery completed between
                #    reads) -> fall through and report the persisted (bound) result;
                #  * another task CONFIRMABLY holds this run ID -> record a
                #    recoverable dispatch_lost + return a 409 conflict (uuid +
                #    actual status); if recovery completes between the reads the
                #    task ends up bound and the bound result is reported instead;
                #  * no other task holds the run ID (a DIFFERENT integrity error,
                #    e.g. a trigger) -> re-raise so the real DB error surfaces,
                #    instead of a bogus 409.
                new_github_run.refresh_from_db()
                if new_github_run.github_run_id is not None:
                    pass  # already bound — fall through to the unified response
                elif GithubRun.objects.filter(github_run_id=run_id).exclude(
                    pk=new_github_run.pk
                ).exists():
                    GithubRun.objects.filter(
                        pk=new_github_run.pk,
                        status__in=["dispatching", "dispatch_lost"],
                        github_run_id__isnull=True,
                    ).update(
                        status="dispatch_lost",
                        last_error=(
                            f"workflow run {run_id} is already claimed by another "
                            "task; the dispatch outcome cannot be linked"
                        ),
                        updated_at=timezone.now(),
                    )
                    new_github_run.refresh_from_db()
                    if new_github_run.github_run_id is None:
                        # Still unbound after the recoverable mark -> a real conflict.
                        Path(zip_path).unlink(missing_ok=True)
                        return JsonResponse(
                            {
                                "error": f"workflow run {run_id} is already claimed by another task",
                                "uuid": new_github_run.uuid,
                                "status": new_github_run.status,
                            },
                            status=409,
                        )
                    # Recovery completed between the reads — the task is now bound;
                    # fall through to report the bound result (not a stale 409).
                else:
                    # Unconfirmed: no other task holds this run ID, so this
                    # IntegrityError is NOT a run-ID conflict — re-raise.
                    raise
            # Always re-read: the response below is built from the FINALLY
            # persisted record, so a late success for an already-bound task
            # reports the bound run, not the late payload's run.
            new_github_run.refresh_from_db()
            Path(zip_path).unlink(missing_ok=True)

            if is_json:
                # Issue #30 re-review 31179b34 P3-3: unified persisted-state response
                # (log URL derived from the FINALLY persisted run id, never the
                # possibly late/mismatched github payload).
                return _dispatch_result_response(new_github_run, myuuid, full_url)
            # Issue #30 re-review 9ce416e7 P3: render the FINALLY persisted state
            # (via the shared state renderer) instead of a hardcoded "dispatching"
            # + the (possibly late/mismatched) github payload's log link — an
            # already-bound task must show its bound run, not a stale waiting page.
            return _render_build_state(request, new_github_run, filename, platform)
        elif is_json:
            return JsonResponse({"errors": form.errors.get_json_data()}, status=400)
    else:
        form = GenerateForm()
    return render(request, 'generator.html', {'form': form})

BUILD_FAILURE_STATUSES = {
    "failure",
    "cancelled",
    "timed_out",
    "skipped",
    "action_required",
    "neutral",
    "stale",
    # Issue #30 finding 27: terminal states for dispatch attempts that never
    # produced a trackable workflow run.
    "dispatch_failed",
    "dispatch_lost",
    # Issue #30 re-review 1e6504d0 P2-5: preparation failures (invalid config,
    # failed input packaging/upload) are terminal too — the poll command already
    # treats prepare_failed as terminal, and the page must render the failure
    # view instead of waiting on a build that will never proceed.
    "prepare_failed",
}


def _build_state_json(gh_run):
    """Restricted JSON projection of a build task's state."""
    log_url = ""
    if gh_run.github_run_id:
        log_url = (
            f"https://github.com/{_settings.GHUSER}/{_settings.REPONAME}"
            f"/actions/runs/{gh_run.github_run_id}"
        )
    return {
        "uuid": str(gh_run.uuid),
        "status": gh_run.status,
        "log_url": log_url,
        "poll_failures": gh_run.poll_failures,
        "last_error": gh_run.last_error,
        "artifacts": (
            _artifact_payload(str(gh_run.uuid))
            if gh_run.status == "success"
            else []
        ),
    }


def _render_build_state(request, gh_run, filename, platform):
    log_url = ""
    if gh_run.github_run_id:
        log_url = (
            f"https://github.com/{_settings.GHUSER}/{_settings.REPONAME}"
            f"/actions/runs/{gh_run.github_run_id}"
        )
    if gh_run.status == "success":
        return render(request, 'generated.html', {
            'filename': filename,
            'uuid': str(gh_run.uuid),
            'platform': platform,
            'artifacts': _artifact_entries(str(gh_run.uuid)),
        })
    if gh_run.status in BUILD_FAILURE_STATUSES:
        return render(request, 'failure.html', {
            'log_url': log_url,
            'filename': filename,
            'uuid': str(gh_run.uuid),
            'platform': platform,
            'status': gh_run.status,
        })
    return render(request, 'waiting.html', {
        'filename': filename,
        'uuid': str(gh_run.uuid),
        'status': gh_run.status,
        'platform': platform,
        'log_url': log_url,
    })


@_require_internal
def check_for_file(request):
    filename = request.GET.get('filename')
    uuid = request.GET.get('uuid')
    platform = request.GET.get('platform')
    gh_run = get_object_or_404(GithubRun, uuid=uuid)

    if _wants_json(request):
        return JsonResponse(_build_state_json(gh_run))
    return _render_build_state(request, gh_run, filename, platform)

@_require_internal
def download(request):
    build_id = _normalize_build_id(request.GET.get('uuid'))
    filename = _safe_artifact_name(request.GET.get('filename'))
    if not build_id or not filename:
        return JsonResponse({"error": "Invalid build ID or filename"}, status=400)

    directory = _artifact_directory(build_id)
    file_path = directory / filename
    if not file_path.is_file() or file_path.is_symlink():
        return JsonResponse({"error": "Artifact not found"}, status=404)

    content_type = mimetypes.guess_type(filename)[0] or "application/octet-stream"
    return FileResponse(
        file_path.open("rb"),
        as_attachment=True,
        filename=filename,
        content_type=content_type,
    )


@_require_internal
def artifacts(request):
    requested_build = request.GET.get("build")
    if requested_build:
        build_ids = [_normalize_build_id(requested_build)]
        if not build_ids[0]:
            return JsonResponse({"error": "Invalid build ID"}, status=400)
    else:
        root = Path(_settings.ARTIFACT_ROOT)
        if not root.is_dir():
            build_ids = []
        else:
            build_ids = [
                path.name
                for path in root.iterdir()
                if path.is_dir() and _normalize_build_id(path.name)
            ]

    builds = []
    for build_id in build_ids:
        entries = _artifact_entries(build_id)
        if not entries:
            continue
        builds.append(
            {
                "uuid": build_id,
                "artifacts": _artifact_payload(build_id),
                "modified": max(entry["modified"] for entry in entries),
            }
        )
    builds.sort(key=lambda build: build["modified"], reverse=True)
    if _wants_json(request):
        return JsonResponse({"builds": builds})
    return render(request, "artifacts.html", {"builds": builds})


def delete_artifact_build(request):
    if request.method != "DELETE":
        return HttpResponseNotAllowed(["DELETE"])
    if not (_authorized_internal(request) or _authorized_upload(request)):
        return JsonResponse({"error": "Authentication required"}, status=401)
    build_id = _normalize_build_id(request.GET.get("uuid"))
    if not build_id:
        return JsonResponse({"error": "Invalid build ID"}, status=400)
    directory = _artifact_directory(build_id)
    if not directory.is_dir() or directory.is_symlink():
        return JsonResponse({"error": "Artifact not found"}, status=404)
    shutil.rmtree(directory)
    return HttpResponse(status=204)


@_require_internal
def get_png(request):
    build_id = _normalize_build_id(request.GET.get("uuid"))
    filename = request.GET.get("filename")
    if not build_id or filename not in {"icon.png", "logo.png", "privacy.png"}:
        return JsonResponse({"error": "Invalid image path"}, status=400)
    file_path = Path("png") / build_id / filename
    if not file_path.is_file() or file_path.is_symlink():
        return JsonResponse({"error": "Image not found"}, status=404)
    return FileResponse(
        file_path.open("rb"),
        filename=filename,
        content_type="image/png",
    )

def create_github_run(myuuid):
    new_github_run = GithubRun(
        uuid=myuuid,
        status="Starting generator...please wait"
    )
    new_github_run.save()

def update_github_run(request):
    if request.method != "POST":
        return HttpResponseNotAllowed(["POST"])
    if not _authorized_upload(request):
        return JsonResponse({"error": "Invalid upload token"}, status=401)
    try:
        data = json.loads(request.body)
    except json.JSONDecodeError:
        return JsonResponse({"error": "Invalid JSON"}, status=400)
    myuuid = _normalize_build_id(data.get("uuid"))
    mystatus = str(data.get("status") or "")
    if not myuuid or not mystatus or len(mystatus) > 100:
        return JsonResponse({"error": "Invalid build status"}, status=400)
    # queryset.update() bypasses auto_now, so stamp the timestamp explicitly
    # (Issue #30 finding 27: keep task state time-based reconciliation intact).
    GithubRun.objects.filter(Q(uuid=myuuid)).update(
        status=mystatus, updated_at=timezone.now()
    )
    return HttpResponse('')

def resize_and_encode_icon(imagefile):
    maxWidth = 200
    try:
        with io.BytesIO() as image_buffer:
            for chunk in imagefile.chunks():
                image_buffer.write(chunk)
            image_buffer.seek(0)

            img = Image.open(image_buffer)
            imgcopy = img.copy()
    except (IOError, OSError):
        raise ValueError("Uploaded file is not a valid image format.")

    # Check if resizing is necessary
    if img.size[0] <= maxWidth:
        with io.BytesIO() as image_buffer:
            imgcopy.save(image_buffer, format=imagefile.content_type.split('/')[1])
            image_buffer.seek(0)
            return_image = ContentFile(image_buffer.read(), name=imagefile.name)
        return base64.b64encode(return_image.read())

    # Calculate resized height based on aspect ratio
    wpercent = (maxWidth / float(img.size[0]))
    hsize = int((float(img.size[1]) * float(wpercent)))

    # Resize the image while maintaining aspect ratio using LANCZOS resampling
    imgcopy = imgcopy.resize((maxWidth, hsize), Image.Resampling.LANCZOS)

    with io.BytesIO() as resized_image_buffer:
        imgcopy.save(resized_image_buffer, format=imagefile.content_type.split('/')[1])
        resized_image_buffer.seek(0)

        resized_imagefile = ContentFile(resized_image_buffer.read(), name=imagefile.name)

    # Return the Base64 encoded representation of the resized image
    resized64 = base64.b64encode(resized_imagefile.read())
    #print(resized64)
    return resized64
 
#the following is used when accessed from an external source, like the rustdesk api server
def startgh(request):
    #print(request)
    data_ = json.loads(request.body)
    ####from here run the github action, we need user, repo, access token.
    url = 'https://api.github.com/repos/'+_settings.GHUSER+'/'+_settings.REPONAME+'/actions/workflows/generator-'+data_.get('platform')+'.yml/dispatches'  
    data = {
        "ref": _settings.GHBRANCH,
        "inputs":{
            "server":data_.get('server'),
            "key":data_.get('key'),
            "apiServer":data_.get('apiServer'),
            "custom":data_.get('custom'),
            "uuid":data_.get('uuid'),
            "iconlink":data_.get('iconlink'),
            "logolink":data_.get('logolink'),
            "appname":data_.get('appname'),
            "extras":data_.get('extras'),
            "filename":data_.get('filename')
        }
    } 
    headers = {
        'Accept':  'application/vnd.github+json',
        'Content-Type': 'application/json',
        'Authorization': 'Bearer '+_settings.GHBEARER,
        'X-GitHub-Api-Version': '2026-03-10'
    }
    response = requests.post(url, json=data, headers=headers)
    print(response)
    return HttpResponse(status=204)

def save_png(file, uuid, domain, name):
    file_save_path = "png/%s/%s" % (uuid, name)
    Path("png/%s" % uuid).mkdir(parents=True, exist_ok=True)

    if isinstance(file, str):  # Check if it's a base64 string
        try:
            header, encoded = file.split(';base64,')
            decoded_img = base64.b64decode(encoded)
            file = ContentFile(decoded_img, name=name) # Create a file-like object
        except ValueError:
            print("Invalid base64 data")
            return None  # Or handle the error as you see fit
        except Exception as e:  # Catch general exceptions during decoding
            print(f"Error decoding base64: {e}")
            return None
        
    with open(file_save_path, "wb+") as f:
        for chunk in file.chunks():
            f.write(chunk)
    # imageJson = {}
    # imageJson['url'] = domain
    # imageJson['uuid'] = uuid
    # imageJson['file'] = name
    #return "%s/%s" % (domain, file_save_path)
    return domain, uuid, name

def save_custom_client(request):
    if request.method != "POST":
        return HttpResponseNotAllowed(["POST"])
    if not _authorized_upload(request):
        return JsonResponse({"error": "Invalid upload token"}, status=401)

    uploaded_file = request.FILES.get("file")
    build_id = _normalize_build_id(request.POST.get("uuid"))
    filename = _safe_artifact_name(uploaded_file.name if uploaded_file else None)
    if not uploaded_file or not build_id or not filename:
        return JsonResponse(
            {"error": "A valid build UUID and supported artifact file are required"},
            status=400,
        )

    directory = _artifact_directory(build_id)
    directory.mkdir(parents=True, exist_ok=True)
    destination = directory / filename
    temporary = directory / f".{filename}.{secrets.token_hex(8)}.part"
    try:
        with temporary.open("wb") as target:
            for chunk in uploaded_file.chunks():
                target.write(chunk)
        os.replace(temporary, destination)
    finally:
        temporary.unlink(missing_ok=True)

    return JsonResponse(
        {
            "status": "saved",
            "uuid": build_id,
            "filename": filename,
            "size": destination.stat().st_size,
            "download_url": f"/download?uuid={build_id}&filename={filename}",
        },
        status=201,
    )

def cleanup_secrets(request):
    if request.method != "POST":
        return HttpResponseNotAllowed(["POST"])
    if not _authorized_upload(request):
        return JsonResponse({"error": "Invalid upload token"}, status=401)

    # Pass the UUID as a query param or in JSON body
    try:
        data = json.loads(request.body)
    except json.JSONDecodeError:
        return JsonResponse({"error": "Invalid JSON"}, status=400)
    my_uuid = _normalize_build_id(data.get('uuid'))
    
    if not my_uuid:
        return HttpResponse("Missing UUID", status=400)

    file_path = Path("temp_zips") / f"secrets_{my_uuid}.zip"
    file_path.unlink(missing_ok=True)

    return HttpResponse("Cleanup successful", status=200)

def get_zip(request):
    filename = request.GET.get('filename', '')
    match = re.fullmatch(
        r"secrets_([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\.zip",
        filename,
    )
    if not match or not _normalize_build_id(match.group(1)):
        return JsonResponse({"error": "Invalid filename"}, status=400)
    file_path = Path("temp_zips") / filename
    if not file_path.is_file():
        return JsonResponse({"error": "File not found"}, status=404)
    return FileResponse(
        file_path.open("rb"),
        as_attachment=True,
        filename=filename,
        content_type="application/zip",
    )
