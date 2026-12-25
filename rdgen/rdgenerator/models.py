from django.db import models


class GithubRun(models.Model):
    id = models.AutoField(verbose_name="ID", primary_key=True)
    uuid = models.CharField(verbose_name="uuid", max_length=100, unique=True)
    status = models.CharField(verbose_name="status", max_length=100)
    github_run_id = models.BigIntegerField(null=True, blank=True)
    platform = models.CharField(max_length=32, default="windows")
    filename = models.CharField(max_length=255, default="rustdesk")
    created_at = models.DateTimeField(auto_now_add=True)
    updated_at = models.DateTimeField(auto_now=True)
    poll_failures = models.PositiveIntegerField(default=0)
    last_error = models.TextField(blank=True, default="")
    # Issue #30 re-review d2d12332 P2-5: when the dispatch_lost recovery
    # command re-links a task to its workflow run, record the recovery time so
    # the poller measures the build timeout from the recovery (a bounded window)
    # instead of the original created_at (which would time the task out
    # immediately). The original created_at is preserved for records.
    recovered_at = models.DateTimeField(null=True, blank=True)

    class Meta:
        # Issue #30 re-review bc961bc6 P1-2: a non-empty github_run_id must be
        # unique so two tasks can never claim the same GitHub workflow run (run
        # attribution). NULL (not yet dispatched / dispatch lost) is exempt — SQL
        # unique indexes allow multiple NULLs, so undispatched tasks are unaffected.
        constraints = [
            models.UniqueConstraint(
                fields=["github_run_id"],
                name="githubrun_unique_nonempty_run_id",
            ),
        ]
