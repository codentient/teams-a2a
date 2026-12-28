package gateway_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/codentient/teams-a2a/internal/app"
	"github.com/codentient/teams-a2a/internal/config"
	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/testbot"
)

func enableInputForms(c *config.Config) {
	c.Routes[0].Agent.InputForms = true
}

func waitFormCard(e *env) map[string]any {
	e.t.Helper()
	call, ok := e.ms.WaitFor(10*time.Second, func(c testbot.Call) bool { return c.Card() != nil })
	if !ok {
		e.t.Fatalf("no form card; calls: %s", dump(e.ms.Calls()))
	}
	return call.Card()
}

func TestInputFormFlow(t *testing.T) {
	e := newEnv(t, opts{mutate: enableInputForms})
	e.send(e.activity("form request"))
	card := waitFormCard(e)
	submission := formSubmissionValue(card, map[string]any{domain.FormFieldKey(0): "Alice", domain.FormFieldKey(1): domain.FormChoiceKey(1)})
	if submission == nil {
		t.Fatal("form card has no gateway submit action")
	}
	envelope := submission["teamsA2A"].(map[string]any)
	if envelope["form"] != domain.InputFormVersion || envelope["action"] != "answer" || envelope["token"] == "" {
		t.Fatalf("unexpected form envelope: %#v", envelope)
	}
	if _, exists := envelope["owner"]; exists {
		t.Fatal("general form callback must not carry an owner")
	}
	e.send(e.activity("", value(submission)))
	e.waitFinal("Form answered")

	messages := e.agent.Messages()
	if len(messages) < 2 {
		t.Fatalf("agent received %d messages, want initial request and answer", len(messages))
	}
	answerMessage := messages[len(messages)-1]
	if answerMessage.TaskID == "" || answerMessage.ContextID == "" {
		t.Fatalf("answer did not resume task and context: %+v", answerMessage)
	}
	payload, ok := answerMessage.Metadata[domain.InputFormsExtensionURI].(map[string]any)
	if !ok {
		t.Fatalf("answer metadata missing: %#v", answerMessage.Metadata)
	}
	answer, ok := payload["answer"].(map[string]any)
	if !ok || answer["requestId"] != "full-request" {
		t.Fatalf("unexpected answer payload: %#v", payload)
	}
	values, _ := answer["values"].(map[string]any)
	if values["name"] != "Alice" || values["environment"] != "production" {
		t.Fatalf("answer values = %#v", values)
	}
}

func TestInputFormSubmissionUsesSharedSessionOnSecondReplica(t *testing.T) {
	e := newEnv(t, opts{redis: true, mutate: enableInputForms})
	e.send(e.activity("form request"))
	card := waitFormCard(e)
	submission := formSubmissionValue(card, map[string]any{domain.FormFieldKey(0): "Alice", domain.FormFieldKey(1): domain.FormChoiceKey(0)})
	if submission == nil {
		t.Fatal("form card has no gateway submit action")
	}

	second, err := app.New(e.cfg, app.Options{HTTPClient: http.DefaultClient})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = second.Close() })
	if err := second.Server.Warmup(context.Background()); err != nil {
		t.Fatal(err)
	}
	second.Server.SetReady()
	secondGW := httptest.NewServer(second.Server.Handler())
	t.Cleanup(func() {
		secondGW.Close()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		second.Server.Shutdown(ctx)
	})
	originalGW := e.gw
	e.gw = secondGW
	defer func() { e.gw = originalGW }()

	e.send(e.activity("", value(submission)))
	e.waitFinal("Form answered")
}

func TestInputFormsRemainDisabledByDefault(t *testing.T) {
	e := newEnv(t, opts{})
	e.send(e.activity("form request"))
	e.waitFinal("Please complete the requested form")
	for _, request := range e.agent.Requests() {
		if strings.Contains(request.Header.Get("A2A-Extensions"), domain.InputFormsExtensionURI) {
			t.Fatalf("default-off route requested input forms: %q", request.Header.Get("A2A-Extensions"))
		}
	}
	for _, call := range e.ms.Calls() {
		if card := call.Card(); card != nil {
			data, _ := json.Marshal(card)
			if strings.Contains(string(data), domain.InputFormVersion) {
				t.Fatalf("default-off route rendered an input form: %s", data)
			}
		}
	}
}
