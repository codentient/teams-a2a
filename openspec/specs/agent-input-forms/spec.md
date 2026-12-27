# agent-input-forms Specification

## Purpose

Let A2A agents collect structured input from the person who started a task, using controls suited to the current chat. Accepted answers resume the paused task without giving agents control of channel callbacks.

## Requirements

### Requirement: Advertise available input controls
The gateway SHALL advertise the supported form version, controls, and delivery limits on an opted-in A2A turn based on what the current chat can render or collect through a validated text fallback. The advertisement SHALL NOT require forwarding user or tenant metadata.

#### Scenario: Teams chat supports forms
- **WHEN** an opted-in agent receives a turn from a Teams chat that supports gateway-rendered forms
- **THEN** the turn advertises text and single-choice controls with the limits for that chat

#### Scenario: Chat cannot collect an answer
- **WHEN** neither a native control nor a validated text path is available in the current chat
- **THEN** the turn does not advertise that control

### Requirement: Collect input only for a paused task
The gateway SHALL accept one pending form per session for a negotiated `INPUT_REQUIRED` task with a task ID and context ID. A form SHALL contain required text or single-choice fields with stable IDs. The gateway SHALL render valid Teams requests as gateway-owned Adaptive Cards without accepting agent-authored submit or callback payloads.

#### Scenario: Task asks for text and a choice
- **WHEN** an opted-in task pauses with a valid form containing a text field and a single-choice field within the advertised limits
- **THEN** the Teams chat receives one form with both fields and a gateway-owned submit action

#### Scenario: Completed message contains a form
- **WHEN** a completed task or direct reply contains an input-form payload
- **THEN** the gateway does not render an actionable form or create pending input from that payload
- **AND** ordinary response content is still delivered

### Requirement: Publish only recoverable forms
The gateway SHALL record the pending form and its submission scope before publishing any actionable prompt. If no usable prompt can be delivered, it SHALL report that the request cannot be answered here, shall not leave a pending form that the user cannot answer, and SHALL request cancellation of the paused task when its ID is known.

#### Scenario: A second replica receives a submission
- **WHEN** the requester submits immediately after a native prompt is published by a gateway using shared session storage
- **THEN** the pending form is already recorded and submission handling does not depend on state held only by the publishing replica

#### Scenario: Pending state cannot be saved
- **WHEN** the gateway cannot record the pending form before delivery
- **THEN** it does not publish an actionable prompt

#### Scenario: Form delivery and fallback fail
- **WHEN** neither the full native form nor a usable text prompt can be delivered
- **THEN** the gateway invalidates any submission for that form, attempts to notify the user, and requests cancellation of the paused task

#### Scenario: Form exceeds available controls or limits
- **WHEN** a negotiated `INPUT_REQUIRED` response requests a form that is malformed or cannot be collected in the current chat
- **THEN** the gateway does not present a partial form as answerable and reports that the requested form cannot be answered here

### Requirement: Validate text fallback
The gateway SHALL use a text fallback only when a reply from the requester can be mapped to all required fields without ambiguity and validated against the same constraints as a native submission.

#### Scenario: Single choice can be collected by text
- **WHEN** native rendering is unavailable and a one-field choice form can be collected as text
- **THEN** the fallback identifies the numbered choices, accepts one offered choice number, and forwards the corresponding choice ID rather than the displayed label or number

#### Scenario: Multiple required fields cannot be collected by text
- **WHEN** a form has multiple required fields and the gateway has no way to collect every field without ambiguity
- **THEN** it does not ask the user to reply with unstructured text as a substitute for the form

### Requirement: Authorize and validate form submissions
The gateway SHALL accept submissions only from the authenticated requester, bound to the current form, route, chat, session, and expiry. It SHALL validate the submitted fields against the pending form, reject unknown fields or choices and missing or out-of-bounds values, and send nothing to the agent for an invalid submission.

#### Scenario: Another chat or user submits the form
- **WHEN** someone other than the requester submits the form or its submission is sent from a different chat or route
- **THEN** the gateway rejects the submission without forwarding values or changing the requester's pending form

#### Scenario: User submits a bad answer and corrects it
- **WHEN** the requester submits an unknown choice, an extra field, or a required value outside its limits
- **THEN** the gateway rejects the submission and leaves the unexpired form open for correction

#### Scenario: Requester submits an expired or replaced form
- **WHEN** a submission arrives after expiry, after the form was superseded, or after the requester reset the conversation
- **THEN** the gateway reports that the form is no longer active and does not continue the task

### Requirement: Resume the same task once per form
The gateway SHALL submit the form ID and validated values to the same A2A task and context as a user message. It SHALL prevent concurrent or repeated submissions from causing a second continuation and SHALL NOT automatically resend an answer whose delivery outcome is unknown.

#### Scenario: Valid submission resumes the task
- **WHEN** the requester submits all required fields on the active form
- **THEN** the agent receives a structured answer keyed by field IDs with the original task ID and context ID
- **AND** the submitted form is no longer actionable after the answer is accepted

#### Scenario: Double click or channel redelivery
- **WHEN** the same valid action is delivered more than once, including concurrently
- **THEN** only one continuation is sent and the other deliveries do not start a new turn

#### Scenario: Delivery outcome is unknown
- **WHEN** the gateway cannot determine whether the agent received an attempted continuation
- **THEN** it does not reopen the form for automatic replay and tells the requester that delivery could not be confirmed

### Requirement: Preserve existing card and approval behavior
General input forms SHALL NOT grant tool approval. Existing kagent HITL and native-card sanitization SHALL remain available without form opt-in. If the same pause contains both a valid kagent HITL request and a general form, the gateway SHALL use only the kagent HITL request.

#### Scenario: Form resembles tool approval
- **WHEN** an agent supplies a general form with a choice labeled Approve
- **THEN** the selection is at most an input-form answer and cannot produce a tool-approval response

#### Scenario: Existing agent emits a native card without opting in
- **WHEN** an agent that has not opted in returns an Adaptive Card on a completed reply
- **THEN** the existing route setting and sanitizer still govern its display, without enabling submit actions
