from django.db import migrations, models


class Migration(migrations.Migration):
    """Issue #30 re-review bc961bc6 P1-2: enforce build-run attribution — a
    non-empty github_run_id must be unique, so two GithubRun tasks can never
    claim the same GitHub workflow run. NULL (not yet dispatched / dispatch
    lost) stays exempt: SQL unique indexes allow multiple NULLs, so the many
    undispatched/lost tasks are unaffected."""

    dependencies = [
        ("rdgenerator", "0004_githubrun_recovered_at"),
    ]

    operations = [
        migrations.AddConstraint(
            model_name="githubrun",
            constraint=models.UniqueConstraint(
                fields=["github_run_id"],
                name="githubrun_unique_nonempty_run_id",
            ),
        ),
    ]