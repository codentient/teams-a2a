# Tasks

## 1. Shared architecture lint setup

- [x] 1.1 Add or reconcile `.go-arch-lint.yml` with the internal components, allowed first-party dependency edges, and test-helper exclusions without discarding existing edits; verify the pinned check passes on the current source.
- [x] 1.2 Add or reconcile the Makefile `arch-lint` target using `github.com/fe3dback/go-arch-lint@v1.19.3`; verify `make arch-lint` invokes that pinned check.
- [x] 1.3 Document `make arch-lint` in `README.md` as the required final check for Go code changes; verify the documented command is present and matches the Make target.
- [x] 1.4 Verify the rules reject a forbidden first-party import in a scratch copy; confirm the temporary violation returns nonzero and the current source still passes.

## 2. Pipeline integration

- [x] 2.1 Add `make arch-lint` to `.github/workflows/ci.yaml` before `make lint test`; verify the workflow YAML is valid and the architecture step precedes the existing verification.
- [x] 2.2 Add `make arch-lint` to `.github/workflows/coverage.yaml` before the test-report action; verify the workflow YAML is valid and the architecture step precedes report generation.

## 3. Integration verification

- [x] 3.1 Run `make arch-lint`, `make lint test`, `go build ./...`, and the existing pinned `govulncheck` command; verify all checks pass and the change is limited to tooling, workflow, and documentation files.
