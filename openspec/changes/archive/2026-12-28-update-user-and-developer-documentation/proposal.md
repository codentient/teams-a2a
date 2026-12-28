# Proposal

## Why

The input-forms feature now has a behavioral spec and a wire contract, but the developer design still describes only the older HITL pause flow and the user guide gives only a short configuration summary. Developers and operators need one consistent explanation of negotiation, rendering, persistence, validation, fallback, and rollout.

## What Changes

- Audit and update `README.md` so the user-facing configuration and input-forms guidance explains opt-in behavior, supported controls, text fallback, expiry, and how to stop new forms safely.
- Update `docs/design.md` with the developer-facing input-forms flow: per-turn negotiation, gateway-owned Teams rendering, pending-state persistence, authorized submission, same-task continuation, and failure handling.
- Review `docs/extensions/input-forms-v1.md` against the implementation and wire tests, correcting or clarifying the agent-facing offer, request, answer, callback, and rollout examples.
- Keep the existing `agent-input-forms` behavioral specification unchanged. This is a documentation-only change with no runtime behavior, API, dependency, or configuration changes.

## Capabilities

### New Capabilities

None. The change is documentation-only and sets `skip_specs: true`.

### Modified Capabilities

None. Existing requirements and scenarios remain unchanged.

## Impact

Documentation in `README.md`, `docs/design.md`, and `docs/extensions/input-forms-v1.md`. No application code or behavioral specification changes.
