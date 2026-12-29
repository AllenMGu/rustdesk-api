import io
import hashlib
import json
import os
import requests
import zipfile
from datetime import timedelta
from pathlib import Path
from tempfile import TemporaryDirectory
import time
import threading
import uuid
from unittest.mock import Mock, call, patch

import pyzipper

from django.core.files.uploadedfile import SimpleUploadedFile
from django.core.management import call_command
from django.core.management.base import CommandError
from django.db import IntegrityError, transaction
from django.test import RequestFactory, SimpleTestCase, TestCase, override_settings
from django.test import TransactionTestCase
from django.utils import timezone

from .artifact_crypto import (
    decrypt_archive,
    derive_artifact_password,
    encrypt_files,
)
from .custom_config import build_custom_config
from .forms import GenerateForm
from .github_artifacts import (
    COMPLETION_MARKER,
    _delete_artifact,
    _required_output_names,
    _valid_output_for_run,
    prune_old_artifacts,
    sync_github_run,
)
from .models import GithubRun
from .views import (
    _apply_default_permanent_password,
    _generator_form,
    _safe_artifact_name,
    _server_public_key,
    _upload_input_blob,
)




TEST_ZIP_PASSWORD = "test-rdgen-artifact-password"


def _encrypted_github_artifact(files, build_id):
    encrypted = io.BytesIO()
    with pyzipper.AESZipFile(
        encrypted,
        "w",
        compression=pyzipper.ZIP_DEFLATED,
        encryption=pyzipper.WZ_AES,
    ) as inner:
        inner.setpassword(derive_artifact_password(TEST_ZIP_PASSWORD, build_id))
        inner.setencryption(pyzipper.WZ_AES, nbits=256)
        for name, content in files.items():
            inner.writestr(name, content)
    outer = io.BytesIO()
    with zipfile.ZipFile(outer, "w", compression=zipfile.ZIP_DEFLATED) as archive:
        archive.writestr("rdgen-artifact.aes.zip", encrypted.getvalue())
    return outer.getvalue()


REQUESTED_FIELDS = {
    "ui_mode",
    "platform",
    "version",
    "exename",
    "appname",
    "androidappid",
    "direction",
    "installation",
    "settings",
    "serverIP",
    "RS_PUB_KEY",
    "apiServer",
    "urlLink",
    "downloadLink",
    "updateLink",
    "compname",
    "passApproveMode",
    "permanentPassword",
    "unlockPin",
    "denyLan",
    "enableDirectIP",
    "autoClose",
    "hideSecuritySettings",
    "hideNetworkSettings",
    "hideServerSettings",
    "hideRemotePrinterSettings",
    "remove_preset_password_warning",
    "iconfile",
    "logofile",
    "privacy_wallpaper",
    "theme",
    "themeDorO",
    "image_quality",
    "custom_fps",
    "permissionsType",
    "enableKeyboard",
    "enableClipboard",
    "enableFileTransfer",
    "enableTCP",
    "enableRemoteRestart",
    "enableRecording",
    "enableBlockingInput",
    "enableRemoteModi",
    "enableCamera",
    "enableTerminal",
    "delayFix",
    "defaultManual",
    "overrideManual",
    "allowHostnameAsId",
    "disable_check_update",
    "hide_powered_by_me",
    "enable_udp_punch",
    "enable_ipv6_punch",
    "enable_file_copy_paste",
    "hide_account",
    "hideProxySettings",
    "hideWebsocketSettings",
    "hidecm",
    "enableAudio",
    "enablePrinter",
    "removeWallpaper",
    "cycleMonitor",
    "xOffline",
    "hide_chat_voice",
    "collapse_toolbar",
    "privacy_mode",
    "hide_username_on_card",
    "view_style",
    "hide_sensitive_ui",
    "hideTray",
    "hidePassword",
    "hideMenuBar",
    "hideQuit",
    "addcopy",
    "applyprivacy",
    "passpolicy",
    "hideService_Start_Stop",
    "allow_numeric_one_time_password",
    "no_uninstall",
    "disable_install",
    "allowD3dRender",
    "viewOnly",
    "use_texture_render",
    "pre_elevate_service",
    "sync_init_clipboard",
}


class GenerateFormTests(SimpleTestCase):
    def test_all_requested_json_fields_are_supported(self):
        self.assertEqual(set(), REQUESTED_FIELDS - set(GenerateForm.base_fields))

    def test_1_4_9_json_payload_is_valid(self):
        request = RequestFactory().post(
            "/generator",
            data=json.dumps(
                {
                    "platform": "windows",
                    "version": "1.4.9",
                    "exename": "example",
                    "appname": "ExampleDesk",
                    "direction": "both",
                    "installation": "installationY",
                    "settings": "settingsN",
                    "serverIP": "rustdesk.example.com",
                    "RS_PUB_KEY": "QUJDRA==",
                    "apiServer": "https://rustdesk.example.com",
                    "theme": "system",
                    "themeDorO": "default",
                    "passApproveMode": "password-click",
                    "permissionsType": "custom",
                    "image_quality": "balanced",
                    "custom_fps": "30",
                    "view_style": False,
                    "privacy_wallpaper": {},
                }
            ),
            content_type="application/json",
        )
        form, is_json = _generator_form(request)
        self.assertTrue(is_json)
        self.assertTrue(form.is_valid(), form.errors)
        self.assertEqual("", form.cleaned_data["view_style"])
        self.assertEqual("", form.cleaned_data["privacy_wallpaper"])

    @override_settings(RUSTDESK_PUBLIC_KEY_FILE="/server/id_ed25519.pub")
    @patch("rdgenerator.views.Path.read_text")
    def test_reads_integrated_server_public_key(self, read_text):
        read_text.return_value = "S2tra2tra2tra2tra2tra2tra2tra2tra2tra2tra2s="
        self.assertEqual(read_text.return_value, _server_public_key())

    @override_settings(DEFAULT_PERMANENT_PASSWORD="server-side-example")
    def test_uses_server_default_when_payload_password_is_empty(self):
        cleaned_data = _apply_default_permanent_password(
            {"permanentPassword": ""}
        )
        self.assertEqual(
            "server-side-example",
            cleaned_data["permanentPassword"],
        )

    @override_settings(DEFAULT_PERMANENT_PASSWORD="server-side-example")
    def test_payload_password_overrides_server_default(self):
        cleaned_data = _apply_default_permanent_password(
            {"permanentPassword": "request-example"}
        )
        self.assertEqual("request-example", cleaned_data["permanentPassword"])

    def test_rejects_urls_that_can_inject_workflow_commands(self):
        base = {
            "platform": "windows",
            "version": "1.4.9",
            "exename": "example",
            "appname": "ExampleDesk",
            "direction": "both",
            "installation": "installationY",
            "settings": "settingsN",
            "serverIP": "rustdesk.example.com",
            "RS_PUB_KEY": "QUJDRA==",
            "theme": "system",
            "themeDorO": "default",
            "passApproveMode": "password-click",
            "permissionsType": "custom",
            "image_quality": "balanced",
        }
        for field in ("apiServer", "urlLink", "downloadLink", "updateLink"):
            form = GenerateForm({
                **base,
                field: "https://example.com/$(whoami)",
            })
            self.assertFalse(form.is_valid())
            self.assertIn(field, form.errors)


class CustomConfigTests(SimpleTestCase):
    def test_maps_requested_options_to_rustdesk_schema(self):
        config = build_custom_config(
            {
                "appname": "ExampleRustDesk",
                "direction": "both",
                "installation": "installationY",
                "settings": "settingsN",
                "permanentPassword": "example-only",
                "permissionsType": "custom",
                "enableKeyboard": True,
                "enableClipboard": True,
                "enableFileTransfer": True,
                "enableAudio": False,
                "enableTCP": True,
                "enableRemoteRestart": True,
                "enableRecording": True,
                "enableBlockingInput": True,
                "enableRemoteModi": True,
                "enablePrinter": False,
                "enableCamera": True,
                "enableTerminal": True,
                "denyLan": True,
                "enableDirectIP": True,
                "autoClose": True,
                "hidecm": False,
                "removeWallpaper": False,
                "remove_preset_password_warning": True,
                "hideSecuritySettings": True,
                "hideNetworkSettings": True,
                "hideServerSettings": True,
                "hideRemotePrinterSettings": True,
                "allowHostnameAsId": True,
                "disable_check_update": True,
                "hide_powered_by_me": True,
                "enable_udp_punch": True,
                "enable_ipv6_punch": True,
                "enable_file_copy_paste": True,
                "image_quality": "balanced",
                "custom_fps": 30,
                "allow_numeric_one_time_password": False,
                "defaultManual": "custom-setting=custom-value",
            }
        )

        self.assertEqual("ExampleRustDesk", config["app-name"])
        self.assertEqual("Y", config["disable-settings"])
        self.assertEqual("example-only", config["password"])
        defaults = config["default-settings"]
        self.assertEqual("N", defaults["enable-lan-discovery"])
        self.assertEqual("Y", defaults["direct-server"])
        self.assertEqual("Y", defaults["remove-preset-password-warning"])
        self.assertEqual("Y", defaults["hide-security-settings"])
        self.assertEqual("N", defaults["enable-check-update"])
        self.assertEqual("Y", defaults["enable-udp-punch"])
        self.assertEqual("Y", defaults["enable-file-copy-paste"])
        self.assertEqual("balanced", defaults["image-quality"])
        self.assertEqual("30", defaults["custom-fps"])
        self.assertEqual("custom-value", defaults["custom-setting"])

    def test_custom_fps_type_guard(self):
        """Issue #30 finding 30: non-numeric custom_fps values are skipped
        instead of reaching the client config as garbage; numeric values are
        coerced to strings."""
        for invalid in ("abc", "30fps", None, {"fps": 30}, [30]):
            with self.subTest(invalid=invalid):
                config = build_custom_config({"custom_fps": invalid})
                self.assertNotIn("custom-fps", config["default-settings"])
                self.assertNotIn("custom-fps", config["override-settings"])
        for valid, expected in ((30, "30"), ("45", "45"), (120, "120")):
            with self.subTest(valid=valid):
                config = build_custom_config({"custom_fps": valid})
                self.assertEqual(
                    expected, config["default-settings"]["custom-fps"]
                )

    def test_custom_fps_follows_override_mode(self):
        """Issue #30 finding 30: custom-fps placement follows the permissions
        override selection (the shared target), as documented in
        docs/fps-verification.md."""
        config = build_custom_config(
            {"permissionsDorO": "override", "custom_fps": 60}
        )
        self.assertEqual("60", config["override-settings"]["custom-fps"])
        self.assertNotIn("custom-fps", config["default-settings"])

    def test_manual_settings_cannot_inject_invalid_custom_fps(self):
        """Issue #30 re-review (master 29ef0a7e) P2: the advanced manual
        settings (defaultManual / overrideManual) are merged *after* the
        form-bounded custom_fps, so an invalid custom-fps in the manual text
        could overwrite or add a value the form never validates. The merged
        custom-fps in each section must be an integer within 5-120, else
        build_custom_config raises ValueError (the generator view surfaces the
        prompt and stops the workflow dispatch — see
        GeneratorPlatformDispatchTests.test_invalid_manual_custom_fps_is_not_dispatched).
        """
        # Boundary values are accepted and normalized to canonical strings.
        for boundary in ("5", "120"):
            with self.subTest(mode="default", boundary=boundary):
                config = build_custom_config(
                    {"custom_fps": 60, "defaultManual": f"custom-fps={boundary}"}
                )
                self.assertEqual(boundary, config["default-settings"]["custom-fps"])
        # Out-of-range, non-integer, and empty values are rejected (default mode).
        for invalid in ("4", "121", "abc", "5.9", ""):
            with self.subTest(mode="default", invalid=invalid):
                with self.assertRaises(ValueError):
                    build_custom_config(
                        {"custom_fps": 60, "defaultManual": f"custom-fps={invalid}"}
                    )
        # Override mode (overrideManual) is validated the same way.
        with self.subTest(mode="override"):
            config = build_custom_config(
                {
                    "permissionsDorO": "override",
                    "custom_fps": 60,
                    "overrideManual": "custom-fps=100",
                }
            )
            self.assertEqual("100", config["override-settings"]["custom-fps"])
        for invalid in ("4", "121", "abc", "5.9", ""):
            with self.subTest(mode="override", invalid=invalid):
                with self.assertRaises(ValueError):
                    build_custom_config(
                        {
                            "permissionsDorO": "override",
                            "custom_fps": 60,
                            "overrideManual": f"custom-fps={invalid}",
                        }
                    )


class _ResolveSourceShaMockMixin:
    """Issue #30 re-review d2d12332 P1-1: the generator dispatch resolves the
    source ref to a commit SHA via a GitHub GET. Mix into any test class that
    drives the dispatch path so the GET is mocked and no test depends on the
    external network; the resolved SHA is a fixed placeholder."""

    def setUp(self):
        super().setUp()
        get_patcher = patch("rdgenerator.views.requests.get")
        self.addCleanup(get_patcher.stop)
        sha_response = Mock(status_code=200)
        sha_response.json.return_value = {"sha": "b" * 40}
        get_patcher.start().return_value = sha_response


class GeneratorPlatformDispatchTests(_ResolveSourceShaMockMixin, TestCase):
    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBRANCH="master",
        GHBEARER="test-token",
        ZIP_PASSWORD="test-zip-password",
        RDGEN_INTERNAL_TOKEN="",
    )
    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_dispatches_android_through_the_monorepo_workflow(
        self,
        upload_input_blob,
        post,
    ):
        upload_input_blob.return_value = "a" * 40
        response = Mock(status_code=200)
        response.json.return_value = {
            "workflow_run_id": 12345,
            "html_url": "https://github.test/actions/runs/12345",
        }
        post.return_value = response

        result = self.client.post(
            "/generator",
            data=json.dumps(
                {
                    "platform": "android",
                    "version": "1.4.9",
                    "exename": "ExampleRustDesk",
                    "appname": "ExampleRustDesk",
                    "direction": "both",
                    "installation": "installationY",
                    "settings": "settingsY",
                    "theme": "system",
                    "themeDorO": "default",
                    "passApproveMode": "password-click",
                    "permissionsType": "custom",
                    "image_quality": "balanced",
                }
            ),
            content_type="application/json",
        )

        self.assertEqual(202, result.status_code, result.content)
        self.assertEqual("android", GithubRun.objects.get().platform)
        request = post.call_args
        self.assertIn("generator-android.yml/dispatches", request.args[0])
        self.assertEqual("a" * 40, request.kwargs["json"]["inputs"]["input_blob_sha"])
        self.assertTrue(request.kwargs["json"]["inputs"]["build_uuid"])
        # Issue #30 re-review d2d12332 P1-2: the workflow checkout is pinned to
        # the resolved commit SHA via source_ref; the undeclared source_sha
        # input is gone.
        inputs = request.kwargs["json"]["inputs"]
        self.assertEqual("b" * 40, inputs["source_ref"])
        self.assertNotIn("source_sha", inputs)

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBRANCH="master",
        GHBEARER="test-token",
        ZIP_PASSWORD="test-zip-password",
        RDGEN_INTERNAL_TOKEN="",
    )
    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_invalid_manual_custom_fps_is_not_dispatched(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review (master 29ef0a7e) P2: an invalid custom-fps
        # injected via the advanced manual settings must be rejected before any
        # workflow dispatch. The view marks the run prepare_failed and returns
        # 400 without uploading the input blob or triggering the build workflow.
        result = self.client.post(
            "/generator",
            data=json.dumps(
                {
                    "platform": "android",
                    "version": "1.4.9",
                    "exename": "ExampleRustDesk",
                    "appname": "ExampleRustDesk",
                    "direction": "both",
                    "installation": "installationY",
                    "settings": "settingsY",
                    "theme": "system",
                    "themeDorO": "default",
                    "passApproveMode": "password-click",
                    "permissionsType": "custom",
                    "image_quality": "balanced",
                    "defaultManual": "custom-fps=4",
                }
            ),
            content_type="application/json",
        )
        self.assertEqual(400, result.status_code, result.content)
        post.assert_not_called()
        upload_input_blob.assert_not_called()
        github_run = GithubRun.objects.get()
        self.assertEqual("prepare_failed", github_run.status)


class BuildTaskPersistenceTests(_ResolveSourceShaMockMixin, TestCase):
    """Issue #30 finding 27: build tasks are recorded before the workflow is
    triggered, dispatch failures leave a trace, requests are idempotent, and
    orphaned dispatches are reconciled by the poll command."""

    BASE_PAYLOAD = {
        "platform": "android",
        "version": "1.4.9",
        "exename": "ExampleRustDesk",
        "appname": "ExampleRustDesk",
        "direction": "both",
        "installation": "installationY",
        "settings": "settingsY",
        "theme": "system",
        "themeDorO": "default",
        "passApproveMode": "password-click",
        "permissionsType": "custom",
        "image_quality": "balanced",
    }

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBRANCH="master",
        GHBEARER="test-token",
        ZIP_PASSWORD="test-zip-password",
        RDGEN_INTERNAL_TOKEN="",
        GITHUB_DISPATCH_TIMEOUT=(1, 2),
        GITHUB_DISPATCH_STALE_SECONDS=300,
    )
    def _post_generator(self, client, extra=None):
        payload = dict(self.BASE_PAYLOAD)
        if extra:
            payload.update(extra)
        return client.post(
            "/generator",
            data=json.dumps(payload),
            content_type="application/json",
        )

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_task_is_recorded_before_dispatch_is_triggered(
        self, upload_input_blob, post
    ):
        upload_input_blob.return_value = "a" * 40
        recorded_at_dispatch = []

        def dispatch_side_effect(*args, **kwargs):
            # The task row must already exist when the workflow is triggered.
            build_uuid = kwargs.get("json", {}).get("inputs", {}).get("build_uuid")
            recorded_at_dispatch.append(
                GithubRun.objects.filter(uuid=build_uuid).exists()
            )
            response = Mock(status_code=200)
            response.json.return_value = {"workflow_run_id": 424242}
            return response

        post.side_effect = dispatch_side_effect
        result = self._post_generator(self.client)
        self.assertEqual(202, result.status_code, result.content)
        self.assertEqual([True], recorded_at_dispatch)
        github_run = GithubRun.objects.get()
        self.assertEqual("in_progress", github_run.status)
        self.assertEqual(424242, github_run.github_run_id)
        self.assertIn("timeout", post.call_args.kwargs)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_connection_error_is_persisted_as_recoverable_dispatch_lost(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review bc961bc6 P2-4: a connection error means the
        # dispatch outcome is UNKNOWN (GitHub may have received the request),
        # so the task is recorded as dispatch_lost - recoverable via
        # recover_dispatch_lost - instead of the terminal dispatch_failed.
        upload_input_blob.return_value = "a" * 40
        post.side_effect = requests.ConnectionError("boom")
        result = self._post_generator(self.client)
        self.assertEqual(500, result.status_code)
        github_run = GithubRun.objects.get()
        self.assertEqual("dispatch_lost", github_run.status)
        self.assertIn("Connection error", github_run.last_error)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_github_rejection_is_persisted_as_dispatch_failed(
        self, upload_input_blob, post
    ):
        upload_input_blob.return_value = "a" * 40
        post.return_value = Mock(status_code=422)
        result = self._post_generator(self.client)
        self.assertEqual(502, result.status_code)
        github_run = GithubRun.objects.get()
        self.assertEqual("dispatch_failed", github_run.status)
        self.assertIn("HTTP 422", github_run.last_error)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_missing_workflow_run_id_is_persisted(self, upload_input_blob, post):
        upload_input_blob.return_value = "a" * 40
        response = Mock(status_code=200)
        response.json.return_value = {}
        post.return_value = response
        result = self._post_generator(self.client)
        self.assertEqual(502, result.status_code)
        github_run = GithubRun.objects.get()
        # Issue #30 re-review 564f41f3 P2-3: a 200 without a workflow run ID is an
        # UNKNOWN outcome (the run may still exist), so it is persisted as
        # dispatch_lost (recoverable via recover_dispatch_lost), not dispatch_failed.
        self.assertEqual("dispatch_lost", github_run.status)
        self.assertIn("workflow run ID", github_run.last_error)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_5xx_response_status_matches_persisted_record(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review 04dcf086 P2-3: a 5xx leaves the outcome unknown;
        # the task is persisted as dispatch_lost AND the response must report the
        # PERSISTED status (not the stale in-memory "dispatching") + the uuid.
        upload_input_blob.return_value = "a" * 40
        post.return_value = Mock(status_code=503)
        result = self._post_generator(self.client)
        self.assertEqual(502, result.status_code)
        github_run = GithubRun.objects.get()
        self.assertEqual("dispatch_lost", github_run.status)
        body = json.loads(result.content)
        self.assertEqual("dispatch_lost", body["status"])
        self.assertEqual(str(github_run.uuid), body["uuid"])

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_connection_error_response_includes_uuid_and_status(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review 04dcf086 P2-3: the connection-error response must
        # carry the task uuid + the persisted (dispatch_lost) status.
        upload_input_blob.return_value = "a" * 40
        post.side_effect = requests.ConnectionError("boom")
        result = self._post_generator(self.client)
        self.assertEqual(500, result.status_code)
        github_run = GithubRun.objects.get()
        self.assertEqual("dispatch_lost", github_run.status)
        body = json.loads(result.content)
        self.assertEqual(str(github_run.uuid), body["uuid"])
        self.assertEqual("dispatch_lost", body["status"])

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_missing_run_id_response_includes_uuid_and_status(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review 04dcf086 P2-3: a 200 without a run ID is an unknown
        # outcome; the response must carry the uuid + the persisted status.
        upload_input_blob.return_value = "a" * 40
        response = Mock(status_code=200)
        response.json.return_value = {}
        post.return_value = response
        result = self._post_generator(self.client)
        self.assertEqual(502, result.status_code)
        github_run = GithubRun.objects.get()
        self.assertEqual("dispatch_lost", github_run.status)
        body = json.loads(result.content)
        self.assertEqual(str(github_run.uuid), body["uuid"])
        self.assertEqual("dispatch_lost", body["status"])

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_late_success_after_poller_marked_lost_is_accepted(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review 04dcf086 P2-3: the poller marked the task
        # dispatch_lost (no run ID) before a LATE 200 with a valid run ID arrives.
        # The valid run ID is real evidence and must be ACCEPTED (bound, in
        # progress), not discarded as an empty 202.
        upload_input_blob.return_value = "a" * 40

        def dispatch_side_effect(*args, **kwargs):
            # Simulate the poller marking the task lost while the dispatch is in
            # flight (outcome unknown, no run ID yet).
            GithubRun.objects.filter(
                status="dispatching", github_run_id__isnull=True
            ).update(status="dispatch_lost")
            response = Mock(status_code=200)
            response.json.return_value = {
                "workflow_run_id": 777,
                "html_url": "https://github.com/x/y/actions/runs/777",
            }
            return response

        post.side_effect = dispatch_side_effect
        result = self._post_generator(self.client)
        self.assertEqual(202, result.status_code, result.content)
        github_run = GithubRun.objects.get()
        self.assertEqual("in_progress", github_run.status)
        self.assertEqual(777, github_run.github_run_id)
        body = json.loads(result.content)
        self.assertEqual("in_progress", body["status"])
        self.assertEqual(777, body["workflow_run_id"])
        self.assertIn("/runs/777", body["log_url"])

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_late_success_does_not_clobber_bound_run_or_mix_log_url(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review 04dcf086 P2-3: the task is already bound to run 82
        # (claimed/recovered) when a LATE 200 for run 67 arrives. The DB must keep
        # run 82 (no clobber), and the response must NOT mix run id 82 with the
        # late payload's log link 67.
        upload_input_blob.return_value = "a" * 40

        def dispatch_side_effect(*args, **kwargs):
            # Simulate the task already being claimed/bound to run 82.
            GithubRun.objects.filter(
                status="dispatching", github_run_id__isnull=True
            ).update(github_run_id=82, status="in_progress")
            response = Mock(status_code=200)
            response.json.return_value = {
                "workflow_run_id": 67,
                "html_url": "https://github.com/x/y/actions/runs/67",
            }
            return response

        post.side_effect = dispatch_side_effect
        result = self._post_generator(self.client)
        self.assertEqual(202, result.status_code, result.content)
        github_run = GithubRun.objects.get()
        self.assertEqual(82, github_run.github_run_id)
        self.assertEqual("in_progress", github_run.status)
        body = json.loads(result.content)
        self.assertEqual(82, body["workflow_run_id"])
        self.assertIn("/runs/82", body["log_url"])
        self.assertNotIn("/runs/67", body["log_url"])

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_run_id_conflict_with_another_task_is_not_a_success(self, upload_input_blob, post):
        # Issue #30 re-review 9ce416e7 P2-3: two tasks receive the SAME run ID.
        # Another task already holds run 67; this task's claim hits the unique
        # constraint. It must NOT get a 202 success carrying an empty ID — instead
        # it gets a clear conflict response (uuid + actual status) and a recoverable
        # dispatch_lost state; the other task's binding is unchanged.
        upload_input_blob.return_value = "a" * 40

        def dispatch_side_effect(*args, **kwargs):
            # Another task claims run 67 first (before this task's write-back).
            GithubRun.objects.create(
                uuid="other-task-67",
                status="in_progress",
                github_run_id=67,
                platform="android",
            )
            response = Mock(status_code=200)
            response.json.return_value = {
                "workflow_run_id": 67,
                "html_url": "https://github.com/x/y/actions/runs/67",
            }
            return response

        post.side_effect = dispatch_side_effect
        result = self._post_generator(self.client)
        # Not a success: conflict status (409) with the uuid + actual status.
        self.assertEqual(409, result.status_code, result.content)
        body = json.loads(result.content)
        self.assertIn("uuid", body)
        self.assertEqual("dispatch_lost", body["status"])
        # The other task's binding is unchanged.
        other = GithubRun.objects.get(uuid="other-task-67")
        self.assertEqual(67, other.github_run_id)
        self.assertEqual("in_progress", other.status)
        # This task is unbound + dispatch_lost (recoverable), NOT an empty-ID success.
        b = GithubRun.objects.get(uuid=body["uuid"])
        self.assertIsNone(b.github_run_id)
        self.assertEqual("dispatch_lost", b.status)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_late_5xx_after_binding_reports_bound_result(self, upload_input_blob, post):
        # Issue #30 re-review 9ce416e7 P3: the task is already bound to run 82
        # (claimed/recovered concurrently) when a LATE 503 arrives. The response
        # must report the bound result — NOT "recorded as dispatch_lost" — because
        # the conditional dispatch_lost update missed (the task was already bound).
        upload_input_blob.return_value = "a" * 40

        def dispatch_side_effect(*args, **kwargs):
            # Simulate the task being bound to run 82 while the dispatch is in flight.
            GithubRun.objects.filter(
                status="dispatching", github_run_id__isnull=True
            ).update(github_run_id=82, status="in_progress")
            return Mock(status_code=503)

        post.side_effect = dispatch_side_effect
        result = self._post_generator(self.client)
        self.assertEqual(200, result.status_code, result.content)
        body = json.loads(result.content)
        self.assertEqual(82, body["workflow_run_id"])
        self.assertEqual("in_progress", body["status"])
        self.assertNotIn("dispatch_lost", body["error"])
        # The DB keeps run 82 (the 5xx neither unbound nor marked it lost).
        github_run = GithubRun.objects.get()
        self.assertEqual(82, github_run.github_run_id)
        self.assertEqual("in_progress", github_run.status)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_late_success_taking_over_lost_task_clears_last_error(self, upload_input_blob, post):
        # Issue #30 re-review 9ce416e7 P3: a late success taking over an unbound
        # dispatch_lost task clears the stale "outcome unknown" last_error — the
        # run is now bound and the outcome is known.
        upload_input_blob.return_value = "a" * 40

        def dispatch_side_effect(*args, **kwargs):
            # Simulate the poller having marked the task lost WITH a stale error.
            GithubRun.objects.filter(
                status="dispatching", github_run_id__isnull=True
            ).update(status="dispatch_lost", last_error="dispatch outcome unknown")
            response = Mock(status_code=200)
            response.json.return_value = {
                "workflow_run_id": 555,
                "html_url": "https://github.com/x/y/actions/runs/555",
            }
            return response

        post.side_effect = dispatch_side_effect
        result = self._post_generator(self.client)
        self.assertEqual(202, result.status_code, result.content)
        github_run = GithubRun.objects.get()
        self.assertEqual("in_progress", github_run.status)
        self.assertEqual(555, github_run.github_run_id)
        # The stale last_error is cleared.
        self.assertEqual("", github_run.last_error)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_missing_run_id_for_already_bound_task_reports_bound_result(self, upload_input_blob, post):
        # Issue #30 re-review 31179b34 P3-3: the task is already bound to run 82
        # when a 200 WITHOUT a run ID arrives. The response must report the bound
        # result (202 + run 82 + in_progress) — NOT a 502 "missing run ID" carrying
        # an in_progress status and no run id (the contradictory combination).
        upload_input_blob.return_value = "a" * 40

        def dispatch_side_effect(*args, **kwargs):
            # Simulate the task already being bound to run 82.
            GithubRun.objects.filter(
                status="dispatching", github_run_id__isnull=True
            ).update(github_run_id=82, status="in_progress")
            response = Mock(status_code=200)
            response.json.return_value = {}  # 200 but no workflow_run_id
            return response

        post.side_effect = dispatch_side_effect
        result = self._post_generator(self.client)
        self.assertEqual(202, result.status_code, result.content)
        body = json.loads(result.content)
        self.assertEqual(82, body["workflow_run_id"])
        self.assertEqual("in_progress", body["status"])
        self.assertIn("/runs/82", body["log_url"])
        # The DB keeps run 82 (the missing-ID write-back did not unbind it).
        github_run = GithubRun.objects.get()
        self.assertEqual(82, github_run.github_run_id)
        self.assertEqual("in_progress", github_run.status)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_idempotent_replay_returns_existing_task_without_redispatch(
        self, upload_input_blob, post
    ):
        existing = GithubRun.objects.create(
            uuid="8ddf9e50-12c5-44fd-8f45-158147beff23",
            status="in_progress",
            github_run_id=999,
            platform="android",
            filename="ExampleRustDesk",
        )
        result = self._post_generator(
            self.client, {"build_uuid": existing.uuid}
        )
        self.assertEqual(202, result.status_code)
        body = json.loads(result.content)
        self.assertEqual("in_progress", body["status"])
        self.assertEqual(existing.uuid, body["uuid"])
        post.assert_not_called()
        upload_input_blob.assert_not_called()
        self.assertEqual(1, GithubRun.objects.count())

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_concurrent_duplicate_build_uuid_reconciles_without_redispatch(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review P2-2: 模拟竞态——守卫的存在性检查看不到行
        # （竞态窗口），但原子插入撞上唯一约束。败者必须返回胜出者的任务
        # 状态（202），而不是 500 或重复派发工作流。
        existing = GithubRun.objects.create(
            uuid="9a5b0e6f-1234-4cde-8f56-777777777777",
            status="in_progress",
            github_run_id=777,
            platform="windows",
            filename="ExampleRustDesk",
        )
        real_filter = GithubRun.objects.filter
        state = {"guard_checked": False}

        def race_filter(*args, **kwargs):
            queryset = real_filter(*args, **kwargs)
            if not state["guard_checked"]:
                state["guard_checked"] = True
                return queryset.none()  # 守卫：竞态窗口内看不到已存在的行
            return queryset

        with patch.object(GithubRun.objects, "filter", race_filter):
            result = self._post_generator(
                self.client, {"build_uuid": existing.uuid}
            )
        self.assertEqual(202, result.status_code)
        body = json.loads(result.content)
        self.assertEqual("in_progress", body["status"])
        self.assertEqual(existing.uuid, body["uuid"])
        post.assert_not_called()
        upload_input_blob.assert_not_called()
        self.assertEqual(1, GithubRun.objects.count())

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_concurrent_requests_upload_and_dispatch_once_total(
        self, upload_input_blob, post
    ):
        # Issue #30 re-review P1-1: 两个携带相同 build_uuid 的并发请求。第一个
        # 创建任务并上传+派发一次；第二个的存在性检查在第一次插入提交前运行，
        # 在唯一约束上落败——返回胜出者状态，不再触碰 uuid 作用域的共享文件、
        # 不再上传、不再派发。两请求合计：上传一次、派发一次。
        upload_input_blob.return_value = "a" * 40
        response = Mock(status_code=200)
        response.json.return_value = {"workflow_run_id": 424242}
        post.return_value = response
        race_uuid = "bcdef321-9876-4abc-def0-123456789abc"

        # 请求 1：守卫未命中 → 赢得插入 → 上传 + 派发各一次。
        r1 = self._post_generator(self.client, {"build_uuid": race_uuid})
        self.assertEqual(202, r1.status_code, r1.content)

        # 请求 2：相同 uuid；其守卫看不到行（竞态窗口），于是尝试插入并在
        # 唯一约束上落败。
        real_filter = GithubRun.objects.filter
        state = {"guard_checked": False}

        def race_filter(*args, **kwargs):
            queryset = real_filter(*args, **kwargs)
            if not state["guard_checked"]:
                state["guard_checked"] = True
                return queryset.none()
            return queryset

        with patch.object(GithubRun.objects, "filter", race_filter):
            r2 = self._post_generator(self.client, {"build_uuid": race_uuid})
        self.assertEqual(202, r2.status_code, r2.content)

        # 两请求合计：上传一次、派发一次、一行任务。
        self.assertEqual(1, upload_input_blob.call_count)
        self.assertEqual(1, post.call_count)
        self.assertEqual(1, GithubRun.objects.count())
        github_run = GithubRun.objects.get(uuid=race_uuid)
        self.assertEqual("in_progress", github_run.status)
        self.assertEqual(424242, github_run.github_run_id)

    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_invalid_build_uuid_is_rejected(self, upload_input_blob, post):
        result = self._post_generator(self.client, {"build_uuid": "not-a-uuid"})
        self.assertEqual(400, result.status_code)
        post.assert_not_called()
        self.assertEqual(0, GithubRun.objects.count())

    @override_settings(RDGEN_INTERNAL_TOKEN="test-internal-token")
    def test_prepare_failed_renders_failure_page(self):
        # Issue #30 re-review 1e6504d0 P2-5：prepare_failed 是终态（轮询命令已
        # 将其视为终态）。页面必须展示失败视图——而非 waiting.html——否则准备
        # 失败的构建会让页面一直等待一个不会继续的构建。
        # Issue #30 re-review fef88f63 合并前修复：Django 6.0 的 render() 返回
        # 普通 HttpResponse，templates/context 仅由测试客户端附加——改为经
        # self.client.get 携带测试专用内部令牌请求 /check_for_file 的 HTML
        # 响应，再用测试客户端断言。
        gh_run = GithubRun.objects.create(
            uuid="cd123456-7890-4abc-def0-123456789abc",
            status="prepare_failed",
            platform="android",
            filename="ExampleRustDesk",
        )
        response = self.client.get(
            "/check_for_file",
            {
                "uuid": str(gh_run.uuid),
                "filename": "ExampleRustDesk",
                "platform": "android",
            },
            headers={"X-RDGEN-Token": "test-internal-token"},
        )
        self.assertEqual(200, response.status_code, response.content)
        self.assertTemplateUsed(response, "failure.html")
        self.assertEqual("prepare_failed", response.context["status"])


class BuildTaskConcurrencyTests(_ResolveSourceShaMockMixin, TransactionTestCase):
    """Issue #30 re-review 1e6504d0 P2-4: 用独立数据库连接验证并发幂等。

    Django TestCase 把每个测试包在一个外层事务里：唯一键冲突后，败者的回查
    可能处于待回滚状态（TransactionManagementError）。TransactionTestCase
    真实提交，且每个线程获得自己的连接——与生产一致。两个携带相同
    build_uuid 的请求：败者的插入撞上胜出者已提交的行，回滚到内层 savepoint
    后回查成功。合计：上传一次、派发一次、一行任务。"""

    BASE_PAYLOAD = {
        "platform": "android",
        "version": "1.4.9",
        "exename": "ExampleRustDesk",
        "appname": "ExampleRustDesk",
        "direction": "both",
        "installation": "installationY",
        "settings": "settingsY",
        "theme": "system",
        "themeDorO": "default",
        "passApproveMode": "password-click",
        "permissionsType": "custom",
        "image_quality": "balanced",
    }

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBRANCH="master",
        GHBEARER="test-token",
        ZIP_PASSWORD="test-zip-password",
        RDGEN_INTERNAL_TOKEN="",
        GITHUB_DISPATCH_TIMEOUT=(1, 2),
        GITHUB_DISPATCH_STALE_SECONDS=300,
    )
    @patch("rdgenerator.views.requests.post")
    @patch("rdgenerator.views._upload_input_blob")
    def test_same_uuid_two_connections_upload_and_dispatch_once(
        self, upload_input_blob, post
    ):
        upload_input_blob.return_value = "a" * 40
        race_uuid = "bcdef321-9876-4abc-def0-123456789abc"
        guard_done = threading.Event()
        commit_done = threading.Event()

        # 派发发生在插入提交之后：派发 mock 释放败者时，胜出者的行已对其
        # 独立连接可见，败者的回查是确定性的。
        dispatch_response = Mock(status_code=200)
        dispatch_response.json.return_value = {"workflow_run_id": 424242}

        def dispatch_side_effect(*args, **kwargs):
            commit_done.set()
            return dispatch_response

        post.side_effect = dispatch_side_effect

        real_filter = GithubRun.objects.filter
        state = {"loser_guard_done": False}
        loser_thread = None
        loser_result = None

        def race_filter(*args, **kwargs):
            queryset = real_filter(*args, **kwargs)
            if (
                loser_thread is not None
                and threading.current_thread() is loser_thread
                and not state["loser_guard_done"]
            ):
                state["loser_guard_done"] = True
                guard_done.set()
                # 压住败者的守卫查询直到胜出者提交：守卫观察到 miss，败者走
                # 插入冲突路径（而非幂等快路径）。
                commit_done.wait(30)
                return queryset.none()
            return queryset

        def loser_request():
            nonlocal loser_result
            from django.test import Client

            payload = dict(self.BASE_PAYLOAD)
            payload["build_uuid"] = race_uuid
            loser_result = Client().post(
                "/generator",
                data=json.dumps(payload),
                content_type="application/json",
            )

        with patch.object(GithubRun.objects, "filter", race_filter):
            loser_thread = threading.Thread(target=loser_request, name="loser")
            loser_thread.start()
            self.assertTrue(guard_done.wait(30), "loser guard never ran")
            # 胜出者（主线程连接）：守卫 miss → 插入（提交）→ 上传 → 派发
            # （释放败者）→ 状态更新。
            payload = dict(self.BASE_PAYLOAD)
            payload["build_uuid"] = race_uuid
            winner_result = self.client.post(
                "/generator",
                data=json.dumps(payload),
                content_type="application/json",
            )
            self.assertEqual(202, winner_result.status_code, winner_result.content)
            loser_thread.join(60)
            self.assertFalse(loser_thread.is_alive())

        # 两请求合计：上传一次、派发一次、一行任务。
        self.assertEqual(1, upload_input_blob.call_count)
        self.assertEqual(1, post.call_count)
        self.assertEqual(1, GithubRun.objects.count())
        run = GithubRun.objects.get(uuid=race_uuid)
        self.assertEqual("in_progress", run.status)
        self.assertEqual(424242, run.github_run_id)
        # 败者协调到胜出者状态——不是 500，也没有重复派发。
        self.assertIsNotNone(loser_result)
        self.assertEqual(202, loser_result.status_code, loser_result.content)
        body = json.loads(loser_result.content)
        self.assertEqual(race_uuid, body["uuid"])
        self.assertIn(body["status"], ("dispatching", "in_progress"))

    @patch(
        "rdgenerator.management.commands.poll_github_artifacts.sync_github_run"
    )
    def test_orphan_dispatch_without_run_id_is_reconciled(self, sync):
        github_run = GithubRun.objects.create(
            uuid="11111111-2222-3333-4444-555555555555",
            status="dispatching",
            platform="windows",
            filename="client",
        )
        GithubRun.objects.filter(pk=github_run.pk).update(
            created_at=timezone.now() - timedelta(minutes=10)
        )
        call_command("poll_github_artifacts", once=True)
        github_run.refresh_from_db()
        self.assertEqual("dispatch_lost", github_run.status)
        self.assertIn("no workflow run ID", github_run.last_error)
        sync.assert_not_called()

    @patch(
        "rdgenerator.management.commands.poll_github_artifacts.sync_github_run"
    )
    def test_recent_dispatching_task_is_left_for_retry(self, sync):
        github_run = GithubRun.objects.create(
            uuid="66666666-7777-8888-9999-aaaaaaaaaaaa",
            status="dispatching",
            platform="windows",
            filename="client",
        )
        call_command("poll_github_artifacts", once=True)
        github_run.refresh_from_db()
        self.assertEqual("dispatching", github_run.status)
        sync.assert_not_called()


class ArtifactStorageTests(SimpleTestCase):
    build_id = "6b5d395f-2478-4ca9-8383-34c0057deab8"

    def test_rejects_unauthorized_upload(self):
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            UPLOAD_TOKEN="test-upload-token",
        ):
            response = self.client.post(
                "/save_custom_client",
                {
                    "uuid": self.build_id,
                    "file": SimpleUploadedFile("client.exe", b"binary"),
                },
            )
        self.assertEqual(401, response.status_code)

    def test_uploads_lists_and_streams_saved_artifact(self):
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            UPLOAD_TOKEN="test-upload-token",
            RDGEN_INTERNAL_TOKEN="test-internal-token",
        ):
            response = self.client.post(
                "/save_custom_client",
                {
                    "uuid": self.build_id,
                    "file": SimpleUploadedFile("client.exe", b"binary"),
                },
                HTTP_AUTHORIZATION="Bearer test-upload-token",
            )
            self.assertEqual(201, response.status_code, response.content)
            saved = Path(artifact_root) / self.build_id / "client.exe"
            self.assertEqual(b"binary", saved.read_bytes())

            listing = self.client.get(
                f"/artifacts?build={self.build_id}",
                HTTP_X_RDGEN_TOKEN="test-internal-token",
            )
            self.assertContains(listing, "client.exe")

            json_listing = self.client.get(
                f"/artifacts?build={self.build_id}&format=json",
                HTTP_X_RDGEN_TOKEN="test-internal-token",
            )
            self.assertEqual(200, json_listing.status_code)
            payload = json_listing.json()
            self.assertEqual("client.exe", payload["builds"][0]["artifacts"][0]["name"])
            self.assertEqual(
                (
                    f"/api/admin/rdgen/download?uuid={self.build_id}"
                    "&filename=client.exe"
                ),
                payload["builds"][0]["artifacts"][0]["download_url"],
            )

            download = self.client.get(
                f"/download?uuid={self.build_id}&filename=client.exe",
                HTTP_X_RDGEN_TOKEN="test-internal-token",
            )
            self.assertEqual(200, download.status_code)
            self.assertEqual(b"binary", b"".join(download.streaming_content))

    def test_rejects_unsafe_artifact_names(self):
        self.assertIsNone(_safe_artifact_name("../client.exe"))
        self.assertIsNone(_safe_artifact_name("client.txt"))

    def test_rejects_image_path_traversal(self):
        with override_settings(RDGEN_INTERNAL_TOKEN="test-internal-token"):
            response = self.client.get(
                "/get_png",
                {
                    "uuid": self.build_id,
                    "filename": "/proc/self/environ",
                },
                HTTP_X_RDGEN_TOKEN="test-internal-token",
            )
        self.assertEqual(400, response.status_code)

    def test_admin_can_delete_a_saved_build_directory(self):
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            RDGEN_INTERNAL_TOKEN="test-internal-token",
        ):
            directory = Path(artifact_root) / self.build_id
            directory.mkdir()
            (directory / "client.exe").write_bytes(b"binary")
            response = self.client.delete(
                f"/delete_artifact_build?uuid={self.build_id}",
                HTTP_X_RDGEN_TOKEN="test-internal-token",
            )
            self.assertEqual(204, response.status_code)
            self.assertFalse(directory.exists())

    def test_rejects_unauthorized_artifact_deletion(self):
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            RDGEN_INTERNAL_TOKEN="test-internal-token",
        ):
            directory = Path(artifact_root) / self.build_id
            directory.mkdir()
            response = self.client.delete(
                f"/delete_artifact_build?uuid={self.build_id}"
            )
            self.assertEqual(401, response.status_code)
            self.assertTrue(directory.exists())

    def test_internal_token_protects_artifact_downloads(self):
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            RDGEN_INTERNAL_TOKEN="test-internal-token",
        ):
            directory = Path(artifact_root) / self.build_id
            directory.mkdir()
            (directory / "client.exe").write_bytes(b"binary")

            denied = self.client.get(
                f"/download?uuid={self.build_id}&filename=client.exe"
            )
            self.assertEqual(403, denied.status_code)

            allowed = self.client.get(
                f"/download?uuid={self.build_id}&filename=client.exe",
                HTTP_X_RDGEN_TOKEN="test-internal-token",
            )
            self.assertEqual(200, allowed.status_code)
            self.assertEqual(b"binary", b"".join(allowed.streaming_content))

    def test_internal_endpoints_fail_closed_without_token(self):
        """Issue #30 finding 29: with RDGEN_INTERNAL_TOKEN unconfigured the
        internal endpoints must reject every request (503) instead of serving
        artifacts — default-deny, never default-allow."""
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            RDGEN_INTERNAL_TOKEN="",
        ):
            directory = Path(artifact_root) / self.build_id
            directory.mkdir()
            (directory / "client.exe").write_bytes(b"binary")
            for path in (
                f"/download?uuid={self.build_id}&filename=client.exe",
                f"/artifacts?build={self.build_id}",
                f"/check_for_file?uuid={self.build_id}&filename=client.exe&platform=windows",
                f"/get_png?uuid={self.build_id}&filename=client.exe",
            ):
                with self.subTest(path=path):
                    response = self.client.get(path)
                    self.assertEqual(503, response.status_code)

    def test_internal_endpoints_reject_wrong_token(self):
        """Issue #30 finding 29: a configured token still rejects wrong or
        missing tokens with 403."""
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            RDGEN_INTERNAL_TOKEN="test-internal-token",
        ):
            directory = Path(artifact_root) / self.build_id
            directory.mkdir()
            (directory / "client.exe").write_bytes(b"binary")
            for headers in ({}, {"HTTP_X_RDGEN_TOKEN": "wrong-token"}):
                with self.subTest(headers=headers):
                    response = self.client.get(
                        f"/download?uuid={self.build_id}&filename=client.exe",
                        **headers,
                    )
                    self.assertEqual(403, response.status_code)


class ArtifactCryptoTests(SimpleTestCase):
    build_id = "6b5d395f-2478-4ca9-8383-34c0057deab8"

    def test_derives_a_distinct_password_for_each_build(self):
        first = derive_artifact_password(TEST_ZIP_PASSWORD, self.build_id)
        second = derive_artifact_password(
            TEST_ZIP_PASSWORD,
            "8ddf9e50-12c5-44fd-8f45-158147beff23",
        )
        self.assertNotEqual(first, second)

    def test_rejects_missing_or_short_master_password(self):
        for password in ("", "short"):
            with self.subTest(password=password):
                with self.assertRaisesRegex(ValueError, "at least 16 characters"):
                    derive_artifact_password(password, self.build_id)

    def test_rejects_invalid_build_uuid(self):
        with self.assertRaisesRegex(ValueError, "valid build UUID"):
            derive_artifact_password(TEST_ZIP_PASSWORD, "not-a-uuid")

    def test_encrypts_and_decrypts_with_the_build_specific_key(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / "client.exe"
            source.write_bytes(b"private client payload")
            encrypted = root / "client.aes.zip"
            output = root / "decrypted"
            names = encrypt_files(
                [source], encrypted, self.build_id, TEST_ZIP_PASSWORD
            )
            self.assertEqual(["client.exe"], names)
            self.assertNotIn(b"private client payload", encrypted.read_bytes())
            decrypted = decrypt_archive(
                encrypted, output, self.build_id, TEST_ZIP_PASSWORD
            )
            self.assertEqual(["client.exe"], decrypted)
            self.assertEqual(
                b"private client payload",
                (output / "client.exe").read_bytes(),
            )
            with self.assertRaisesRegex(ValueError, "Unable to decrypt"):
                decrypt_archive(
                    encrypted,
                    root / "wrong-build",
                    "8ddf9e50-12c5-44fd-8f45-158147beff23",
                    TEST_ZIP_PASSWORD,
                )

    # Issue #30 re-review P2-1: decrypt_archive 的解密输出容量限制。
    def test_decrypt_enforces_per_file_capacity_limit(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / "client.exe"
            source.write_bytes(b"x" * 4096)
            encrypted = root / "client.aes.zip"
            encrypt_files([source], encrypted, self.build_id, TEST_ZIP_PASSWORD)
            with self.assertRaisesRegex(ValueError, "per-file capacity limit"):
                decrypt_archive(
                    encrypted,
                    root / "out",
                    self.build_id,
                    TEST_ZIP_PASSWORD,
                    max_bytes_per_file=1024,
                )

    def test_decrypt_enforces_total_capacity_limit(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            first = root / "a.exe"
            second = root / "b.exe"
            first.write_bytes(b"a" * 2048)
            second.write_bytes(b"b" * 2048)
            encrypted = root / "both.aes.zip"
            encrypt_files([first, second], encrypted, self.build_id, TEST_ZIP_PASSWORD)
            with self.assertRaisesRegex(ValueError, "total capacity limit"):
                decrypt_archive(
                    encrypted,
                    root / "out",
                    self.build_id,
                    TEST_ZIP_PASSWORD,
                    max_total_bytes=3000,
                )

    def test_decrypt_rejects_zip_bomb_compression_ratio(self):
        with TemporaryDirectory() as directory:
            root = Path(directory)
            source = root / "bomb.exe"
            source.write_bytes(b"\x00" * (256 * 1024))  # 高度可压缩载荷
            encrypted = root / "bomb.aes.zip"
            encrypt_files([source], encrypted, self.build_id, TEST_ZIP_PASSWORD)
            with self.assertRaisesRegex(ValueError, "compression-ratio limit"):
                decrypt_archive(
                    encrypted, root / "out", self.build_id, TEST_ZIP_PASSWORD
                )

    def test_rejects_unencrypted_zip_wrapped_as_encrypted_artifact(self):
        inner = io.BytesIO()
        with zipfile.ZipFile(inner, "w") as archive:
            archive.writestr("ExampleRustDesk.exe", b"exe")
            archive.writestr("ExampleRustDesk.msi", b"msi")
        outer = io.BytesIO()
        with zipfile.ZipFile(outer, "w") as archive:
            archive.writestr("rdgen-artifact.aes.zip", inner.getvalue())

        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            ZIP_PASSWORD=TEST_ZIP_PASSWORD,
        ):
            from .github_artifacts import _download_artifacts

            github_run = GithubRun(
                uuid=self.build_id,
                platform="windows",
                filename="ExampleRustDesk",
            )
            with patch("rdgenerator.github_artifacts.requests.get") as get:
                response = Mock()
                response.iter_content.return_value = [outer.getvalue()]
                response.raise_for_status.return_value = None
                get.return_value = response
                with self.assertRaisesRegex(ValueError, "AES-256 encryption"):
                    _download_artifacts(
                        [{"archive_download_url": "https://api.github.test/plain-inner.zip"}],
                        github_run,
                    )

    def test_rejects_plaintext_actions_artifacts(self):
        archive = io.BytesIO()
        with zipfile.ZipFile(archive, "w") as output:
            output.writestr("ExampleRustDesk.exe", b"exe")
            output.writestr("ExampleRustDesk.msi", b"msi")
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root),
            ZIP_PASSWORD=TEST_ZIP_PASSWORD,
        ):
            from .github_artifacts import _download_artifacts

            github_run = GithubRun(
                uuid=self.build_id,
                platform="windows",
                filename="ExampleRustDesk",
            )
            with patch("rdgenerator.github_artifacts.requests.get") as get:
                response = Mock()
                response.iter_content.return_value = [archive.getvalue()]
                response.raise_for_status.return_value = None
                get.return_value = response
                with self.assertRaisesRegex(
                    ValueError,
                    "exactly one encrypted build archive",
                ):
                    _download_artifacts(
                        [{"archive_download_url": "https://api.github.test/plain.zip"}],
                        github_run,
                    )
            self.assertFalse(
                (Path(artifact_root) / self.build_id / COMPLETION_MARKER).exists()
            )


class GitHubInputBlobTests(SimpleTestCase):
    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.views.requests.post")
    def test_uploads_encrypted_input_as_unreferenced_git_blob(self, post):
        response = Mock()
        response.json.return_value = {"sha": "a" * 40}
        response.raise_for_status.return_value = None
        post.return_value = response

        with TemporaryDirectory() as directory:
            path = Path(directory) / "secrets.zip"
            path.write_bytes(b"encrypted")
            self.assertEqual("a" * 40, _upload_input_blob(path))

        request = post.call_args
        self.assertTrue(request.kwargs["json"]["content"])
        self.assertEqual("base64", request.kwargs["json"]["encoding"])
        self.assertNotIn(b"encrypted", str(request.kwargs).encode())


class RecoverDispatchLostCommandTests(TestCase):
    """Issue #30 re-review d2d12332 P1-3: eligibility (only dispatch_lost), run
    ownership (the candidate run must belong to the task's platform workflow),
    and duplicate-claim safety for the dispatch_lost recovery command."""

    @staticmethod
    def _run_and_workflows(workflow_filename, build_uuid=None):
        def request_json(path):
            if path.startswith("/actions/runs/"):
                run = {
                    "id": 999,
                    "workflow_id": 42,
                    "status": "completed",
                    "event": "workflow_dispatch",
                    "display_title": "Custom Client Generator",
                }
                if build_uuid is not None:
                    # Issue #30 re-review 74288a16 P1: the API run object has no
                    # inputs; the build uuid rides in the run-name (display_title).
                    run["display_title"] = f"Custom Client Generator - {build_uuid}"
                return run
            if path.startswith("/actions/workflows"):
                return {
                    "workflows": [
                        {"id": 42, "path": f".github/workflows/{workflow_filename}"}
                    ]
                }
            raise AssertionError(f"unexpected request path: {path}")

        return request_json

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    def test_list_only_shows_dispatch_lost_tasks(self):
        GithubRun.objects.create(uuid="lost-1", status="dispatch_lost", platform="android")
        GithubRun.objects.create(uuid="dispatching-1", status="dispatching", platform="android")
        GithubRun.objects.create(
            uuid="prepare-failed-1", status="prepare_failed", platform="android"
        )
        out = io.StringIO()
        call_command("recover_dispatch_lost", "--list", stdout=out)
        output = out.getvalue()
        self.assertIn("lost-1", output)
        self.assertNotIn("dispatching-1", output)
        self.assertNotIn("prepare-failed-1", output)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_recovers_dispatch_lost_task_with_matching_workflow(self, request_json):
        GithubRun.objects.create(uuid="lost-2", status="dispatch_lost", platform="android")
        request_json.side_effect = self._run_and_workflows(
            "generator-android.yml", build_uuid="lost-2"
        )
        call_command("recover_dispatch_lost", "--uuid", "lost-2", "--run-id", "999")
        task = GithubRun.objects.get(uuid="lost-2")
        self.assertEqual(999, task.github_run_id)
        self.assertEqual("dispatching", task.status)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_refuses_task_that_is_not_lost(self, request_json):
        # A task still dispatching (or prepare_failed) is not lost; recovery must
        # refuse it rather than attach a run to an in-flight/failed task.
        GithubRun.objects.create(
            uuid="dispatching-2", status="dispatching", platform="android"
        )
        request_json.side_effect = self._run_and_workflows("generator-android.yml")
        with self.assertRaises(CommandError):
            call_command(
                "recover_dispatch_lost", "--uuid", "dispatching-2", "--run-id", "999"
            )
        request_json.assert_not_called()

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_refuses_run_from_a_different_platform_workflow(self, request_json):
        GithubRun.objects.create(uuid="lost-3", status="dispatch_lost", platform="android")
        # The run belongs to the linux workflow, but the task platform is android.
        request_json.side_effect = self._run_and_workflows("generator-linux.yml")
        with self.assertRaises(CommandError):
            call_command("recover_dispatch_lost", "--uuid", "lost-3", "--run-id", "999")
        task = GithubRun.objects.get(uuid="lost-3")
        self.assertIsNone(task.github_run_id)
        self.assertEqual("dispatch_lost", task.status)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_duplicate_claim_is_refused(self, request_json):
        GithubRun.objects.create(uuid="lost-4", status="dispatch_lost", platform="android")
        request_json.side_effect = self._run_and_workflows(
            "generator-android.yml", build_uuid="lost-4"
        )
        call_command("recover_dispatch_lost", "--uuid", "lost-4", "--run-id", "999")
        # A second claim must be refused: the task now carries a run ID and is no
        # longer dispatch_lost.
        with self.assertRaises(CommandError):
            call_command("recover_dispatch_lost", "--uuid", "lost-4", "--run-id", "1000")
        task = GithubRun.objects.get(uuid="lost-4")
        self.assertEqual(999, task.github_run_id)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_refuses_run_from_a_different_build_on_the_same_platform(self, request_json):
        # Issue #30 re-review bc961bc6 P1-2: the run's platform workflow matches
        # (android), but its build uuid (the workflow_dispatch "uuid" input)
        # belongs to a DIFFERENT build - recovery must refuse rather than
        # mis-bind a same-platform run from another build to this task.
        GithubRun.objects.create(uuid="lost-5", status="dispatch_lost", platform="android")

        def run_with_other_build_uuid(path):
            if path.startswith("/actions/runs/"):
                return {
                    "id": 999,
                    "workflow_id": 42,
                    "status": "completed",
                    "event": "workflow_dispatch",
                    "display_title": "Custom Client Generator - some-other-build-uuid",
                }
            if path.startswith("/actions/workflows"):
                return {
                    "workflows": [
                        {"id": 42, "path": ".github/workflows/generator-android.yml"}
                    ]
                }
            raise AssertionError(f"unexpected request path: {path}")

        request_json.side_effect = run_with_other_build_uuid
        with self.assertRaises(CommandError):
            call_command("recover_dispatch_lost", "--uuid", "lost-5", "--run-id", "999")
        task = GithubRun.objects.get(uuid="lost-5")
        self.assertIsNone(task.github_run_id)
        self.assertEqual("dispatch_lost", task.status)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_recovers_when_run_build_uuid_matches(self, request_json):
        # Issue #30 re-review bc961bc6 P1-2: a run whose dispatch "uuid" input
        # matches the task passes the build-uuid check and is re-linked.
        GithubRun.objects.create(uuid="lost-6", status="dispatch_lost", platform="android")

        def run_with_matching_uuid(path):
            if path.startswith("/actions/runs/"):
                return {
                    "id": 999,
                    "workflow_id": 42,
                    "status": "completed",
                    "event": "workflow_dispatch",
                    "display_title": "Custom Client Generator - lost-6",
                }
            if path.startswith("/actions/workflows"):
                return {
                    "workflows": [
                        {"id": 42, "path": ".github/workflows/generator-android.yml"}
                    ]
                }
            raise AssertionError(f"unexpected request path: {path}")

        request_json.side_effect = run_with_matching_uuid
        call_command("recover_dispatch_lost", "--uuid", "lost-6", "--run-id", "999")
        task = GithubRun.objects.get(uuid="lost-6")
        self.assertEqual(999, task.github_run_id)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_refuses_run_without_build_uuid(self, request_json):
        # Issue #30 re-review 564f41f3 P1-1: a run with no build_uuid input is
        # NO evidence it belongs to this task - recovery must refuse rather than
        # pass through. The old code read the wrong "uuid" field, so a missing
        # identifier slipped through and could mis-bind a same-platform run.
        GithubRun.objects.create(uuid="lost-7", status="dispatch_lost", platform="android")

        def run_without_build_uuid(path):
            if path.endswith("/artifacts"):
                # Issue #30 re-review 74288a16 P1: no build uuid in the run-name
                # and no matching artifact -> no evidence -> refuse.
                return {"artifacts": []}
            if path.startswith("/actions/runs/"):
                return {
                    "id": 999,
                    "workflow_id": 42,
                    "status": "completed",
                    "event": "workflow_dispatch",
                    "display_title": "Custom Client Generator",
                }
            if path.startswith("/actions/workflows"):
                return {
                    "workflows": [
                        {"id": 42, "path": ".github/workflows/generator-android.yml"}
                    ]
                }
            raise AssertionError(f"unexpected request path: {path}")

        request_json.side_effect = run_without_build_uuid
        with self.assertRaises(CommandError):
            call_command("recover_dispatch_lost", "--uuid", "lost-7", "--run-id", "999")
        task = GithubRun.objects.get(uuid="lost-7")
        self.assertIsNone(task.github_run_id)
        self.assertEqual("dispatch_lost", task.status)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_recovers_historical_run_via_matching_artifact(self, request_json):
        # Issue #30 re-review 74288a16 P1: a historical run (dispatched before the
        # run-name carried the build uuid) has no build uuid in its display_title,
        # but its completed artifacts are named with the exact build uuid. Recovery
        # uses the artifact match as supplementary evidence and re-links.
        GithubRun.objects.create(uuid="lost-9", status="dispatch_lost", platform="android")

        def run_with_matching_artifact(path):
            if path.endswith("/artifacts"):
                return {"artifacts": [{"name": "rdgen-lost-9-android-x86_64"}]}
            if path.startswith("/actions/runs/"):
                return {
                    "id": 999,
                    "workflow_id": 42,
                    "status": "completed",
                    "event": "workflow_dispatch",
                    "display_title": "Custom Client Generator",
                }
            if path.startswith("/actions/workflows"):
                return {
                    "workflows": [
                        {"id": 42, "path": ".github/workflows/generator-android.yml"}
                    ]
                }
            raise AssertionError(f"unexpected request path: {path}")

        request_json.side_effect = run_with_matching_artifact
        call_command("recover_dispatch_lost", "--uuid", "lost-9", "--run-id", "999")
        task = GithubRun.objects.get(uuid="lost-9")
        self.assertEqual(999, task.github_run_id)
        self.assertEqual("dispatching", task.status)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_recovery_refuses_lookalike_artifacts(self, request_json):
        # Issue #30 re-review 04dcf086 P3: the historical-run artifact check must
        # reuse the DOWNLOAD side's exact name boundary. Look-alikes that contain
        # the uuid as a substring but are NOT this build's artifact
        # (backup-<uuid>.txt, rdgen-<uuid>0) or are EXPIRED must NOT be claimed —
        # the run is refused (no evidence), so the task is not mis-linked and
        # stranded in artifact_pending by a download that would never select them.
        GithubRun.objects.create(uuid="lost-10", status="dispatch_lost", platform="android")

        def run_with_lookalikes(path):
            if path.endswith("/artifacts"):
                return {"artifacts": [
                    {"name": "backup-lost-10.txt"},               # substring only
                    {"name": "rdgen-lost-100"},                   # rdgen-<uuid> + extra char
                    {"name": "rdgen-lost-10", "expired": True},   # right name, expired
                ]}
            if path.startswith("/actions/runs/"):
                return {
                    "id": 999,
                    "workflow_id": 42,
                    "status": "completed",
                    "event": "workflow_dispatch",
                    "display_title": "Custom Client Generator",  # historical: no uuid
                }
            if path.startswith("/actions/workflows"):
                return {
                    "workflows": [
                        {"id": 42, "path": ".github/workflows/generator-android.yml"}
                    ]
                }
            raise AssertionError(f"unexpected request path: {path}")

        request_json.side_effect = run_with_lookalikes
        with self.assertRaises(CommandError):
            call_command("recover_dispatch_lost", "--uuid", "lost-10", "--run-id", "999")
        task = GithubRun.objects.get(uuid="lost-10")
        self.assertIsNone(task.github_run_id)
        self.assertEqual("dispatch_lost", task.status)

    @override_settings(GHUSER="AllenMGu", REPONAME="rustdesk-api", GHBEARER="test-token")
    @patch("rdgenerator.management.commands.recover_dispatch_lost._request_json")
    def test_recovery_surfaces_clear_hint_when_run_already_claimed(self, request_json):
        # Issue #30 re-review 564f41f3 P1-1: run IDs are unique. When another
        # task already claimed the candidate run, the re-link must surface a
        # clear operational hint (CommandError) instead of a raw traceback.
        GithubRun.objects.create(uuid="other-task", status="dispatching", github_run_id=999)
        GithubRun.objects.create(uuid="lost-8", status="dispatch_lost", platform="android")

        def run_inputs(path):
            if path.startswith("/actions/runs/"):
                return {
                    "id": 999,
                    "workflow_id": 42,
                    "status": "completed",
                    "event": "workflow_dispatch",
                    "display_title": "Custom Client Generator - lost-8",
                }
            if path.startswith("/actions/workflows"):
                return {
                    "workflows": [
                        {"id": 42, "path": ".github/workflows/generator-android.yml"}
                    ]
                }
            raise AssertionError(f"unexpected request path: {path}")

        request_json.side_effect = run_inputs
        with self.assertRaises(CommandError):
            call_command("recover_dispatch_lost", "--uuid", "lost-8", "--run-id", "999")

    def test_unique_nonempty_github_run_id_is_enforced(self):
        # Issue #30 re-review bc961bc6 P1-2: run attribution - two tasks may not
        # claim the same non-empty github_run_id (concurrent claiming), while
        # many tasks may keep NULL (undispatched / dispatch lost).
        GithubRun.objects.create(uuid="claim-1", status="dispatching", github_run_id=555)
        GithubRun.objects.create(uuid="claim-2", status="dispatch_lost")
        GithubRun.objects.create(uuid="claim-3", status="dispatch_lost")
        with self.assertRaises(IntegrityError):
            with transaction.atomic():
                GithubRun.objects.create(
                    uuid="claim-4", status="dispatching", github_run_id=555
                )

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
        GITHUB_BUILD_TIMEOUT=21600,
        GITHUB_POLL_INTERVAL=10,
    )
    @patch("rdgenerator.management.commands.poll_github_artifacts.sync_github_run")
    def test_poller_does_not_clobber_a_relinked_task(self, sync):
        # A recovered task (run ID recorded, status dispatching) must keep its run
        # ID and not be marked dispatch_lost by a subsequent poll cycle.
        task = GithubRun.objects.create(
            uuid="lost-5",
            status="dispatching",
            platform="android",
            github_run_id=999,
        )
        GithubRun.objects.filter(pk=task.pk).update(
            created_at=timezone.now() - timedelta(minutes=10)
        )
        call_command("poll_github_artifacts", once=True)
        task.refresh_from_db()
        self.assertEqual(999, task.github_run_id)
        self.assertNotEqual("dispatch_lost", task.status)


class GitHubPollingCommandTests(TestCase):
    @override_settings(GITHUB_BUILD_TIMEOUT=600, GITHUB_POLL_INTERVAL=10)
    @patch(
        "rdgenerator.management.commands.poll_github_artifacts.sync_github_run"
    )
    def test_marks_stale_build_as_timed_out_without_polling_github(self, sync):
        github_run = GithubRun.objects.create(
            uuid="8ddf9e50-12c5-44fd-8f45-158147beff23",
            status="in_progress",
            github_run_id=123,
            platform="windows",
            filename="client",
        )
        GithubRun.objects.filter(pk=github_run.pk).update(
            created_at=timezone.now() - timedelta(minutes=11)
        )

        call_command("poll_github_artifacts", once=True)

        github_run.refresh_from_db()
        self.assertEqual("timed_out", github_run.status)
        self.assertIn("polling timeout", github_run.last_error)
        sync.assert_not_called()


@override_settings(ZIP_PASSWORD=TEST_ZIP_PASSWORD)
class GitHubArtifactPollingTests(TestCase):
    build_id = "6b5d395f-2478-4ca9-8383-34c0057deab8"

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts.requests.delete")
    def test_deletes_artifact_through_the_github_api(self, delete):
        response = Mock(status_code=204)
        delete.return_value = response

        _delete_artifact(98765)

        delete.assert_called_once_with(
            "https://api.github.com/repos/AllenMGu/rustdesk-api/actions/artifacts/98765",
            headers={
                "Accept": "application/vnd.github+json",
                "Authorization": "Bearer test-token",
                "X-GitHub-Api-Version": "2026-03-10",
            },
            timeout=30,
        )

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_downloads_matching_run_artifact_to_build_directory(
        self,
        request_json,
        get,
        delete_artifact,
    ):
        archive = io.BytesIO(
            _encrypted_github_artifact(
                {
                    "ExampleRustDesk.exe": b"exe",
                    "ExampleRustDesk.msi": b"msi",
                    "ignored.txt": b"ignored",
                },
                self.build_id,
            )
        )

        response = Mock()
        response.iter_content.return_value = [archive.getvalue()]
        response.raise_for_status.return_value = None
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {
                "artifacts": [
                    {
                        "id": 98763,
                        "name": "bridge-artifact",
                        "expired": False,
                    },
                    {
                        "id": 98764,
                        "name": "topmostwindow-artifacts",
                        "expired": False,
                    },
                    {
                        "id": 98765,
                        "name": f"rdgen-{self.build_id}",
                        "expired": False,
                        "archive_download_url": "https://api.github.test/artifact.zip",
                    }
                ]
            },
        ]

        github_run = GithubRun.objects.create(
            id=1,
            uuid=self.build_id,
            status="in_progress",
            github_run_id=12345,
            platform="windows",
            filename="ExampleRustDesk",
        )
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            self.assertTrue(sync_github_run(github_run))
            destination = Path(artifact_root) / self.build_id
            self.assertEqual(b"exe", (destination / "ExampleRustDesk.exe").read_bytes())
            self.assertEqual(b"msi", (destination / "ExampleRustDesk.msi").read_bytes())
            self.assertFalse((destination / "ignored.txt").exists())

        github_run.refresh_from_db()
        self.assertEqual("success", github_run.status)
        delete_artifact.assert_has_calls(
            [call(98763), call(98764), call(98765)]
        )

    def test_defines_platform_specific_output_sets(self):
        github_run = GithubRun(
            uuid=self.build_id,
            platform="android",
            filename="ExampleRustDesk",
        )
        self.assertEqual(
            {
                "ExampleRustDesk-aarch64.apk",
                "ExampleRustDesk-armv7.apk",
                "ExampleRustDesk-x86_64.apk",
            },
            _required_output_names(github_run),
        )
        self.assertTrue(
            _valid_output_for_run("ExampleRustDesk-aarch64.apk", github_run)
        )
        self.assertFalse(
            _valid_output_for_run("DifferentClient-aarch64.apk", github_run)
        )

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_combines_multiple_android_artifacts(
        self,
        request_json,
        get,
        delete_artifact,
    ):
        responses = []
        artifacts = []
        for index, arch in enumerate(("aarch64", "armv7", "x86_64"), start=1):
            archive = io.BytesIO(
                _encrypted_github_artifact(
                    {f"ExampleRustDesk-{arch}.apk": arch.encode()},
                    self.build_id,
                )
            )
            response = Mock()
            response.iter_content.return_value = [archive.getvalue()]
            response.raise_for_status.return_value = None
            responses.append(response)
            artifacts.append(
                {
                    "id": 99000 + index,
                    "name": f"rdgen-{self.build_id}-android-{arch}",
                    "expired": False,
                    "archive_download_url": f"https://api.github.test/{arch}.zip",
                }
            )

        get.side_effect = responses
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {"artifacts": artifacts},
        ]
        github_run = GithubRun.objects.create(
            uuid=self.build_id,
            status="in_progress",
            github_run_id=12346,
            platform="android",
            filename="ExampleRustDesk",
        )

        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            self.assertTrue(sync_github_run(github_run))
            destination = Path(artifact_root) / self.build_id
            for arch in ("aarch64", "armv7", "x86_64"):
                self.assertEqual(
                    arch.encode(),
                    (destination / f"ExampleRustDesk-{arch}.apk").read_bytes(),
                )

        self.assertEqual(3, get.call_count)
        delete_artifact.assert_has_calls(
            [call(99001), call(99002), call(99003)]
        )

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_retries_cleanup_without_downloading_the_artifact_again(
        self,
        request_json,
        delete_artifact,
    ):
        request_json.return_value = {
            "artifacts": [
                {
                    "id": 98765,
                    "name": f"rdgen-{self.build_id}",
                    "expired": False,
                    "archive_download_url": "https://api.github.test/artifact.zip",
                }
            ]
        }
        github_run = GithubRun.objects.create(
            id=2,
            uuid=self.build_id,
            status="deleting_artifact",
            github_run_id=12345,
            platform="windows-x86",
            filename="ExampleRustDesk",
        )
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            destination = Path(artifact_root) / self.build_id
            destination.mkdir(parents=True)
            (destination / "ExampleRustDesk.exe").write_bytes(b"exe")
            (destination / COMPLETION_MARKER).write_text(
                json.dumps({"files": ["ExampleRustDesk.exe"]}),
                encoding="utf-8",
            )
            self.assertTrue(sync_github_run(github_run))

        github_run.refresh_from_db()
        self.assertEqual("success", github_run.status)
        delete_artifact.assert_called_once_with(98765)
        request_json.assert_called_once_with(
            f"/actions/runs/{github_run.github_run_id}/artifacts?per_page=100"
        )

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_does_not_delete_an_incomplete_windows_artifact(
        self,
        request_json,
        get,
        delete_artifact,
    ):
        archive = io.BytesIO(
            _encrypted_github_artifact(
                {"ExampleRustDesk.exe": b"exe"},
                self.build_id,
            )
        )

        response = Mock()
        response.iter_content.return_value = [archive.getvalue()]
        response.raise_for_status.return_value = None
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {
                "artifacts": [
                    {
                        "id": 98765,
                        "name": f"rdgen-{self.build_id}",
                        "expired": False,
                        "archive_download_url": "https://api.github.test/artifact.zip",
                    }
                ]
            },
        ]

        github_run = GithubRun.objects.create(
            id=3,
            uuid=self.build_id,
            status="in_progress",
            github_run_id=12345,
            platform="windows",
            filename="ExampleRustDesk",
        )
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            with self.assertRaisesRegex(ValueError, "missing ExampleRustDesk.msi"):
                sync_github_run(github_run)
            self.assertFalse(
                (Path(artifact_root) / self.build_id / COMPLETION_MARKER).exists()
            )

        delete_artifact.assert_not_called()

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_does_not_delete_a_corrupt_artifact(
        self,
        request_json,
        get,
        delete_artifact,
    ):
        response = Mock()
        response.iter_content.return_value = [b"not-a-zip"]
        response.raise_for_status.return_value = None
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {
                "artifacts": [
                    {
                        "id": 98765,
                        "name": f"rdgen-{self.build_id}",
                        "expired": False,
                        "archive_download_url": "https://api.github.test/artifact.zip",
                    }
                ]
            },
        ]
        github_run = GithubRun.objects.create(
            uuid=self.build_id,
            status="in_progress",
            github_run_id=12345,
            platform="windows",
            filename="ExampleRustDesk",
        )

        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            with self.assertRaisesRegex(ValueError, "not a valid ZIP archive"):
                sync_github_run(github_run)

        delete_artifact.assert_not_called()

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_does_not_delete_empty_output_files(
        self,
        request_json,
        get,
        delete_artifact,
    ):
        archive = io.BytesIO(
            _encrypted_github_artifact(
                {
                    "ExampleRustDesk.exe": b"",
                    "ExampleRustDesk.msi": b"msi",
                },
                self.build_id,
            )
        )

        response = Mock()
        response.iter_content.return_value = [archive.getvalue()]
        response.raise_for_status.return_value = None
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {
                "artifacts": [
                    {
                        "id": 98765,
                        "name": f"rdgen-{self.build_id}",
                        "expired": False,
                        "archive_download_url": "https://api.github.test/artifact.zip",
                    }
                ]
            },
        ]
        github_run = GithubRun.objects.create(
            uuid=self.build_id,
            status="in_progress",
            github_run_id=12345,
            platform="windows",
            filename="ExampleRustDesk",
        )

        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            with self.assertRaisesRegex(ValueError, "empty output files"):
                sync_github_run(github_run)

        delete_artifact.assert_not_called()


@override_settings(ZIP_PASSWORD=TEST_ZIP_PASSWORD)
class ArtifactCapacityTests(TestCase):
    """Issue #30 finding 28: download/extraction capacity limits, SHA-256
    verification, disk-space guarding, and the local retention policy."""

    build_id = "6b5d395f-2478-4ca9-8383-34c0057deab8"

    def _windows_run(self, uuid_value=None, github_run_id=12345):
        return GithubRun.objects.create(
            uuid=uuid_value or self.build_id,
            status="in_progress",
            github_run_id=github_run_id,
            platform="windows",
            filename="ExampleRustDesk",
        )

    def _artifact_response(self, data, digest=None, name=None):
        artifact = {
            "id": 1,
            "name": name or f"rdgen-{self.build_id}",
            "expired": False,
            "archive_download_url": "https://api.github.test/artifact.zip",
        }
        if digest is not None:
            artifact["digest"] = digest
        response = Mock()
        response.iter_content.return_value = [data]
        response.raise_for_status.return_value = None
        return response, artifact

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts.MAX_ARTIFACT_DOWNLOAD_BYTES", 10)
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_download_size_limit_rejects_oversized_archive(
        self, request_json, get, delete_artifact
    ):
        data = _encrypted_github_artifact(
            {"ExampleRustDesk.exe": b"exe" * 100}, self.build_id
        )
        response, artifact = self._artifact_response(data)
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {"artifacts": [artifact]},
        ]
        github_run = self._windows_run()
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            with self.assertRaisesRegex(ValueError, "capacity limit"):
                sync_github_run(github_run)
            self.assertFalse((Path(artifact_root) / self.build_id).exists())

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts.MAX_EXTRACTED_BYTES_PER_FILE", 2)
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_extraction_limit_rejects_oversized_output(
        self, request_json, get, delete_artifact
    ):
        data = _encrypted_github_artifact(
            {"ExampleRustDesk.exe": b"exe" * 100}, self.build_id
        )
        response, artifact = self._artifact_response(data)
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {"artifacts": [artifact]},
        ]
        github_run = self._windows_run()
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            with self.assertRaisesRegex(ValueError, "per-file capacity limit"):
                sync_github_run(github_run)
            self.assertFalse((Path(artifact_root) / self.build_id).exists())

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts.MAX_COMPRESSION_RATIO", 0.5)
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_compression_ratio_rejects_zip_bomb(
        self, request_json, get, delete_artifact
    ):
        data = _encrypted_github_artifact(
            {"ExampleRustDesk.exe": b"exe" * 100}, self.build_id
        )
        response, artifact = self._artifact_response(data)
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {"artifacts": [artifact]},
        ]
        github_run = self._windows_run()
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            with self.assertRaisesRegex(
                ValueError, "implausible compression ratio"
            ):
                sync_github_run(github_run)

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_digest_verification_accepts_matching_sha256(
        self, request_json, get, delete_artifact
    ):
        data = _encrypted_github_artifact(
            {"ExampleRustDesk.exe": b"exe", "ExampleRustDesk.msi": b"msi"},
            self.build_id,
        )
        digest = "sha256:" + hashlib.sha256(data).hexdigest()
        response, artifact = self._artifact_response(data, digest=digest)
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {"artifacts": [artifact]},
        ]
        github_run = self._windows_run()
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            self.assertTrue(sync_github_run(github_run))
            destination = Path(artifact_root) / self.build_id
            self.assertEqual(b"exe", (destination / "ExampleRustDesk.exe").read_bytes())

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_digest_verification_rejects_mismatch_and_malformed(
        self, request_json, get, delete_artifact
    ):
        cases = [
            ("sha256:" + "0" * 64, "SHA-256 integrity verification"),
            ("not-a-digest", "invalid artifact digest"),
        ]
        for index, (digest, expected) in enumerate(cases):
            # Issue #30 re-review bc961bc6: unify the UUID across the task, the
            # artifact name, and the encrypted archive. A random run uuid made the
            # artifact name (rdgen-<build_id>) mismatch rdgen-<run uuid>, so no
            # artifact matched and digest verification was never reached.
            run_uuid = str(uuid.uuid4())
            data = _encrypted_github_artifact(
                {"ExampleRustDesk.exe": b"exe", "ExampleRustDesk.msi": b"msi"},
                run_uuid,
            )
            with self.subTest(digest=digest):
                response, artifact = self._artifact_response(
                    data, digest=digest, name=f"rdgen-{run_uuid}"
                )
                get.return_value = response
                request_json.side_effect = [
                    {"status": "completed", "conclusion": "success"},
                    {"artifacts": [artifact]},
                ]
                github_run = self._windows_run(uuid_value=run_uuid, github_run_id=900000 + index)
                with TemporaryDirectory() as artifact_root, override_settings(
                    ARTIFACT_ROOT=Path(artifact_root)
                ):
                    with self.assertRaisesRegex(ValueError, expected):
                        sync_github_run(github_run)
                    self.assertFalse(
                        (Path(artifact_root) / github_run.uuid).exists()
                    )

    @override_settings(
        GHUSER="AllenMGu",
        REPONAME="rustdesk-api",
        GHBEARER="test-token",
    )
    @patch("rdgenerator.github_artifacts.MIN_FREE_DISK_BYTES", 10**15)
    @patch("rdgenerator.github_artifacts._delete_artifact")
    @patch("rdgenerator.github_artifacts.requests.get")
    @patch("rdgenerator.github_artifacts._request_json")
    def test_insufficient_disk_space_refuses_download(
        self, request_json, get, delete_artifact
    ):
        archive = io.BytesIO()
        with zipfile.ZipFile(archive, "w") as output:
            output.writestr("ExampleRustDesk.exe", b"exe")
        response, artifact = self._artifact_response(archive.getvalue())
        get.return_value = response
        request_json.side_effect = [
            {"status": "completed", "conclusion": "success"},
            {"artifacts": [artifact]},
        ]
        github_run = self._windows_run()
        with TemporaryDirectory() as artifact_root, override_settings(
            ARTIFACT_ROOT=Path(artifact_root)
        ):
            with self.assertRaisesRegex(ValueError, "insufficient disk space"):
                sync_github_run(github_run)
        get.assert_not_called()

    def test_prune_old_artifacts_retention(self):
        day = 24 * 3600
        with TemporaryDirectory() as artifact_root:
            root = Path(artifact_root)
            now = time.time()
            old_one = root / "old-one"
            old_two = root / "old-two"
            recent = root / "recent"
            staging = root / ".hidden.download"
            for directory in (old_one, old_two, recent, staging):
                directory.mkdir()
            (old_one / "file").write_text("x", encoding="utf-8")
            os.utime(old_one, (now - 40 * day, now - 40 * day))
            os.utime(old_two, (now - 40 * day, now - 40 * day))
            link = root / "link"
            try:
                link.symlink_to(old_one)
            except (OSError, NotImplementedError):
                link = None

            deleted = prune_old_artifacts(
                root=root, max_age_seconds=30 * day, keep_latest=0
            )
            self.assertEqual(sorted(["old-one", "old-two"]), sorted(deleted))
            self.assertFalse(old_one.exists())
            self.assertFalse(old_two.exists())
            self.assertTrue(recent.exists())
            self.assertTrue(staging.exists())
            if link is not None:
                self.assertTrue(link.is_symlink())

    def test_prune_keeps_newest_even_when_old(self):
        day = 24 * 3600
        with TemporaryDirectory() as artifact_root:
            root = Path(artifact_root)
            now = time.time()
            old_a = root / "old-a"
            old_b = root / "old-b"
            for directory in (old_a, old_b):
                directory.mkdir()
            os.utime(old_a, (now - 40 * day, now - 40 * day))
            os.utime(old_b, (now - 40 * day, now - 40 * day))
            deleted = prune_old_artifacts(
                root=root, max_age_seconds=30 * day, keep_latest=1
            )
            self.assertEqual(1, len(deleted))
            self.assertTrue(old_a.exists() or old_b.exists())
