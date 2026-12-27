# Design

## Context

The repository currently verifies Go formatting, vet, race tests, Helm, shell scripts, and vulnerabilities, but has no architecture dependency check. The two relevant workflows are `.github/workflows/ci.yaml` (which runs `make lint test`) and `.github/workflows/coverage.yaml` (which runs the test-report action). The project uses Go 1.27.5, so a pinned linter release requiring Go 1.26 or newer is compatible.

## Goals / Non-Goals

**Goals:**

- Enforce first-party import boundaries with `fe3dback/go-arch-lint` in both workflows and local verification.
- Make the linter version and command reproducible through the Makefile.
- Keep runtime code and public APIs unchanged.

**Non-Goals:**

- Refactoring the current package structure or changing runtime behavior.
- Replacing existing tests, formatting, security, or vulnerability checks.
- Changing global agent configuration; the apply-phase verification task will run the shared lint command.

## Decisions

1. **Use a pinned `go-arch-lint` release.** Use `fe3dback/go-arch-lint` `v1.19.3`, invoked with `go run ...@v1.19.3 check --project-path .`, rather than `@latest` or an unpinned binary install. This release supports schema version 3 and Go 1.26+, while the repository uses Go 1.27.5.
2. **Add a root `.go-arch-lint.yml`.** Define components for the existing `internal` packages, including `domain`, `identity`, `secret`, `httpx`, `store`, storage adapters, `bridge`, `agent`, `teams`, `gateway`, `metrics` and its Prometheus adapter, `config`, and `app`. Allow external module imports; constrain first-party dependencies. Keep `domain` independent of adapters and higher-level packages, keep `bridge` dependent on ports rather than concrete agent/channel adapters, and leave adapter wiring to `app` and command entrypoints. Exclude test files and test helper packages from the production dependency rules.
3. **Expose one Make target.** Add an `arch-lint` target using the pinned command. Invoke `make arch-lint` as a separate step in both workflows, before tests/report generation, and document the same command in `README.md` for developers and apply-phase verification.
4. **Verify both directions.** The current tree must pass the new check, and a temporary forbidden first-party import in a scratch copy must produce a nonzero result. This prevents a permissive configuration from passing unnoticed.

## Risks / Trade-offs

- **The initial rules may expose existing violations.** → Run the linter before enabling it in CI; align the rules with the reviewed current architecture or fix violations explicitly rather than suppressing them broadly.
- **Test helpers can create artificial cycles.** → Exclude test files and `testagent`/`testbot` helpers from production analysis while retaining production package checks.
- **A pinned Go-run tool adds module download time.** → Accept the one-time CI cost for reproducibility; cache Go modules through the existing setup.

## Migration Plan

Add the configuration and Make target first, verify the current tree passes, then add the workflow steps and documentation. Rollback is limited to removing the new workflow steps, Make target, configuration, and documentation; no runtime migration is needed.
