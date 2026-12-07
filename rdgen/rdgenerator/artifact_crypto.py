"""Encrypt RDGEN client artifacts before uploading them to public Actions artifacts."""
from __future__ import annotations

import argparse
import base64
import hashlib
import hmac
import os
import shutil
import stat
import struct
import sys
import uuid
import zipfile
from pathlib import Path
from typing import Callable

import pyzipper


ARTIFACT_ARCHIVE_NAME = "rdgen-artifact.aes.zip"
CHUNK_SIZE = 1024 * 1024


def derive_artifact_password(master_password: str, build_uuid: str) -> bytes:
    """Derive a build-scoped password without exposing the shared master secret."""
    if not isinstance(master_password, str) or len(master_password) < 16:
        raise ValueError("ZIP_PASSWORD must contain at least 16 characters")
    try:
        normalized_uuid = str(uuid.UUID(str(build_uuid)))
    except (TypeError, ValueError, AttributeError) as exc:
        raise ValueError("A valid build UUID is required") from exc
    message = b"rdgen-artifact-v1:" + normalized_uuid.encode("ascii")
    digest = hmac.new(master_password.encode("utf-8"), message, hashlib.sha256).digest()
    return base64.urlsafe_b64encode(digest).rstrip(b"=")


def _require_aes256_encryption(member: zipfile.ZipInfo) -> None:
    """Reject ordinary ZIP entries; only WinZip AES-256 entries are accepted."""
    if not member.flag_bits & 0x1:
        raise ValueError("Encrypted artifact entry must use AES-256 encryption; entry is not encrypted")
    extra = member.extra or b""
    offset = 0
    while offset + 4 <= len(extra):
        field_id, field_size = struct.unpack_from("<HH", extra, offset)
        offset += 4
        field = extra[offset : offset + field_size]
        if len(field) != field_size:
            break
        if (
            field_id == 0x9901
            and field_size == 7
            and field[2:4] == b"AE"
            and field[4] == 3
        ):
            return
        offset += field_size
    raise ValueError("Encrypted artifact entry must use AES-256 encryption")


def _safe_member_name(member: zipfile.ZipInfo) -> str:
    name = member.filename
    if (
        not name
        or name in {".", ".."}
        or Path(name).name != name
        or "/" in name
        or "\\" in name
    ):
        raise ValueError("Encrypted artifact contains an unsafe filename")
    mode = (member.external_attr >> 16) & 0xFFFF
    if stat.S_ISLNK(mode):
        raise ValueError("Encrypted artifact contains a symbolic link")
    return name


def encrypt_files(
    files: list[str | Path],
    output_path: str | Path,
    build_uuid: str,
    master_password: str,
) -> list[str]:
    """Create an AES-256 encrypted ZIP containing only the requested files."""
    password = derive_artifact_password(master_password, build_uuid)
    output = Path(output_path)
    sources: list[Path] = []
    names: set[str] = set()
    for value in files:
        source = Path(value)
        if source.is_symlink() or not source.is_file():
            raise ValueError(f"Build output is missing or unsafe: {source}")
        name = source.name
        if name in names:
            raise ValueError(f"Build outputs contain a duplicate filename: {name}")
        if source.resolve() == output.resolve():
            raise ValueError("Encrypted archive cannot include itself")
        names.add(name)
        sources.append(source)
    if not sources:
        raise ValueError("No build outputs were supplied")

    output.parent.mkdir(parents=True, exist_ok=True)
    output.unlink(missing_ok=True)
    with pyzipper.AESZipFile(
        output,
        "w",
        compression=pyzipper.ZIP_DEFLATED,
        encryption=pyzipper.WZ_AES,
    ) as archive:
        archive.setpassword(password)
        archive.setencryption(pyzipper.WZ_AES, nbits=256)
        for source in sources:
            archive.write(source, arcname=source.name)
    return sorted(names)


def decrypt_archive(
    archive_path: str | Path,
    output_dir: str | Path,
    build_uuid: str,
    master_password: str,
    validate_name: Callable[[str], bool] | None = None,
) -> list[str]:
    """Decrypt a build-scoped AES ZIP into a fresh directory."""
    password = derive_artifact_password(master_password, build_uuid)
    destination = Path(output_dir)
    destination.mkdir(parents=True, exist_ok=True)
    names: set[str] = set()
    try:
        with pyzipper.AESZipFile(archive_path, "r") as archive:
            archive.setpassword(password)
            members = archive.infolist()
            if not members:
                raise ValueError("Encrypted artifact is empty")
            for member in members:
                if member.is_dir():
                    continue
                _require_aes256_encryption(member)
                name = _safe_member_name(member)
                if validate_name is not None and not validate_name(name):
                    raise ValueError(f"Encrypted artifact contains an unexpected output: {name}")
                if name in names:
                    raise ValueError(f"Encrypted artifact contains a duplicate output: {name}")
                output = destination / name
                with archive.open(member, "r") as source, output.open("xb") as target:
                    shutil.copyfileobj(source, target, length=CHUNK_SIZE)
                names.add(name)
    except (RuntimeError, zipfile.BadZipFile, EOFError) as exc:
        raise ValueError(
            "Unable to decrypt build artifact: invalid key or corrupted archive"
        ) from exc
    if not names:
        raise ValueError("Encrypted artifact contains no files")
    return sorted(names)


def main() -> int:
    parser = argparse.ArgumentParser(description="Encrypt or decrypt RDGEN build artifacts")
    parser.add_argument("command", choices=("encrypt", "decrypt"))
    parser.add_argument("--build-uuid", required=True)
    parser.add_argument("--output")
    parser.add_argument("--input")
    parser.add_argument("--output-dir")
    parser.add_argument("--files", nargs="+")
    args = parser.parse_args()
    master_password = os.environ.get("ZIP_PASSWORD", "")
    try:
        if args.command == "encrypt":
            if not args.output or not args.files:
                parser.error("encrypt requires --output and --files")
            names = encrypt_files(args.files, args.output, args.build_uuid, master_password)
            print(f"Encrypted {len(names)} build artifact file(s)")
        else:
            if not args.input or not args.output_dir:
                parser.error("decrypt requires --input and --output-dir")
            names = decrypt_archive(
                args.input, args.output_dir, args.build_uuid, master_password
            )
            print(f"Decrypted {len(names)} build artifact file(s)")
    except (OSError, ValueError) as exc:
        print(f"RDGEN artifact protection failed: {exc}", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
