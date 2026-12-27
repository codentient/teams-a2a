package bridge

import (
	"strings"
	"testing"

	"github.com/codentient/teams-a2a/internal/domain"
)

var info = domain.TaskInfo{TaskID: "t1", ContextID: "c1"}

func TestAccumulatorMergesStreamedChunks(t *testing.T) {
	acc := newAccumulator()
	first := domain.NewArtifactEvent(info, domain.NewTextPart("1"))
	acc.apply(first)
	for _, c := range []string{",", " 2", ", 3"} {
		if u := acc.apply(domain.NewArtifactUpdateEvent(info, first.Artifact.ID, domain.NewTextPart(c))); !u.textChanged {
			t.Fatal("each chunk should change the text")
		}
	}
	if got := acc.text(); got != "1, 2, 3" {
		t.Errorf("text = %q", got)
	}
	// A non-append event with the same id replaces the artifact (final full snapshot).
	acc.apply(&domain.TaskArtifactUpdateEvent{TaskID: "t1", ContextID: "c1", Artifact: &domain.Artifact{ID: first.Artifact.ID, Parts: domain.ContentParts{domain.NewTextPart("final")}}})
	if got := acc.text(); got != "final" {
		t.Errorf("replace: text = %q", got)
	}
	if acc.taskID != "t1" || acc.contextID != "c1" {
		t.Errorf("ids not tracked")
	}
}

func TestToolActivityIsProgressNotOutput(t *testing.T) {
	acc := newAccumulator()
	call := domain.NewDataPart(map[string]any{"id": "1", "name": "k8s_get_pods"})
	call.SetMeta(partTypeKey, "function_call")
	u := acc.apply(domain.NewStatusUpdateEvent(info, domain.TaskStateWorking, domain.NewMessageForTask(domain.MessageRoleAgent, info, call)))
	if len(u.progress) != 1 || u.progress[0] != "Running `k8s_get_pods`…" {
		t.Errorf("progress = %v", u.progress)
	}
	thought := domain.NewTextPart("let me think")
	thought.SetMeta(thoughtKey, true)
	acc.apply(domain.NewArtifactEvent(info, thought, call, domain.NewTextPart("Answer")))
	if got := acc.text(); got != "Answer" {
		t.Errorf("thoughts and tool calls must not leak into the answer, got %q", got)
	}
}

func TestReplyRendersNonTextParts(t *testing.T) {
	acc := newAccumulator()
	card := domain.NewDataPart(map[string]any{"type": "AdaptiveCard"})
	card.MediaType = adaptiveCard
	data := domain.NewDataPart(map[string]any{"replicas": 3})
	link := domain.NewFileURLPart("https://example.com/report.pdf", "application/pdf")
	link.Filename = "report [final].pdf"
	unsafe := domain.NewFileURLPart("javascript:alert(1)", "text/html")
	img := domain.NewRawPart([]byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R'})
	img.MediaType = "image/png"
	acc.apply(domain.NewArtifactEvent(info, domain.NewTextPart("Here you go"), card, data, link, unsafe, img))
	acc.apply(domain.NewStatusUpdateEvent(info, domain.TaskStateCompleted, nil))

	r := acc.reply()
	if len(r.Cards) != 1 || len(r.Images) != 1 || !strings.HasPrefix(r.Images[0].DataURL, "data:image/png;base64,") {
		t.Errorf("cards/images not extracted: %+v", r)
	}
	for _, want := range []string{"Here you go", "\"replicas\": 3", "[report (final).pdf](https://example.com/report.pdf)"} {
		if !strings.Contains(r.Text, want) {
			t.Errorf("reply missing %q:\n%s", want, r.Text)
		}
	}
	if strings.Contains(r.Text, "javascript:") {
		t.Error("non-https links must be dropped")
	}
}

func TestDirectMessageAndStatusFallback(t *testing.T) {
	acc := newAccumulator()
	acc.apply(domain.NewMessage(domain.MessageRoleAgent, domain.NewTextPart("direct")))
	if acc.text() != "direct" || acc.state != domain.TaskStateCompleted {
		t.Errorf("direct message: %q %s", acc.text(), acc.state)
	}

	acc = newAccumulator()
	acc.apply(domain.NewStatusUpdateEvent(info, domain.TaskStateCompleted, domain.NewMessageForTask(domain.MessageRoleAgent, info, domain.NewTextPart("in status"))))
	if acc.text() != "in status" {
		t.Errorf("answers carried in the completed status message must be shown, got %q", acc.text())
	}
}

func TestDecodedHITLIsRetainedForPauseHandling(t *testing.T) {
	req := &domain.HITL{Type: domain.HITLAskUserRequest, ID: "r1", Questions: []domain.HITLQuestion{{Question: "Which?"}}}
	status := domain.NewMessageForTask(domain.MessageRoleAgent, info, domain.NewTextPart("Which?"))
	status.HITL = req
	acc := newAccumulator()
	acc.apply(&domain.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1",
		Status: domain.TaskStatus{State: domain.TaskStateInputRequired, Message: status}})
	if acc.status.HITL != req || !validPause(acc.status.HITL) {
		t.Fatal("the decoded pause must reach bridge pause handling")
	}
}

func TestImagesAreLimitedToRealRasterImages(t *testing.T) {
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a, 0, 0, 0, 0x0d, 'I', 'H', 'D', 'R'}
	part := func(mediaType, name string, b []byte) *domain.Part {
		p := domain.NewRawPart(b)
		p.MediaType, p.Filename = mediaType, name
		return p
	}
	acc := newAccumulator()
	acc.apply(domain.NewArtifactEvent(info,
		part("image/png", "ok.png", png),
		part("image/svg+xml", "chart.svg", []byte(`<svg xmlns="http://www.w3.org/2000/svg"><script>x</script></svg>`)),
		part("image/png", "fake.png", []byte("<html>not a png</html>")),
		part("image/jpeg", "fake.jpg", png), // declared type must match the bytes
	))
	r := acc.reply()
	if len(r.Images) != 1 || r.Images[0].Name != "ok.png" || !strings.HasPrefix(r.Images[0].DataURL, "data:image/png;base64,") {
		t.Fatalf("only the real PNG may be shown, got %+v", r.Images)
	}
	for _, name := range []string{"chart.svg", "fake.png", "fake.jpg"} {
		if !strings.Contains(r.Text, name) {
			t.Errorf("rejected image %s should be mentioned as a file that cannot be shown: %q", name, r.Text)
		}
	}
}
