# A2A input forms v1

Extension URI: `https://github.com/codentient/teams-a2a/blob/main/docs/extensions/input-forms-v1.md`

This extension lets an A2A agent request structured input while a task is
`INPUT_REQUIRED`. It does not make a completed response interactive and does not
define tool approval. The gateway owns rendering, callback correlation, and
validation; agents receive stable field and choice IDs in the answer.

## Activation

A route must set `agent.inputForms: true` (the default is `false`), the Agent Card
must advertise this URI in `capabilities.extensions`, and the current chat must
have a usable input profile. The gateway sends the A2A extension header and adds
the URI to the outbound user message's `extensions`. No user, tenant, or Teams
metadata forwarding is required.

The outbound message metadata contains the effective offer under this URI:

```json
{
  "https://github.com/codentient/teams-a2a/blob/main/docs/extensions/input-forms-v1.md": {
    "offer": {
      "version": "v1",
      "controls": ["text", "singleChoice"],
      "native": true,
      "textFallback": true,
      "maxFields": 5,
      "maxChoicesPerField": 10,
      "maxDefinitionBytes": 8192,
      "maxTextBytes": 1000
    }
  }
}
```

`native` describes native card rendering. `textFallback` permits a one-field
plain-text collection path. A text-only profile advertises at most one field.
The gateway may lower these limits for the current chat; agents must not assume
a larger limit than the offer.

## Request

An agent pauses the task with `INPUT_REQUIRED` and puts a `request` object in the
status message metadata under the extension URI:

```json
{
  "https://github.com/codentient/teams-a2a/blob/main/docs/extensions/input-forms-v1.md": {
    "request": {
      "id": "environment-request",
      "title": "Choose an environment",
      "fields": [
        {
          "id": "environment",
          "label": "Environment",
          "type": "singleChoice",
          "choices": [
            {"id": "production", "label": "Production"},
            {"id": "development", "label": "Development"}
          ]
        }
      ]
    }
  }
}
```

A text field has `type: "text"` and no `choices`. Every field is required. IDs
are 1–64 ASCII letters, digits, `_`, or `-`; field IDs and choice IDs are unique
within their scopes. Titles and labels must be nonempty. Unknown properties,
duplicate IDs, unsupported controls, missing IDs, and definitions above the
offer limits are invalid. The encoded request must not exceed
`maxDefinitionBytes` (8192 bytes in v1).

If both a valid kagent HITL request and this extension are present, the gateway
uses the kagent HITL request. A malformed negotiated request is reported as
unavailable; it is not rendered as a partial form.

## Answer

A valid submission resumes the same task and context as a user message. The
message has the original `taskId` and `contextId`, and metadata under the
extension URI contains `answer`:

```json
{
  "https://github.com/codentient/teams-a2a/blob/main/docs/extensions/input-forms-v1.md": {
    "answer": {
      "requestId": "environment-request",
      "values": {
        "environment": "production"
      }
    }
  }
}
```

`values` contains exactly the requested field IDs. Text values are trimmed,
nonempty, valid UTF-8, and at most `maxTextBytes` (1000 bytes in v1). Choice
values are the stable choice IDs, not labels or channel indices. Invalid,
unknown, missing, expired, replayed, or unauthorized submissions are not sent
to the agent.

## Gateway callback envelope

Teams cards use gateway-generated input keys `f0`, `f1`, and so on, and decimal
choice indices. The submit action data contains only:

```json
{
  "teamsA2A": {
    "form": "v1",
    "token": "opaque-gateway-token",
    "action": "answer"
  }
}
```

The gateway maps those values back to the stable IDs above. Agent-authored
callback URLs, submit actions, owner IDs, and task IDs are not accepted. A
single-field text fallback accepts bounded text or one exact 1-based choice
number; multi-field forms require native controls.

## Rollout

Deploy with the route setting off. Existing text responses, sanitized agent
cards, and kagent HITL do not require changes. Enable a route only after all
replicas understand the pending-form state and the agent implements this v1
contract. To stop new forms, disable `agent.inputForms`; existing pending forms
can finish or expire while compatible replicas remain available.
