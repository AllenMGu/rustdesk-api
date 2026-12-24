import time

import requests
from django.conf import settings
from django.core.management.base import BaseCommand
from django.utils import timezone

from rdgenerator.github_artifacts import (
    TERMINAL_FAILURES,
    prune_old_artifacts,
    sync_github_run,
)
from rdgenerator.models import GithubRun


class Command(BaseCommand):
    help = "Poll GitHub Actions and download completed EXE/MSI artifacts."

    def add_arguments(self, parser):
        parser.add_argument(
            "--once",
            action="store_true",
            help="Poll all active builds once and exit.",
        )

    def handle(self, *args, **options):
        interval = max(10, int(settings.GITHUB_POLL_INTERVAL))
        terminal = TERMINAL_FAILURES | {
            "success",
            "dispatch_failed",
            "dispatch_lost",
            # Issue #30 re-review P1-1: preparation failures are terminal too.
            "prepare_failed",
        }
        while True:
            active_runs = GithubRun.objects.exclude(status__in=terminal)
            for github_run in active_runs.iterator():
                # Issue #30 finding 27: orphan recovery. A task that never
                # recorded a workflow run ID (crash during dispatch) cannot be
                # reconciled against GitHub; after the dispatch window it moves
                # to a terminal state instead of being polled forever.
                if not github_run.github_run_id:
                    age = timezone.now() - github_run.created_at
                    if age.total_seconds() > settings.GITHUB_DISPATCH_STALE_SECONDS:
                        # Issue #30 re-review d2d12332 P1-3: mark lost with a
                        # conditional update — only if the run ID is STILL empty.
                        # A concurrent recovery that just re-linked a run must
                        # not be overwritten back to dispatch_lost.
                        # Issue #30 re-review 564f41f3 P2-3: also restrict the write-back to the
                        # state this snapshot read (github_run.status), so a stale poll cannot
                        # revert a state a concurrent dispatch just wrote (dispatching ->
                        # dispatch_failed must not become dispatch_lost). The updated-row count is
                        # checked: 0 means the row changed concurrently, so this snapshot is stale.
                        updated = GithubRun.objects.filter(
                            pk=github_run.pk,
                            github_run_id__isnull=True,
                            status=github_run.status,
                        ).update(
                            status="dispatch_lost",
                            last_error=(
                                "Dispatch attempt lost: no workflow run ID was "
                                "recorded"
                            ),
                            updated_at=timezone.now(),
                        )
                        if updated == 0:
                            # State changed concurrently (a dispatch wrote a newer status or a
                            # recovery re-linked it); this stale snapshot must not overwrite it.
                            self.stdout.write(
                                self.style.WARNING(
                                    "poll: stale dispatch-lost write skipped "
                                    "(task state changed concurrently)"
                                )
                            )
                    continue
                # Issue #30 re-review d2d12332 P2-5: measure the build timeout
                # from the recovery time when the task was re-linked. A recovered
                # task keeps its original created_at for records, but gets a
                # bounded window from the recovery instead of timing out
                # immediately on its age (which previously left 0 remote syncs).
                timeout_baseline = github_run.recovered_at or github_run.created_at
                age = timezone.now() - timeout_baseline
                if age.total_seconds() > settings.GITHUB_BUILD_TIMEOUT:
                    # Issue #30 re-review bc961bc6 P2-4: conditional write-back -
                    # only mark timed_out while the task is STILL in the state the
                    # poller read (github_run.status), so a stale snapshot cannot
                    # overwrite a result that changed concurrently (completed,
                    # failed, or re-linked). The orphan-recovery write-back above
                    # is likewise guarded by github_run_id__isnull=True.
                    timeout_message = (
                        "Build exceeded the configured GitHub polling timeout"
                    )
                    if GithubRun.objects.filter(
                        pk=github_run.pk, status=github_run.status
                    ).update(
                        status="timed_out",
                        last_error=timeout_message,
                        updated_at=timezone.now(),
                    ):
                        github_run.status = "timed_out"
                        github_run.last_error = timeout_message
                    continue
                try:
                    sync_github_run(github_run)
                    if github_run.last_error or github_run.poll_failures:
                        github_run.last_error = ""
                        github_run.poll_failures = 0
                        github_run.save(
                            update_fields=[
                                "last_error",
                                "poll_failures",
                                "updated_at",
                            ]
                        )
                except (OSError, ValueError, requests.RequestException) as exc:
                    github_run.poll_failures += 1
                    github_run.last_error = str(exc)[:2000]
                    github_run.save(
                        update_fields=[
                            "poll_failures",
                            "last_error",
                            "updated_at",
                        ]
                    )
                    self.stderr.write(
                        f"rdgen poll failed for {github_run.uuid}: {exc}"
                    )
            # Issue #30 finding 28: local retention policy — prune old
            # artifact directories after every polling cycle so build outputs
            # are not kept indefinitely.
            try:
                prune_old_artifacts()
            except OSError as exc:
                self.stderr.write(f"artifact pruning failed: {exc}")
            if options["once"]:
                return
            time.sleep(interval)
