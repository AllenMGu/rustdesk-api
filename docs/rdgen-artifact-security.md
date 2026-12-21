# RDGEN build artifact confidentiality

RDGEN builds are dispatched from the public `rustdesk-api` repository. Final client binaries can contain customized RustDesk configuration, including a configured permanent password. Do not upload those binaries to GitHub Actions as plaintext artifacts.

## Artifact protection

- Every final RDGEN output is packaged in an AES-256 encrypted ZIP before `actions/upload-artifact`.
- The encrypted archive is named `rdgen-artifact.aes.zip`; the GitHub Actions artifact itself is only a transport wrapper around that encrypted file.
- The per-build ZIP password is derived with HMAC-SHA-256 from `ZIP_PASSWORD` and the canonical build UUID. A different password is derived for every build.
- The same `ZIP_PASSWORD` value must be configured as a Django/RDGEN environment variable and as a GitHub Actions repository secret.
- RDGEN downloads the encrypted archive, verifies the expected output names, decrypts into a staging directory, and only then publishes the local build files. Missing, plaintext, corrupt, or undecryptable artifacts fail closed.
- Linux DEB artifacts passed to AppImage and Flatpak jobs use the same encryption before being uploaded and are decrypted only in the downstream job.
- Custom configuration is passed to build steps through environment variables rather than interpolated into shell command text; the build steps mask it before use.

## Key management

The code requires `ZIP_PASSWORD` to contain at least 16 characters; use a randomly generated value of at least 32 characters in production. Never put it in workflow inputs, source files, logs, or artifacts. Rotate the Django environment value and GitHub Actions secret together. Drain or finish active builds before rotating; a build encrypted with one key cannot be decrypted with another.

The `ZIP_PASSWORD` secret is also used to encrypt the build-input archive. Changing it requires the RDGEN service and GitHub Actions secret to be updated as one coordinated change.

## Historical exposure review

The current GitHub Actions artifact inventory was empty when this remediation was prepared. That is only a snapshot; it does not establish that historical runs never uploaded plaintext outputs. Review historical workflow runs and any externally retained downloads. If a shared permanent client password was embedded in a previously public build, treat it as exposed and rotate it before producing replacement clients.
