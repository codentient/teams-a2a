package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/identity"
)

type formTestCall struct {
	method  string
	header  http.Header
	message *a2a.Message
}

type formTestServer struct {
	mu     sync.Mutex
	card   *a2a.AgentCard
	server *httptest.Server
	events []a2a.Event
	result a2a.Event
	task   *a2a.Task
	calls  []formTestCall
}

func newFormTestServer(t *testing.T, streaming, advertised bool, events []a2a.Event, result a2a.Event, task *a2a.Task) (*Agent, *formTestServer) {
	t.Helper()
	card := &a2a.AgentCard{
		Name: "input-forms-test",
		Capabilities: a2a.AgentCapabilities{
			Streaming:  streaming,
			Extensions: []a2a.AgentExtension{{URI: HITLExtensionURI}},
		},
	}
	if advertised {
		card.Capabilities.Extensions = append(card.Capabilities.Extensions, a2a.AgentExtension{URI: domain.InputFormsExtensionURI})
	}
	ts := &formTestServer{card: card, events: events, result: result, task: task}
	mux := http.NewServeMux()
	mux.HandleFunc("/card", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(card)
	})
	mux.HandleFunc("/rpc", ts.serveRPC)
	ts.server = httptest.NewServer(mux)
	card.SupportedInterfaces = []*a2a.AgentInterface{a2a.NewAgentInterface(ts.server.URL+"/rpc", a2a.TransportProtocolJSONRPC)}
	t.Cleanup(ts.server.Close)
	agent := New(Options{
		CardURL: ts.server.URL + "/card", CardRefreshInterval: time.Hour, InputForms: true,
	}, noCredentials{}, ts.server.Client())
	return agent, ts
}

func (s *formTestServer) serveRPC(w http.ResponseWriter, r *http.Request) {
	var request struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
		Params struct {
			Message *a2a.Message `json:"message"`
		} `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	s.calls = append(s.calls, formTestCall{method: request.Method, header: r.Header.Clone(), message: request.Params.Message})
	s.mu.Unlock()

	switch request.Method {
	case "SendStreamingMessage":
		w.Header().Set("Content-Type", "text/event-stream")
		for _, event := range s.events {
			result, err := json.Marshal(a2a.StreamResponse{Event: event})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			response, err := json.Marshal(struct {
				JSONRPC string          `json:"jsonrpc"`
				ID      json.RawMessage `json:"id"`
				Result  json.RawMessage `json:"result"`
			}{JSONRPC: "2.0", ID: request.ID, Result: result})
			if err != nil {
				http.Error(w, err.Error(), http.StatusInternalServerError)
				return
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", response)
		}
	case "SendMessage":
		writeFormTestResult(w, request.ID, a2a.StreamResponse{Event: s.result})
	case "GetTask", "CancelTask":
		writeFormTestResult(w, request.ID, s.task)
	default:
		http.Error(w, "unexpected method "+request.Method, http.StatusBadRequest)
	}
}

func writeFormTestResult(w http.ResponseWriter, id json.RawMessage, result any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(struct {
		JSONRPC string `json:"jsonrpc"`
		ID      any    `json:"id"`
		Result  any    `json:"result"`
	}{JSONRPC: "2.0", ID: id, Result: result})
}

func (s *formTestServer) lastCall(t *testing.T) formTestCall {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.calls) == 0 {
		t.Fatal("agent endpoint received no RPC call")
	}
	return s.calls[len(s.calls)-1]
}

func formTestStatus(request any) *a2a.TaskStatusUpdateEvent {
	return &a2a.TaskStatusUpdateEvent{
		TaskID: "task-1", ContextID: "context-1",
		Status: a2a.TaskStatus{State: a2a.TaskStateInputRequired, Message: &a2a.Message{
			Role: a2a.MessageRoleAgent, Metadata: testInputFormMetadata(request),
		}},
	}
}

func collectFormTestEvents(t *testing.T, agent *Agent, ctx context.Context, message *domain.Message) []domain.Event {
	t.Helper()
	var events []domain.Event
	for event, err := range agent.Stream(ctx, identity.User{}, message) {
		if err != nil {
			t.Fatal(err)
		}
		events = append(events, event)
	}
	return events
}

func TestInputFormsStreamAndBlockingFallback(t *testing.T) {
	request := testInputFormRequest()
	for _, streaming := range []bool{true, false} {
		t.Run(fmt.Sprintf("streaming=%v", streaming), func(t *testing.T) {
			var events []a2a.Event
			var result a2a.Event
			if streaming {
				events = []a2a.Event{formTestStatus(request)}
			} else {
				result = &a2a.Task{ID: "task-1", ContextID: "context-1", Status: formTestStatus(request).Status}
			}
			agent, server := newFormTestServer(t, streaming, true, events, result, nil)
			ctx := domain.ContextWithInputOffer(context.Background(), testInputFormOffer())
			message := domain.NewMessage(domain.MessageRoleUser, domain.NewTextPart("hello"))
			message.TaskID, message.ContextID = "task-1", "context-1"
			converted := collectFormTestEvents(t, agent, ctx, message)
			if len(converted) != 1 {
				t.Fatalf("got %d events, want one", len(converted))
			}
			var statusMessage *domain.Message
			switch event := converted[0].(type) {
			case *domain.TaskStatusUpdateEvent:
				statusMessage = event.Status.Message
			case *domain.Task:
				statusMessage = event.Status.Message
			default:
				t.Fatalf("unexpected event type %T", event)
			}
			if statusMessage == nil || !statusMessage.InputFormNegotiated || statusMessage.InputForm == nil || statusMessage.InputForm.ID != request.ID {
				t.Fatalf("stream response was not annotated: %#v", converted[0])
			}
			call := server.lastCall(t)
			if !slices.Contains(call.header.Values(a2a.SvcParamExtensions), domain.InputFormsExtensionURI) {
				t.Fatalf("missing extension header: %#v", call.header)
			}
			if call.message == nil || !slices.Contains(call.message.Extensions, domain.InputFormsExtensionURI) {
				t.Fatalf("outbound message did not activate extension: %#v", call.message)
			}
			envelope, ok := call.message.Metadata[domain.InputFormsExtensionURI].(map[string]any)
			if !ok || envelope["offer"] == nil {
				t.Fatalf("outbound offer missing: %#v", call.message.Metadata)
			}
			if !streaming && call.method != "SendMessage" {
				t.Fatalf("blocking fallback used %q", call.method)
			}
		})
	}
}

func TestInputFormsGetTaskUsesSameNegotiation(t *testing.T) {
	request := testInputFormRequest()
	task := &a2a.Task{
		ID: "task-1", ContextID: "context-1",
		History: []*a2a.Message{{Role: a2a.MessageRoleUser}},
		Status:  formTestStatus(request).Status,
	}
	agent, server := newFormTestServer(t, true, true, nil, nil, task)
	ctx := domain.ContextWithInputOffer(context.Background(), testInputFormOffer())
	recovered, err := agent.GetTask(ctx, identity.User{}, "task-1")
	if err != nil {
		t.Fatal(err)
	}
	if recovered.Status.Message.InputForm == nil || recovered.Status.Message.InputForm.ID != request.ID || !recovered.Status.Message.InputFormNegotiated {
		t.Fatalf("recovered status was not annotated: %#v", recovered.Status.Message)
	}
	if !recovered.History[0].InputFormNegotiated {
		t.Fatal("recovered history was not annotated")
	}
	call := server.lastCall(t)
	if call.method != "GetTask" || !slices.Contains(call.header.Values(a2a.SvcParamExtensions), domain.InputFormsExtensionURI) {
		t.Fatalf("GetTask did not negotiate the extension: %#v", call)
	}
}

func TestInputFormsInactiveCallSuppressesHeaderAndMetadata(t *testing.T) {
	agent, server := newFormTestServer(t, true, true, []a2a.Event{formTestStatus(testInputFormRequest())}, nil, nil)
	message := domain.NewMessage(domain.MessageRoleUser, domain.NewTextPart("hello"))
	message.Extensions = []string{domain.InputFormsExtensionURI}
	message.Metadata = testInputFormMetadata(testInputFormRequest())
	collectFormTestEvents(t, agent, context.Background(), message)
	call := server.lastCall(t)
	if slices.Contains(call.header.Values(a2a.SvcParamExtensions), domain.InputFormsExtensionURI) {
		t.Fatalf("inactive call sent extension header: %#v", call.header)
	}
	if call.message == nil || slices.Contains(call.message.Extensions, domain.InputFormsExtensionURI) {
		t.Fatalf("inactive call sent message extension: %#v", call.message)
	}
	if _, ok := call.message.Metadata[domain.InputFormsExtensionURI]; ok {
		t.Fatalf("inactive call sent form metadata: %#v", call.message.Metadata)
	}
}
