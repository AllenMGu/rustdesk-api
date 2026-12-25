"""Standalone verification for .github/patches/allowCustom.py
(Issue #30 re-review d2d12332 #34).

The patch must (a) apply cleanly to the EXPECTED upstream src/common.rs — the
"normal build of the supported version" — and (b) MUST abort with a non-zero
exit when the block after the anchor no longer matches the expected signatures
("upstream context drift"), instead of removing the wrong lines. This script
exercises both paths against throwaway fixtures and is the code-level record the
re-review asked for; it needs no Django/Go runtime.

Run directly:
    python3 .github/patches/allowCustom_test.py
"""
import os
import subprocess
import sys
import tempfile

HERE = os.path.dirname(os.path.abspath(__file__))
ALLOW_CUSTOM = os.path.join(HERE, "allowCustom.py")

ANCHOR = 'const KEY: &str = "5Qbwsde3unUcJBtrx9ZkvUmwFNoExHzpryHuPUdqlWM=";'

# Expected upstream layout: the anchor line, then exactly LINES_TO_REMOVE_AFTER_START
# (8) lines carrying every EXPECTED_BLOCK_SIGNATURES, then a custom.txt reference
# for the rename step.
EXPECTED_COMMON_RS = "\n".join([
    ANCHOR,
    "    let pk = get_rs_pk(KEY);",
    "    if !sign::verify(&data, &pk) {",
    '        println!("Failed to parse public key of custom client");',
    "        return Ok(false);",
    "    }",
    '    println!("Failed to dec custom client config");',
    "    let _ = &data;",
    "    let _ = &pk;",
    'fn read_config() -> String { std::fs::read_to_string("custom.txt").unwrap() }',
    "",
]) + "\n"

# Same anchor and line count, but the block CONTENT drifted (every expected
# signature is gone) — the case the fixed line count alone cannot catch.
DRIFTED_COMMON_RS = "\n".join([
    ANCHOR,
    "    let something = compute_value();",
    "    if !other_check(&data) {",
    '        println!("a different message");',
    "        return Ok(false);",
    "    }",
    '    println!("yet another message");',
    "    let _ = &data;",
    "    let _ = &other;",
    'fn read_config() -> String { std::fs::read_to_string("custom.txt").unwrap() }',
    "",
]) + "\n"


def _run_patch(common_rs):
    with tempfile.TemporaryDirectory() as tmp:
        os.makedirs(os.path.join(tmp, "src"))
        path = os.path.join(tmp, "src", "common.rs")
        with open(path, "w", encoding="utf-8") as f:
            f.write(common_rs)
        proc = subprocess.run(
            [sys.executable, ALLOW_CUSTOM],
            cwd=tmp,
            capture_output=True,
            text=True,
        )
        with open(path, encoding="utf-8") as f:
            result = f.read()
        return proc, result


def main():
    failures = []

    # (a) Normal build: the expected upstream context patches cleanly.
    proc, result = _run_patch(EXPECTED_COMMON_RS)
    if proc.returncode != 0:
        failures.append(
            f"expected the patch to succeed, got exit {proc.returncode}: {proc.stderr.strip()}"
        )
    elif ANCHOR in result:
        failures.append("verification anchor still present after the patch")
    elif "custom.txt" in result or "custom_.txt" not in result:
        failures.append("custom.txt was not renamed to custom_.txt")
    else:
        print("OK: expected upstream context patches cleanly (normal build)")

    # (b) Upstream context drift: the patch MUST abort and leave the source intact.
    proc, result = _run_patch(DRIFTED_COMMON_RS)
    if proc.returncode == 0:
        failures.append(
            "drifted context was NOT rejected (exit 0) — the patch removed wrong lines"
        )
    elif "upstream context changed" not in (proc.stderr + proc.stdout):
        failures.append(
            f"drift rejection missing 'upstream context changed': {proc.stderr.strip()}"
        )
    elif result != DRIFTED_COMMON_RS:
        failures.append("drifted source was modified despite the abort")
    else:
        print("OK: drifted upstream context aborts the patch (source untouched)")

    if failures:
        print("\n".join(["FAIL:"] + failures), file=sys.stderr)
        sys.exit(1)
    print("allowCustom.py context-check verification passed")


if __name__ == "__main__":
    main()