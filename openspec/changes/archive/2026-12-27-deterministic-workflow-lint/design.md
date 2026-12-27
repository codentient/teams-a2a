# Design

## Context

The Go module is `github.com/codentient/teams-a2a` on Go 1.27.5. The Makefile currently separates formatting, Helm, shell, vet, and race-test checks, while `.github/workflows/ci.yaml` runs `make lint test` and `.github/workflows/coverage.yaml` delegates tests to the report action. The `internal` tree has domain, identity, storage, bridge, agent, Teams, gateway, metrics, configuration, and application packages whose first-party dependencies need stable boundaries.

The pre-existing uncommitted `add-go-arch-lint` edits are outside this separate change. Implementation must preserve and reconcile any overlapping files rather than overwrite them.

## Goals / Non-Goals

**Goals:**

- Make the Go architecture check reproducible through one pinned command.
- Make CI and coverage reject forbidden first-party dependencies before tests or reports can succeed.
- Give developers and coding agents one documented final check for Go changes.

**Non-Goals:**

- Changing runtime APIs, package behavior, or deployment behavior.
- Refactoring packages to satisfy new rules or suppressing existing violations broadly.
- Replacing the existing test, formatting, Helm, shell, or vulnerability checks.
- Adding a product specification or changing the OpenSpec capability inventory.

## Decisions

1. **Use a pinned `go-arch-lint` release.** Invoke `github.com/fe3dback/go-arch-lint@v1.19.3` through `go run` with a root configuration using schema version 3. A pinned version is reproducible; an unpinned `@latest` invocation or a mutable local binary could produce different results between runs. The configuration will describe the existing `internal` components and allow external module imports while constraining first-party dependency edges. Test files and the `testagent`/`testbot` helpers will be excluded from production dependency analysis to avoid artificial cycles.
2. **Expose one Make target.** Add `arch-lint` as a thin wrapper around the pinned check and document `make arch-lint` as the required final check for Go changes. A separate target keeps architecture verification callable without rerunning the race suite; adding it only to `test` would make test-only and coverage flows inconsistent.
3. **Gate both automated paths.** Run `make arch-lint` as a separate step in the CI test job before `make lint test`, and before the coverage report action. This preserves the existing test commands while ensuring a violation fails the job. Running the full `make lint test` sequence in coverage would duplicate the CI suite and is not necessary for its reporting purpose.
4. **Verify both directions.** Run the new check against the current source and against a scratch copy containing a deliberately forbidden first-party import. The current source must pass and the scratch violation must return nonzero; this guards against a permissive configuration that passes without enforcing anything.

## Risks / Trade-offs

- Existing violations may be exposed by the initial rules → Run the check before enabling it in CI, review each violation, and either fix the dependency or narrowly adjust the rule with an explicit architectural rationale.
- Test helpers can create artificial cycles → Exclude test files and test helper packages while continuing to analyze production packages.
- A pinned Go-run tool adds module download time → Accept the one-time CI cost for reproducibility and rely on the existing Go module cache/setup.

## Migration Plan

Add the configuration and Make target first, verify the current source passes, then add the CI and coverage steps and documentation. Rollback is limited to removing the new configuration, target, workflow steps, and documentation; no runtime migration is required.
