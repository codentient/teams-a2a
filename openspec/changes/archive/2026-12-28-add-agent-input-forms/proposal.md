# Proposal

## Why

Agents can send sanitized Adaptive Cards to Teams, but structured input is available only through the kagent-specific human-in-the-loop extension. A portable input contract would let A2A agents collect answers through native chat controls without owning channel-specific payloads or callback handling.

## What Changes

- Let agents request text or a single choice when an A2A task enters `INPUT_REQUIRED`. A validated answer resumes that same task and context; a completed reply does not open a pending form.
- Advertise the input controls the gateway can deliver in the current chat. Render supported requests as gateway-owned Adaptive Cards in Teams. Keep the contract independent of Teams so another adapter could use, for example, Telegram inline buttons and guided replies.
- Bind submissions to the pending request, requester, and chat. Validate submitted values, enforce expiry, and reject duplicate or stale submissions. Persist the pending request before exposing an actionable form.
- Fall back to text only when the user can submit an unambiguous answer that the gateway can validate. If no usable path exists or delivery fails, tell the user rather than silently leaving the task waiting for an answer they cannot send.
- Preserve sanitized native cards for presentation and the existing kagent HITL flow. General input forms cannot grant tool approval.

Out of scope: building a Telegram adapter or Mini App, executing agent-authored native callbacks, and actions on completed replies that start a new turn.

## Capabilities

### New Capabilities

- `agent-input-forms`: Agents request structured input on a paused A2A task; the gateway presents the request through supported chat controls and resumes the task with a validated answer.

### Modified Capabilities

## Impact

- Agent-facing A2A contract for per-chat input capabilities, input requests, and structured task continuations. Agents that do not opt in retain existing behavior.
- Gateway session state, submission handling, and Teams rendering. Existing agent-card sanitization and kagent tool-approval policy remain unchanged.
