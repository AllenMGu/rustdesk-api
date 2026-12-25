"""Issue #30 re-review 3d77c1f8 #27: manual recovery (reconciliation) for builds
whose workflow run ID was never recorded — e.g. a crash between dispatching the
GitHub workflow and persisting the returned run ID. The poller moves such tasks
to the terminal ``dispatch_lost`` state and stops polling them, but the remote
GitHub run may still exist and produce artifacts. This command lets an operator
reconcile those tasks: list the ones eligible for recovery, verify a candidate
run against GitHub, and re-link a task to its run ID so polling resumes (and a
completed run's artifacts are downloaded on the next poll cycle).

Issue #30 re-review d2d12332 P1-3: eligibility is narrowed to tasks the poller
actually marked ``dispatch_lost`` — never to still-dispatching or prepare_failed
tasks — the candidate run must belong to the task's platform workflow (not just
exist in the repo), and the re-link is a conditional update so a concurrent
recovery or poll can neither be overwritten nor double-claim the task.

Usage:
    python manage.py recover_dispatch_lost --list
    python manage.py recover_dispatch_lost --uuid <task-uuid> --run-id <github-run-id>
"""
import requests
from django.core.management.base import BaseCommand, CommandError
from django.db import IntegrityError
from django.utils import timezone

from rdgenerator.github_artifacts import _request_json
from rdgenerator.models import GithubRun
from rdgenerator.views import _workflow_file

# A re-linked task is set to this non-terminal status so the poller picks it up
# again and sync_github_run advances it to the run's real status.
RECOVERED_STATUS = "dispatching"


def _verify_run_workflow(run, expected_workflow):
    """Issue #30 re-review d2d12332 P1-3: confirm the candidate run belongs to
    the task's platform workflow, not another workflow in the same repo. Raises
    CommandError when the run's workflow cannot be resolved or does not match,
    so an operator typo or a cross-workflow run ID is never attached."""
    run_workflow_id = run.get("workflow_id")
    if not isinstance(run_workflow_id, int):
        raise CommandError(
            f"run {run.get('id')!r} has no usable workflow_id; refusing to re-link"
        )
    try:
        workflows = _request_json("/actions/workflows?per_page=100")
    except (requests.RequestException, ValueError) as exc:
        raise CommandError(f"could not list repo workflows: {exc}")
    for workflow in workflows.get("workflows", []):
        if workflow.get("id") != run_workflow_id:
            continue
        path = str(workflow.get("path", ""))
        actual = path.rsplit("/", 1)[-1] if "/" in path else path
        if actual != expected_workflow:
            raise CommandError(
                f"run {run.get('id')} belongs to workflow {actual!r}, but the task "
                f"platform expects {expected_workflow!r}; refusing to re-link"
            )
        return
    raise CommandError(
        f"run {run.get('id')} workflow_id {run_workflow_id} is not a workflow of "
        "this repository; refusing to re-link"
    )


class Command(BaseCommand):
    help = "List or recover dispatch_lost builds (manual reconciliation, Issue #30 #27)."

    def add_arguments(self, parser):
        parser.add_argument(
            "--list",
            action="store_true",
            help="List tasks eligible for recovery (marked dispatch_lost) and exit.",
        )
        parser.add_argument("--uuid", help="Task UUID to re-link.")
        parser.add_argument(
            "--run-id", type=int, help="GitHub workflow run ID to link to the task."
        )

    def _run_has_build_artifact(self, run_id, uuid):
        # Issue #30 re-review 74288a16 P1: historical runs (dispatched before
        # the run-name carried the build uuid) are verified via their artifacts.
        # Issue #30 re-review 04dcf086 P3: reuse the DOWNLOAD side's exact name
        # boundary (github_artifacts.sync_github_run) — an artifact named
        # `rdgen-<uuid>` or `rdgen-<uuid>-<suffix>`, and not expired. A loose
        # UUID substring would claim look-alikes (e.g. `backup-<uuid>.txt`,
        # `rdgen-<uuid>0`) that the download side never selects, stranding the
        # task in artifact_pending. A missing/unreadable artifact list is no
        # evidence.
        try:
            data = _request_json(f"/actions/runs/{run_id}/artifacts")
        except (requests.RequestException, ValueError):
            return False
        artifacts = data.get("artifacts") if isinstance(data, dict) else None
        if not isinstance(artifacts, list):
            return False
        expected_name = f"rdgen-{uuid}"
        for art in artifacts:
            if not isinstance(art, dict):
                continue
            if art.get("expired"):
                continue
            name = str(art.get("name") or "")
            if name == expected_name or name.startswith(f"{expected_name}-"):
                return True
        return False

    def handle(self, *args, **options):
        if options.get("list"):
            # Issue #30 re-review d2d12332 P1-3: only tasks the poller has moved
            # to the terminal `dispatch_lost` state are recovery candidates. A
            # task still `dispatching` (inside the dispatch window) or
            # `prepare_failed` (a different terminal state) is NOT lost, and
            # re-linking it could attach a run to a task that is not lost.
            eligible = GithubRun.objects.filter(
                status="dispatch_lost"
            ).order_by("created_at")
            if not eligible.exists():
                self.stdout.write("no tasks eligible for recovery")
                return
            self.stdout.write(f"{eligible.count()} task(s) eligible for recovery:")
            for task in eligible.iterator():
                self.stdout.write(
                    f"  uuid={task.uuid} status={task.status} platform={task.platform} "
                    f"created={task.created_at.isoformat()}"
                )
            self.stdout.write(
                "Recover one with: recover_dispatch_lost --uuid <uuid> --run-id <run-id>"
            )
            return

        uuid = options.get("uuid")
        run_id = options.get("run_id")
        if not uuid or not run_id:
            raise CommandError("provide --uuid and --run-id, or --list")
        try:
            task = GithubRun.objects.get(uuid=uuid)
        except GithubRun.DoesNotExist:
            raise CommandError(f"no task with uuid {uuid!r}")
        if task.github_run_id:
            raise CommandError(
                f"task {uuid} already has a run ID ({task.github_run_id}); "
                "refusing to re-link"
            )
        # Issue #30 re-review d2d12332 P1-3: only genuinely lost tasks.
        if task.status != "dispatch_lost":
            raise CommandError(
                f"task {uuid} has status {task.status!r}, not 'dispatch_lost'; "
                "only tasks the poller marked lost are eligible for recovery"
            )
        # Verify the candidate run exists in the build repo AND belongs to the
        # task's platform workflow, so neither an operator typo nor a run from
        # another workflow in the same repo is attached to the task.
        try:
            run = _request_json(f"/actions/runs/{run_id}")
        except (requests.RequestException, ValueError) as exc:
            raise CommandError(f"could not verify run {run_id} on GitHub: {exc}")
        _verify_run_workflow(run, _workflow_file(task.platform))
        # Issue #30 re-review 74288a16 P1: the GitHub API workflow-run object does
        # NOT expose the workflow_dispatch inputs (verified against real runs), so
        # inputs.build_uuid is unavailable and the old check refused every real run.
        # Verify build attribution from evidence the API DOES return: the run's
        # display_title (the generator workflows now carry the build uuid in their
        # run-name in a fixed '<name> - <uuid>' format) and, for historical runs
        # dispatched before that change, the run's artifacts (named with the build
        # uuid). Reject when neither carries this task's uuid, so a same-platform
        # run from another build is still refused.
        if str(run.get("event") or "") != "workflow_dispatch":
            raise CommandError(
                f"run {run_id} is not a workflow_dispatch run; refusing to re-link"
            )
        task_uuid = str(task.uuid).strip().lower()
        display_title = str(run.get("display_title") or "")
        title_parts = display_title.rsplit(" - ", 1)
        title_uuid = title_parts[-1].strip().lower() if len(title_parts) == 2 else ""
        if title_uuid and title_uuid != task_uuid:
            raise CommandError(
                f"run {run_id} belongs to build {title_parts[-1].strip()!r} (its "
                f"run-name display_title), but this task's uuid is {task.uuid!r}; "
                "refusing to re-link (same-platform mis-binding)"
            )
        build_verified = bool(title_uuid) and title_uuid == task_uuid
        if not build_verified:
            # No build uuid in the run-name (a historical run): fall back to the
            # run's artifacts, which are named with the exact build uuid.
            build_verified = self._run_has_build_artifact(run_id, task.uuid)
        if not build_verified:
            raise CommandError(
                f"run {run_id} carries no evidence of build {task.uuid!r} (no "
                "matching run-name display_title or build artifact); refusing to "
                "re-link (possible same-platform mis-binding)"
            )
        # Issue #30 re-review d2d12332 P1-3: conditional update — re-link only
        # while the task is still dispatch_lost with no run ID, so a concurrent
        # recovery or poll can neither overwrite this link nor claim the task
        # twice.
        try:
            updated = GithubRun.objects.filter(
                uuid=uuid, status="dispatch_lost", github_run_id__isnull=True
            ).update(
                github_run_id=run_id,
                status=RECOVERED_STATUS,
                last_error="",
                # Issue #30 re-review d2d12332 P2-5: record the recovery time so
                # the poller gives this task a bounded window from now instead of
                # timing it out immediately on its (old) created_at.
                recovered_at=timezone.now(),
                updated_at=timezone.now(),
            )
        except IntegrityError:
            # Issue #30 re-review 564f41f3 P1-1: run IDs are unique, so this
            # means another task already claimed it. Turn the constraint
            # violation into an actionable hint instead of a raw traceback.
            raise CommandError(
                f"run {run_id} is already linked to another task (run IDs must "
                "be unique); reload both tasks and verify by hand before "
                "re-linking"
            )
        if updated == 0:
            raise CommandError(
                f"task {uuid} was claimed or changed concurrently; reload it and "
                "retry only if it is still lost"
            )
        self.stdout.write(
            self.style.SUCCESS(
                f"re-linked {uuid} to run {run_id} "
                f"(github status={run.get('status')!r}); polling will resume"
            )
        )