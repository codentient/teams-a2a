package bridge

import (
	"context"
	"iter"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/codentient/teams-a2a/internal/domain"
	"github.com/codentient/teams-a2a/internal/identity"
	"github.com/codentient/teams-a2a/internal/store/memory"
)

// Security review L2: streamed answers must cost linear time, not quadratic.
func TestAccumulatorIsLinearInStreamedChunks(t *testing.T) {
	run := func(n int) time.Duration {
		acc := newAccumulator()
		start := time.Now()
		var id domain.ArtifactID = "a"
		for i := range n {
			acc.apply(&domain.TaskArtifactUpdateEvent{TaskID: "t", ContextID: "c", Append: i > 0,
				Artifact: &domain.Artifact{ID: id, Parts: domain.ContentParts{domain.NewTextPart(strings.Repeat("x", 16))}}})
		}
		if got := len(acc.text()); got != n*16 {
			t.Fatalf("text length %d, want %d", got, n*16)
		}
		return time.Since(start)
	}
	run(2_000) // warm up
	small, large := run(10_000), run(40_000)
	if ratio := float64(large) / float64(small); ratio > 8 {
		t.Fatalf("4x the chunks took %.1fx the time (%v vs %v); expected roughly linear", ratio, small, large)
	}
}

// Merging must keep the observable behaviour: chunks merge, thoughts stay separate.
func TestAccumulatorMergeKeepsThoughtsSeparate(t *testing.T) {
	acc := newAccumulator()
	first := domain.NewArtifactEvent(info, domain.NewTextPart("a"))
	acc.apply(first)
	th := domain.NewTextPart("thinking")
	th.SetMeta(thoughtKey, true)
	acc.apply(domain.NewArtifactUpdateEvent(info, first.Artifact.ID, domain.NewTextPart("b")))
	acc.apply(domain.NewArtifactUpdateEvent(info, first.Artifact.ID, th))
	acc.apply(domain.NewArtifactUpdateEvent(info, first.Artifact.ID, domain.NewTextPart("c")))
	acc.apply(domain.NewArtifactUpdateEvent(info, first.Artifact.ID, domain.NewTextPart("d")))
	if got := acc.text(); got != "ab\n\ncd" {
		t.Fatalf("text = %q, want %q", got, "ab\n\ncd")
	}
}

type countingSink struct {
	fakeSink
	mu       sync.Mutex
	partials int
}

func (s *countingSink) Partial(string) { s.mu.Lock(); s.partials++; s.mu.Unlock() }

type chunkAgent struct {
	fakeAgent
	n, size int
}

func (a *chunkAgent) Stream(_ context.Context, _ identity.User, m *domain.Message) iter.Seq2[domain.Event, error] {
	return func(yield func(domain.Event, error) bool) {
		info := domain.TaskInfo{TaskID: "t1", ContextID: "c1"}
		first := domain.NewArtifactEvent(info, domain.NewTextPart(strings.Repeat("y", a.size)))
		if !yield(first, nil) {
			return
		}
		for range a.n - 1 {
			if !yield(domain.NewArtifactUpdateEvent(info, first.Artifact.ID, domain.NewTextPart(strings.Repeat("y", a.size))), nil) {
				return
			}
		}
		yield(&domain.TaskStatusUpdateEvent{TaskID: "t1", ContextID: "c1", Status: domain.TaskStatus{State: domain.TaskStateCompleted}}, nil)
	}
}

func TestPartialUpdatesAreThrottled(t *testing.T) {
	ag := &chunkAgent{n: 5000, size: 8}
	st := memory.NewMemory(time.Hour, 10)
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute})
	sink := &countingSink{}
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: identity.User{ID: "u"}, Text: "go"}, sink)
	if sink.partials > 50 {
		t.Fatalf("5000 chunks produced %d partial renders; they should be throttled", sink.partials)
	}
	if len(sink.finals) != 1 || len(sink.finals[0].Text) != 5000*8 {
		t.Fatalf("the final answer must hold the whole text, got %d finals", len(sink.finals))
	}
}

func TestOversizedAnswerIsStopped(t *testing.T) {
	ag := &chunkAgent{n: 100, size: 16 << 10} // 1.6 MiB
	st := memory.NewMemory(time.Hour, 10)
	b := New(Options{Sessions: st, Locks: st, Agent: ag, TurnTimeout: time.Minute})
	sink := &countingSink{}
	_ = b.Handle(context.Background(), domain.Turn{SessionKey: "s", User: identity.User{ID: "u"}, Text: "go"}, sink)
	if len(ag.canceled) != 1 || ag.canceled[0] != "t1" {
		t.Fatalf("the agent task should be cancelled when the answer exceeds the limit, canceled=%v", ag.canceled)
	}
	if len(sink.finals) != 1 || !sink.finals[0].IsError || !strings.Contains(sink.finals[0].Text, "too long") {
		t.Fatalf("the user should be told the answer was too long")
	}
	if n := len(sink.finals[0].Text); n > 64<<10 {
		t.Fatalf("the final message must be bounded, got %d bytes", n)
	}
}
