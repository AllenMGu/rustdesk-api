from django.db import migrations, models


class Migration(migrations.Migration):
    """Issue #30 re-review d2d12332 P2-5: add GithubRun.recovered_at so the
    dispatch_lost recovery command can record when a task was re-linked, and the
    poller can measure the build timeout from the recovery (a bounded window)
    instead of the original created_at."""

    dependencies = [
        ("rdgenerator", "0003_githubrun_tracking_fields"),
    ]

    operations = [
        migrations.AddField(
            model_name="githubrun",
            name="recovered_at",
            field=models.DateTimeField(blank=True, null=True),
        ),
    ]