"""Issue #30 re-review 3d77c1f8 #27: manual recovery (reconciliation) for builds
whose workflow run ID was never recorded — e.g. a crash between dispatching the
GitHub workflow and persisting the returned run ID. The poller moves such tasks
to the terminal ``dispatch_lost`` state and stops polling them, but the remote
GitHub run may still exist and produce artifacts. This command lets an operator
reconcile those tasks: list the ones eligible for recovery, verify a candidate
run against GitHub, and re-link a task to its run ID so polling resumes (and a
completed run's artifacts are downloaded on the next poll cycle).

Usage:
    python manage.py recover_dispatch_lost --list
    python manage.py recover_dispatch_lost --uuid <task-uuid> --run-id <github-run-id>
"""
import requests
from django.core.management.base import BaseCommand, CommandError

from rdgenerator.github_artifacts import _request_json
from rdgenerator.models import GithubRun

# A re-linked task is set to this non-terminal status so the poller picks it up
# again and sync_github_run advances it to the run's real status.
RECOVERED_STATUS = "dispatching"


class Command(BaseCommand):
    help = "List or recover dispatch_lost builds (manual reconciliation, Issue #30 #27)."

    def add_arguments(self, parser):
        parser.add_argument(
            "--list",
            action="store_true",
            help="List tasks eligible for recovery (no run ID recorded) and exit.",
        )
        parser.add_argument("--uuid", help="Task UUID to re-link.")
        parser.add_argument(
            "--run-id", type=int, help="GitHub workflow run ID to link to the task."
        )

    def handle(self, *args, **options):
        if options.get("list"):
            # Every task without a recorded run ID is a recovery candidate (this
            # includes the poller's `dispatch_lost` tasks and any still inside
            # the dispatch window whose ID was never persisted).
            eligible = GithubRun.objects.filter(
                github_run_id__isnull=True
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
        # Verify the candidate run exists in the build repo before linking, so an
        # operator typo does not attach the task to an unrelated or nonexistent
        # run. The poller will advance the status from here.
        try:
            run = _request_json(f"/actions/runs/{run_id}")
        except (requests.RequestException, ValueError) as exc:
            raise CommandError(f"could not verify run {run_id} on GitHub: {exc}")
        task.github_run_id = run_id
        task.status = RECOVERED_STATUS
        task.last_error = ""
        task.save(
            update_fields=["github_run_id", "status", "last_error", "updated_at"]
        )
        self.stdout.write(
            self.style.SUCCESS(
                f"re-linked {uuid} to run {run_id} "
                f"(github status={run.get('status')!r}); polling will resume"
            )
        )