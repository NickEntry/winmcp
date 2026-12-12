# Building and releasing

## Do not build locally

Every release is built by CI. Do not run `go build` for a Windows binary on the
development machine, and do not hand out a locally cross-compiled exe.

The reason is not ceremony. v1.0.0 through v1.4.0 shipped Linux ELF binaries
named `winmcp.exe` because the package job never set `GOOS`; the only thing that
caught it was a `file` check in the workflow, and a local build would have
bypassed every check in the pipeline — gofmt, vet, tests, the notices file, the
PE32+ gate.

## The release flow

1. Commit on `main` and push. The `verify` job runs gofmt, vet for the Windows
   target, the tests, `go mod verify`, and the third-party notices check.
2. Tag and push the tag:

   ```
   git tag -a vX.Y.Z -m "winmcp X.Y.Z — <one line>"
   git push origin vX.Y.Z
   ```

3. CI creates the release once (`create-release`), then both architectures
   upload to it. The assets are
   `winmcp-X.Y.Z-windows-amd64.zip` and `-arm64.zip`, each containing
   `winmcp.exe`, `LICENSE`, `THIRD-PARTY-LICENSES.md`, `README.md`,
   `SECURITY.md` and a `winmcp.exe.sha256`.
4. Verify the download, not the log: fetch the two zips from the release, check
   `file` says PE32+, and check the bundled sha256 matches.

## When to bump which number

- Patch: a fix with no new tool and no new field.
- Minor: a new tool, a new parameter, a new config key.
- Major: a change that breaks an existing caller.

## What CI does not check

Nothing in the pipeline runs the binary. A green build says the code compiles
and the tests pass; it says nothing about whether a click lands, whether the
game sees the input, or whether a hotkey is taken on the target machine. Those
have to be tried on real hardware, and the result written down.
