# Proposal

## Why

The repository has explicit Go package boundaries, but its committed verification workflow does not consistently enforce them. Splitting architectural checks between local commands and CI allows forbidden dependencies to reach review or publication; a pinned, shared check makes the final verification step repeatable for developers and agents.

## What Changes

- Add a pinned architecture-lint configuration for first-party Go imports and a shared `make arch-lint` target.
- Run the architecture check in the CI test job and before coverage report generation, so violations fail verification instead of being discovered later.
- Document `make arch-lint` as the required final check for Go code changes and keep the existing tests, formatting, Helm, shell, and vulnerability checks intact.
- Preserve runtime APIs and behavior; no **BREAKING** changes.

## Capabilities

### New Capabilities

None. This is a tooling-only workflow change; specs are skipped because no product behavior changes.

### Modified Capabilities

None.

## Impact

- Adds `.go-arch-lint.yml` and a `arch-lint` Make target.
- Updates `.github/workflows/ci.yaml`, `.github/workflows/coverage.yaml`, and the development verification documentation in `README.md`.
- CI and coverage fail when architecture violations are found; runtime code and public APIs are unchanged.
