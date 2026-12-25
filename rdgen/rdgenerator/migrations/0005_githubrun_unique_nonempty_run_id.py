from django.db import migrations, models


def check_no_duplicate_run_ids(apps, schema_editor):
    """Issue #30 re-review 74288a16: before adding the unique constraint, verify
    no two tasks share the same non-null github_run_id. If duplicates exist the
    constraint cannot be added; report the conflicting tasks and fail clearly
    instead of auto-deleting data or crashing with a raw database error. The ORM
    query keeps this portable across SQLite / MySQL / PostgreSQL."""
    from django.db.models import Count

    GithubRun = apps.get_model("rdgenerator", "GithubRun")
    duplicates = (
        GithubRun.objects.exclude(github_run_id__isnull=True)
        .values("github_run_id")
        .annotate(n=Count("id"))
        .filter(n__gt=1)
    )
    if not duplicates:
        return
    details = []
    for dup in duplicates:
        run_id = dup["github_run_id"]
        uuids = list(
            GithubRun.objects.filter(github_run_id=run_id).values_list("uuid", flat=True)
        )
        details.append(
            "github_run_id=%r is claimed by %d tasks %s" % (run_id, len(uuids), uuids)
        )
    raise RuntimeError(
        "refusing to add the unique github_run_id constraint: duplicate non-null "
        "run IDs exist (conflicting tasks are listed, NOT auto-deleted; resolve "
        "them first): " + "; ".join(details)
    )


class Migration(migrations.Migration):
    """Issue #30 re-review bc961bc6 P1-2: enforce build-run attribution — a
    non-empty github_run_id must be unique, so two GithubRun tasks can never
    claim the same GitHub workflow run. NULL (not yet dispatched / dispatch
    lost) stays exempt: SQL unique indexes allow multiple NULLs, so the many
    undispatched/lost tasks are unaffected.

    Issue #30 re-review 74288a16: pre-check for duplicate run IDs BEFORE adding
    the constraint, so pre-existing conflicts are reported clearly (and are NOT
    auto-deleted) instead of failing with a raw database error mid-migration."""

    dependencies = [
        ("rdgenerator", "0004_githubrun_recovered_at"),
    ]

    operations = [
        migrations.RunPython(check_no_duplicate_run_ids, migrations.RunPython.noop),
        migrations.AddConstraint(
            model_name="githubrun",
            constraint=models.UniqueConstraint(
                fields=["github_run_id"],
                name="githubrun_unique_nonempty_run_id",
            ),
        ),
    ]