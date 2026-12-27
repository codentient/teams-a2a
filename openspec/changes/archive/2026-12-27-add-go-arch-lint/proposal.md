# Proposal

## Why

The repository has explicit domain and adapter boundaries, but neither CI pipeline nor local verification enforces them. Adding `go-arch-lint` will make forbidden Go import dependencies fail verification consistently.

## What Changes

- Add a root architecture-lint configuration describing the current internal package boundaries and allowed dependency edges.
- Add a pinned `go-arch-lint` check to the shared Makefile verification path and wire it into both the CI and coverage workflows.
- Document the shared check so agent and developer verification use the same rules.
- Preserve runtime APIs and behavior; no breaking changes.

## Capabilities

### New Capabilities

None. This is a tooling-only change; specs are skipped because runtime and product behavior do not change.

### Modified Capabilities

None.

## Impact

- Adds `.go-arch-lint.yml` and a Makefile architecture-lint target.
- Updates `.github/workflows/ci.yaml`, `.github/workflows/coverage.yaml`, and verification documentation.
- CI and coverage jobs fail when architecture violations are found; runtime APIs are unchanged.

The two pipelines are assumed to be `.github/workflows/ci.yaml` and `.github/workflows/coverage.yaml`.
