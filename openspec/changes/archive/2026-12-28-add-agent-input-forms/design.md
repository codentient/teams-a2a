# Design

## Context

See [proposal.md](proposal.md) for motivation and the [agent-input-forms spec](specs/agent-input-forms/spec.md) for the behavior contract. The A2A adapter already translates extension metadata, the bridge owns task and session state, and the Teams sink builds gateway-owned HITL cards separately from sanitized agent cards. Today the bridge publishes an HITL prompt before its final session write, and the submission path carries the Teams `teamsA2A` envelope into the bridge. General forms need a persist-before-publish path and a channel-neutral submission type. Existing sessions have revision-based compare-and-swap and per-session turn locks in both memory and Redis.

## Goals / Non-Goals

**Goals:** Keep A2A wire handling in the agent adapter, Teams payload handling in the channel adapter, and authorization and task lifecycle in the bridge. Reuse the session store and continuation path without a second workflow engine or storage dependency.

**Non-Goals:** A general widget tree, agent-defined validators or callback destinations, a multi-step text form engine, changes to the kagent HITL wire contract, or end-to-end exactly-once delivery across the gateway and agent.

## Decisions

### 1. Negotiate a versioned A2A extension on each turn

Define v1 under `https://github.com/codentient/teams-a2a/blob/main/docs/extensions/input-forms-v1.md`; publish the wire contract at that URI with the feature. Activate it only when the route enables `agent.inputForms` (default off), the Agent Card advertises the URI, and the current chat has a usable collection profile. Use the existing A2A extension header mechanism and list the URI in `Message.extensions`. Keep form metadata under that URI, separate from `forwardMetadata` and identity headers. This uses the existing A2A transport rather than introducing a second endpoint or encoding instructions in prompt text.

| Message | Namespaced metadata |
| --- | --- |
| Outbound user turn | `offer`: supported `controls`, `maxFields`, `maxChoicesPerField`, `maxDefinitionBytes`, and `maxTextBytes` for this chat |
| Agent's `INPUT_REQUIRED` status message | `request`: `id`, `title`, and ordered required `fields`; each field has `id`, `label`, and `type` (`text` or `singleChoice`); choices have `id` and `label` |
| Outbound user continuation | `answer`: `requestId` and `values`, a map from field ID to text or choice ID; the outer A2A user message carries the saved task and context IDs |

Use a single v1 ceiling of 5 fields, 10 choices per field, 8 KiB for the encoded request, and 1,000 UTF-8 bytes per text answer. IDs are nonempty ASCII letters, digits, `_`, or `-`, at most 64 bytes; field IDs and choice IDs must be unique within their respective scopes. Labels and titles must be nonempty and fit the request budget. A text-only collection profile advertises at most one field. The adapter can lower limits; the renderer checks its final serialized activity size separately because the card and the A2A payload have different overhead.

Compute the chat profile in the channel adapter and carry it as typed turn data. The agent adapter qualifies it using the same cached card used for the call; carry the effective offer with the turn execution so stream events, blocking responses, and `GetTask` fallback use the same negotiation decision. Decode the extension on the status message, not in the artifact accumulator. A valid kagent HITL pause takes precedence. Outside a negotiated input pause, discard the form envelope and keep existing reply handling. In a negotiated pause, distinguish an absent request (ordinary `INPUT_REQUIRED`) from a malformed or unsupported request (explicit unavailable outcome, not a generic prompt).

### 2. Render controls locally and normalize inbound submissions

Add a typed form rendering path to the channel sink, alongside the existing HITL prompt path. Teams builds a card using escaped display text, `Input.Text`, `Input.ChoiceSet`, and a single gateway-owned `Action.Submit`. It uses generated input keys and choice indices on the wire and maps them to the stored IDs on submission; raw agent labels, IDs, and metadata do not become action payloads or external links. Keep the existing sanitizer and its route policy unchanged for agent-supplied display cards. Passing through a native form would couple the bridge to channel schemas and let agents control actionable content.

Give general forms their own versioned discriminator in the gateway-owned Teams submit envelope. The Teams inbound path translates it to a typed submission, extracting only the opaque form token and candidate values; the bridge does not interpret Teams payload structure. Select the session from the authenticated route, chat, and sender using the normal inbound scoping rules, not from an owner or task ID supplied in the callback. Require the stored requester even on routes whose kagent approval policy is `anyone`. Validate the token and values server-side before building the neutral answer. Keep approval actions on the existing HITL path; a form containing the word “Approve” is just form data.

Allow a plain-text fallback only for one required field: trimmed, nonempty text within the same byte limit, or one exact offered choice number. Accept plain text as a form answer only when that fallback was selected for the pending form. A form that already has an active native prompt does not intercept ordinary text as an answer. While input is pending, do not send unrelated text to the agent as a continuation; tell the requester how to answer or use `/new`.

### 3. Persist before exposing a prompt; claim before sending an answer

Add an optional, distinct pending-form variant to the existing session record. Store the gateway-generated opaque token, request ID and validated field definitions, task/context IDs, requester ID, expiry, chosen collection mode, and optional channel message reference. Route and chat scope come from the session key. Use a 30-minute input window; check expiry on submission and do not require a background expiry service. `/new` invalidates the form; retire the channel prompt when its reference is available. Do not retain submitted field values in session state or put them in operational logs.

1. On a settled input pause, validate the entire request, close the text stream, choose a usable collection mode, and use the session state lock and revision check to persist the pending form **before** sending its prompt. The pause path must commit final session state once, rather than let the normal end-of-turn save overwrite a newer form revision. Record the message reference with a conditional write against the same form token; a lost reference affects card retirement, not authorization.
2. If the native prompt cannot be sent, try the validated single-field text path if available and persist that mode before publishing it. Keep the same token; either an ambiguously delivered card or the fallback can claim the same form. If neither can be delivered, invalidate the form before reporting unavailability and request task cancellation. Cancellation and the user notice are best-effort; neither failure authorizes input to the abandoned form. If the process crashes before recording a reference, a visible prompt remains usable from its persisted token; a subsequent message can surface the pending request or allow `/new` to clear it if the prompt never appeared.
3. On submission, verify scope, expiry, fields, and values under the session state lock. Claim the form with a revision-checked write before starting the A2A continuation. Only the claim winner can send. Keep the existing turn lock to serialize work; a submission that races with the publishing turn may wait briefly for it to finish or get an explicit retry response without consuming the form. Channel event deduplication alone is insufficient: two clicks can have different event IDs.
4. After the agent accepts the answer, retire the old prompt on a best-effort basis. Reopen only on a failure known to have occurred before dispatch and only if the same claim is still current and unexpired. A lost response or a restart after the claim is not proof of non-delivery: do not resend or revive that claim. Tell the requester the delivery outcome could not be confirmed and allow them to start a new conversation. Prefer this conservative failure mode over potentially executing two continuations.

## Risks / Trade-offs

- **Channel delivery and session storage cannot commit atomically** → Save state first; keep claims independent of the channel message reference; make old controls harmless even if card replacement fails.
- **A2A timeout can leave continuation delivery ambiguous** → Claim before sending, suppress replay, and report uncertainty rather than promising exactly-once execution.
- **Native clients enforce different limits** → Advertise a conservative chat profile, check the full rendered activity, and fall back only when every required field is answerable.
- **A gateway restart loses memory-backed forms** → Reuse the existing Redis deployment for restart recovery and multi-replica delivery; memory has the same durability limits as existing sessions.

## Migration Plan

Deploy with `agent.inputForms` off. The pending-form state is additive; existing session records need no migration. Upgrade all replicas on a route before enabling it so every replica understands the new submission envelope and pending state. Enable on a route only after its agent implements and advertises the extension. To roll back, stop advertising new forms, let existing ones resolve or expire while compatible replicas still handle submissions, then roll back code. Legacy text, sanitized cards, and kagent HITL do not require a configuration change.
