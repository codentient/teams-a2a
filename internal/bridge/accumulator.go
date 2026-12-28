package bridge

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/codentient/teams-a2a/internal/domain"
)

const (
	partTypeKey   = "kagent.dev/a2a/part-type"
	thoughtKey    = "kagent.dev/a2a/thought"
	adkTypeKey    = "adk_type" // older ADK-based runtimes
	adaptiveCard  = "application/vnd.microsoft.card.adaptive"
	maxDataRender = 4000
	maxImageBytes = 1 << 20
)

// artifactBuf holds one artifact. Streamed text chunks are appended to tail (a builder, so a
// long answer costs linear time) and become a part only when a non-text part follows or the
// parts are read (security review L2).
type artifactBuf struct {
	id       domain.ArtifactID
	parts    domain.ContentParts
	tail     *strings.Builder
	tailTmpl *domain.Part // the first chunk of the trailing text, whose metadata it keeps
	bytes    int          // text bytes held, for the answer size limit
}

func (b *artifactBuf) flush() {
	if b.tail == nil {
		return
	}
	merged := *b.tailTmpl
	merged.Content = domain.Text(b.tail.String())
	b.parts = append(b.parts, &merged)
	b.tail, b.tailTmpl = nil, nil
}

// all returns the parts including the trailing text, without changing the buffer.
func (b *artifactBuf) all() domain.ContentParts {
	if b.tail == nil {
		return b.parts
	}
	merged := *b.tailTmpl
	merged.Content = domain.Text(b.tail.String())
	return append(b.parts[:len(b.parts):len(b.parts)], &merged)
}

// accumulator folds a stream of domain events into the latest view of a turn.
type accumulator struct {
	taskID    string
	contextID string
	state     domain.TaskState
	status    *domain.Message
	direct    *domain.Message
	order     []domain.ArtifactID
	artifacts map[domain.ArtifactID]*artifactBuf
	// version changes whenever the visible text may have changed, so a stream of chunks does
	// not need the full text rebuilt per event to know.
	version int
	// size is the number of text bytes received in artifacts.
	size int
}

func newAccumulator() *accumulator {
	return &accumulator{artifacts: map[domain.ArtifactID]*artifactBuf{}}
}

// update describes what changed after applying one event.
type update struct {
	textChanged bool
	progress    []string
}

func toolActivity(p *domain.Part) (kind, name string, ok bool) {
	kind, _ = p.Metadata[partTypeKey].(string)
	if kind == "" {
		kind, _ = p.Metadata[adkTypeKey].(string)
	}
	if kind != "function_call" && kind != "function_response" {
		return "", "", false
	}
	if m, isMap := p.Data().(map[string]any); isMap {
		name, _ = m["name"].(string)
	}
	return kind, name, true
}

func isThought(p *domain.Part) bool {
	v, _ := p.Metadata[thoughtKey].(bool)
	return v
}

// progressFrom turns tool activity and status chatter into short informative lines.
func progressFrom(parts domain.ContentParts) []string {
	var out []string
	for _, p := range parts {
		if kind, name, ok := toolActivity(p); ok {
			if name == "" {
				name = "a tool"
			} else {
				name = "`" + name + "`"
			}
			if kind == "function_call" {
				out = append(out, "Running "+name+"…")
			} else {
				out = append(out, "Finished "+name+".")
			}
			continue
		}
		if isThought(p) {
			out = append(out, "Thinking…")
			continue
		}
		if t := strings.TrimSpace(p.Text()); t != "" {
			out = append(out, truncate(t, 200))
		}
	}
	return out
}

func (a *accumulator) apply(ev domain.Event) update {
	var u update
	before := a.version
	switch e := ev.(type) {
	case *domain.Message:
		a.version++
		a.direct = e
		if e.ContextID != "" {
			a.contextID = e.ContextID
		}
		a.state = domain.TaskStateCompleted
	case *domain.Task:
		a.applyTask(e)
	case *domain.TaskStatusUpdateEvent:
		a.taskID, a.contextID = string(e.TaskID), e.ContextID
		if e.Status.State == domain.TaskStateCompleted {
			a.version++ // the status message can become the answer
		}
		a.state = e.Status.State
		a.status = e.Status.Message
		if e.Status.State == domain.TaskStateWorking && e.Status.Message != nil {
			u.progress = progressFrom(e.Status.Message.Parts)
		}
	case *domain.TaskArtifactUpdateEvent:
		a.taskID, a.contextID = string(e.TaskID), e.ContextID
		if e.Artifact != nil {
			for _, p := range e.Artifact.Parts {
				if _, _, ok := toolActivity(p); ok || isThought(p) {
					u.progress = append(u.progress, progressFrom(domain.ContentParts{p})...)
				}
			}
			a.applyArtifact(e.Artifact, e.Append)
		}
	}
	u.textChanged = a.version != before
	return u
}

func (a *accumulator) applyTask(t *domain.Task) {
	a.version++
	a.taskID, a.contextID = string(t.ID), t.ContextID
	a.state = t.Status.State
	a.status = t.Status.Message
	if len(t.Artifacts) > 0 {
		a.order, a.artifacts, a.size = nil, map[domain.ArtifactID]*artifactBuf{}, 0
		for _, art := range t.Artifacts {
			a.applyArtifact(art, false)
		}
	}
}

func (a *accumulator) applyArtifact(art *domain.Artifact, appendParts bool) {
	buf, ok := a.artifacts[art.ID]
	if !ok {
		buf = &artifactBuf{id: art.ID}
		a.artifacts[art.ID] = buf
		a.order = append(a.order, art.ID)
	}
	if !appendParts {
		a.size -= buf.bytes
		buf.parts, buf.tail, buf.tailTmpl, buf.bytes = nil, nil, nil, 0
	}
	for _, p := range art.Parts {
		if txt := p.Text(); txt != "" {
			buf.bytes += len(txt)
			a.size += len(txt)
			if !isThought(p) {
				a.version++
				// Streaming text chunks are merged into the trailing text part.
				if buf.tail == nil {
					buf.tail, buf.tailTmpl = &strings.Builder{}, p
				}
				buf.tail.WriteString(txt)
				continue
			}
		}
		buf.flush()
		buf.parts = append(buf.parts, p)
		if visible(p) {
			a.version++
		}
	}
}

// outputParts are the parts that make up the user-visible answer.
func (a *accumulator) outputParts() domain.ContentParts {
	var parts domain.ContentParts
	for _, id := range a.order {
		parts = append(parts, a.artifacts[id].all()...)
	}
	if len(parts) == 0 && a.direct != nil {
		parts = a.direct.Parts
	}
	if len(parts) == 0 && a.state == domain.TaskStateCompleted && a.status != nil {
		parts = a.status.Parts
	}
	return parts
}

func visible(p *domain.Part) bool {
	if _, _, ok := toolActivity(p); ok {
		return false
	}
	return !isThought(p)
}

func (a *accumulator) text() string {
	var b strings.Builder
	for _, p := range a.outputParts() {
		if !visible(p) {
			continue
		}
		if t := p.Text(); t != "" {
			if b.Len() > 0 {
				b.WriteString("\n\n")
			}
			b.WriteString(t)
		}
	}
	return b.String()
}

// statusText is the human-readable text of the latest status message.
func (a *accumulator) statusText() string {
	if a.status == nil {
		return ""
	}
	var lines []string
	for _, p := range a.status.Parts {
		if visible(p) && strings.TrimSpace(p.Text()) != "" {
			lines = append(lines, p.Text())
		}
	}
	return strings.Join(lines, "\n")
}

// reply renders the complete answer, including non-text parts.
func (a *accumulator) reply() domain.Reply {
	var r domain.Reply
	var text []string
	for _, p := range a.outputParts() {
		if !visible(p) {
			continue
		}
		switch c := p.Content.(type) {
		case domain.Text:
			if s := string(c); strings.TrimSpace(s) != "" {
				text = append(text, s)
			}
		case domain.Data:
			if p.MediaType == adaptiveCard {
				r.Cards = append(r.Cards, c.Value)
				continue
			}
			b, err := json.MarshalIndent(c.Value, "", "  ")
			if err == nil {
				text = append(text, "```json\n"+truncate(string(b), maxDataRender)+"\n```")
			}
		case domain.URL:
			if u, err := url.Parse(string(c)); err == nil && u.Scheme == "https" {
				label := p.Filename
				if label == "" {
					label = string(c)
				}
				text = append(text, fmt.Sprintf("[%s](%s)", escapeLinkText(label), u.String()))
			}
		case domain.Raw:
			if mt, ok := safeImage(p.MediaType, c); ok {
				r.Images = append(r.Images, domain.Image{
					MediaType: mt,
					Name:      p.Filename,
					DataURL:   "data:" + mt + ";base64," + base64.StdEncoding.EncodeToString(c),
				})
			} else {
				name := p.Filename
				if name == "" {
					name = "file"
				}
				text = append(text, fmt.Sprintf("_(The agent returned a file, %s, that cannot be shown here.)_", escapeLinkText(name)))
			}
		}
	}
	r.Text = strings.Join(text, "\n\n")
	return r
}

// safeImage accepts PNG, JPEG, GIF and WebP whose bytes match the declared type. Other image
// types (SVG can carry script and external references) and mislabelled data are not shown.
func safeImage(mediaType string, b []byte) (string, bool) {
	mt := strings.ToLower(strings.TrimSpace(strings.SplitN(mediaType, ";", 2)[0]))
	switch mt {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		return "", false
	}
	if len(b) == 0 || len(b) > maxImageBytes || http.DetectContentType(b) != mt {
		return "", false
	}
	return mt, true
}

func escapeLinkText(s string) string {
	return strings.NewReplacer("[", "(", "]", ")", "\n", " ").Replace(s)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	cut := n
	for cut > 0 && !utf8Boundary(s, cut) {
		cut--
	}
	return s[:cut] + "…"
}

func utf8Boundary(s string, i int) bool { return i >= len(s) || s[i]&0xC0 != 0x80 }
