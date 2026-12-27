# Tasks

## 1. Shared architecture lint setup

- [x] 1.1 Add `.go-arch-lint.yml` with schema version 3, internal package components, first-party dependency rules, and test exclusions; verify the pinned `go-arch-lint` check passes on the current tree.
- [x] 1.2 Add a Makefile `arch-lint` target pinned to `fe3dback/go-arch-lint@v1.19.3`; verify `make arch-lint` runs the check successfully.
- [x] 1.3 Document `make arch-lint` in the README verification commands; verify the documented command is present and executable.
- [x] 1.4 Verify the rules reject a forbidden first-party import in a scratch copy; confirm the temporary violation returns a nonzero status and the current tree still passes.

## 2. Pipeline integration

- [x] 2.1 Add `make arch-lint` to `.github/workflows/ci.yaml` before `make lint test`; verify the workflow YAML is valid and the architecture check runs before the existing verification.
- [x] 2.2 Add `make arch-lint` to `.github/workflows/coverage.yaml` before the test-report action; verify the workflow YAML is valid and the architecture check runs before report generation.

## 3. Integration verification

- [x] 3.1 Using Go 1.27.5, run `make arch-lint`, `make lint test`, `go build ./...`, and the existing pinned `govulncheck` command; verify all checks pass and no runtime source changes are required.
