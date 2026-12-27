# Tasks

## 1. Form contract and negotiation

- [x] 1.1 Define neutral offer, request, answer, and submission types. Enforce the v1 limits and ID rules; test duplicate IDs, malformed fields, oversized definitions, and unsupported controls against the effective chat profile.
- [x] 1.2 Wire the default-off `agent.inputForms` route setting into A2A negotiation. Activate the extension only for an advertising Agent Card and a usable chat profile, independent of `forwardMetadata`. Test that any missing prerequisite suppresses the offer and that opted-in agents receive the advertised limits.
- [x] 1.3 Carry the effective offer through streaming, blocking replies, and `GetTask` recovery. Decode form metadata only on negotiated `INPUT_REQUIRED` pauses and encode structured answers as user messages with the original task and context IDs. Test all three response paths, malformed versus absent requests, and that native card output and valid kagent HITL retain their existing handling.
- [x] 1.4 Publish `docs/extensions/input-forms-v1.md` at the path used by the extension URI, and document route opt-in and rollout in `README.md`. Verify the documented offer, request, and answer examples against the wire tests, including the default-off setting and the option to stop new forms while existing ones drain.

## 2. Teams adapter and text fallback

- [x] 2.1 Derive an input profile for the current Teams chat and render the full supported form with gateway-owned inputs and submit action. Test generated input keys and choice indices, literal rendering of untrusted labels, and rejection of an activity that exceeds the Teams size limit rather than sending a partial form.
- [x] 2.2 Decode the general-form submit envelope into a typed submission at Teams ingress and derive the route, chat, session, and requester from authenticated activity. Test that client-supplied owner or task IDs cannot change routing and that general-form and kagent HITL actions cannot enter each other's handlers.
- [x] 2.3 Implement and test the single-field text fallback: trimmed bounded text or an exact offered choice number. Verify that multiple required fields do not get an unstructured fallback and that ordinary chat text cannot answer a native-only form.

## 3. Pending form lifecycle and continuation

- [x] 3.1 Add an optional pending-form variant to the existing session record, with token, scope, expiry, collection mode, and optional channel reference. Verify memory and Redis round trips and that existing sessions still load without migration.
- [x] 3.2 Persist pending state before exposing any actionable prompt. Record the optional channel reference conditionally against the same token; persist fallback mode before exposing text fallback. Test failed session writes, native-to-text fallback, ambiguous native delivery, and failed delivery on both paths: no usable submission remains and the gateway attempts notice and task cancellation.
- [x] 3.3 Validate submissions against the authenticated requester, active scope, expiry, and stored field constraints. Test wrong user, route, or chat; expiry; `/new` and superseded tokens; unknown fields or choices; and correction after an invalid answer, with no invalid submission forwarded to the agent.
- [x] 3.4 Claim the active form through a revision-checked write before sending the continuation; retire it after acceptance. Test concurrent distinct delivery IDs, redelivery, a known pre-dispatch failure, and an ambiguous send or restart: only the claim winner can send, and uncertain delivery never reopens the form for replay.

## 4. End-to-end verification

- [x] 4.1 Exercise an opted-in A2A task through Teams prompt, validated submission, and same-task continuation. Use shared session storage to verify a second replica can resolve the persisted form and that a submission racing prompt publication is handled or explicitly retriable rather than silently lost.
- [x] 4.2 Run gateway integration checks for default-off routes, ordinary text continuation, sanitized agent Adaptive Cards, and kagent ask-user and tool approvals. Verify a generic form labeled Approve cannot produce a tool-approval response, and keep Telegram adapter work out of this change.
