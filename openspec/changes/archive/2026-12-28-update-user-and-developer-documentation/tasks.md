# Tasks

## 1. User documentation

- [x] 1.1 Update `README.md` input-forms configuration and operational guidance to cover the default-off route setting, Agent Card and chat prerequisites, native controls versus text fallback, requester-only submissions, expiry, and safe rollback; verify the guidance against `internal/config/config.go` and `docs/extensions/input-forms-v1.md`.
- [x] 1.2 Clarify the Teams user experience for valid, invalid, expired, and replayed form submissions, including when a corrected answer is accepted and when the task cannot continue; verify against `internal/bridge/form_edges_test.go` and `internal/gateway/input_forms_ingress_test.go`.

## 2. Developer documentation

- [x] 2.1 Update `docs/design.md` with the per-turn input-forms negotiation and Teams rendering flow, including the effective offer, gateway-owned callback envelope, and preservation of kagent HITL and sanitized agent cards; verify against `internal/agent/input_forms.go`, `internal/teams/cards.go`, and the related input-forms tests.
- [x] 2.2 Document pending-form persistence, requester/session scoping, validation, same-task continuation, duplicate suppression, uncertain-delivery behavior, and multi-replica rollout in `docs/design.md`; verify against `internal/domain/input_forms.go`, `internal/bridge/form.go`, and `internal/bridge/form_edges_test.go`.

## 3. Wire contract and final documentation checks

- [x] 3.1 Review `docs/extensions/input-forms-v1.md` offer, request, answer, callback, limits, and rollout examples against the implementation; verify the documented wire example with `go test ./internal/agent -run TestInputFormsDocumentedWireExamples`.
- [x] 3.2 Check links and commands across `README.md`, `docs/design.md`, and `docs/extensions/input-forms-v1.md`, then run `go test ./internal/domain ./internal/agent ./internal/bridge ./internal/teams` to confirm the documentation references the tested behavior without changing it.
