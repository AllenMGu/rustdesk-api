"""Patch helper for src/common.rs (Issue #30 finding 34).

Removes the custom-config signature-verification block and renames the
custom config file references (custom.txt -> custom_.txt).

Every expected match is verified: a missing file, a missing or ambiguous
anchor, or a missing rename aborts with a non-zero exit code so the build
fails immediately instead of silently shipping an unpatched or partially
patched source tree. Post-modification assertions re-read the result to
confirm the changes actually landed.
"""
import sys

FILE_PATH = "src/common.rs"
START_PHRASE = 'const KEY: &str = "5Qbwsde3unUcJBtrx9ZkvUmwFNoExHzpryHuPUdqlWM=";'
LINES_TO_REMOVE_AFTER_START = 8
OLD_CONFIG_NAME = "custom.txt"
NEW_CONFIG_NAME = "custom_.txt"

# Issue #30 re-review 3d77c1f8 #34: the fixed line count alone cannot detect an
# upstream edit that changed the block's CONTENT while keeping the anchor and
# line count plausible. Verify the key signatures of the custom-config
# verification block so an altered upstream aborts for manual review instead of
# silently removing the wrong lines.
EXPECTED_BLOCK_SIGNATURES = (
    "get_rs_pk(KEY)",
    "sign::verify(&data, &pk)",
    "Failed to parse public key of custom client",
    "Failed to dec custom client config",
)


def fail(message):
    print(f"::error::allowCustom.py: {message}", file=sys.stderr)
    sys.exit(1)


def main():
    try:
        with open(FILE_PATH, "r", encoding="utf-8") as f:
            lines = f.readlines()
    except OSError as exc:
        fail(f"cannot read {FILE_PATH}: {exc}")

    # 1. The anchor line must match exactly once (explicit match count).
    anchor = START_PHRASE.strip()
    matches = [i for i, line in enumerate(lines) if line.strip().startswith(anchor)]
    if not matches:
        fail(
            "anchor not found in "
            f"{FILE_PATH}; the upstream source changed and this patch is stale: {anchor!r}"
        )
    if len(matches) > 1:
        fail(f"anchor matched {len(matches)} lines in {FILE_PATH}; expected exactly 1")
    start = matches[0]

    # 2. Remove the anchor line plus the fixed number of following lines.
    total_to_remove = 1 + LINES_TO_REMOVE_AFTER_START
    if len(lines) < start + total_to_remove:
        fail(
            f"not enough lines after the anchor in {FILE_PATH}: "
            f"{len(lines) - start} available, {total_to_remove} required"
        )

    # 2b. Verify the block content matches the expected upstream context
    #     (per-segment check), not just the anchor and line count.
    block = "".join(lines[start:start + total_to_remove])
    missing = [sig for sig in EXPECTED_BLOCK_SIGNATURES if sig not in block]
    if missing:
        fail(
            "upstream context changed: the block after the anchor no longer "
            "matches the expected custom-config verification signatures "
            f"(missing: {missing}); aborting so the patch is reviewed manually "
            "instead of removing the wrong lines"
        )
    kept = lines[:start] + lines[start + total_to_remove:]

    # 3. Rename custom config references; the count must be explicit and
    #    non-zero, otherwise the feature this patch enables is gone upstream.
    renamed = 0
    for i, line in enumerate(kept):
        if OLD_CONFIG_NAME in line:
            renamed += line.count(OLD_CONFIG_NAME)
            kept[i] = line.replace(OLD_CONFIG_NAME, NEW_CONFIG_NAME)
    if renamed == 0:
        fail(
            f"no {OLD_CONFIG_NAME!r} references found to rename in {FILE_PATH}; "
            "the upstream source changed"
        )

    # 4. Post-modification assertions: re-verify the result before writing.
    content = "".join(kept)
    if anchor in content:
        fail("post-check failed: the verification anchor still appears in the file")
    if OLD_CONFIG_NAME in content:
        fail("post-check failed: stale custom.txt references remain")
    if len(kept) != len(lines) - total_to_remove:
        fail("post-check failed: unexpected line count after block removal")

    try:
        with open(FILE_PATH, "w", encoding="utf-8") as f:
            f.writelines(kept)
    except OSError as exc:
        fail(f"cannot write {FILE_PATH}: {exc}")

    print(
        f"allowCustom.py: removed the {total_to_remove}-line verification block from "
        f"{FILE_PATH} and renamed {renamed} custom config reference(s)"
    )


if __name__ == "__main__":
    main()
