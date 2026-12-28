package teams

import (
	"context"
	"sync/atomic"
	"testing"
	"time"
)

type cancelSinkConnector struct {
	sends atomic.Int32
}

func (c *cancelSinkConnector) SendToConversation(context.Context, string, string, *Activity) (string, error) {
	c.sends.Add(1)
	return "stream", nil
}

func (c *cancelSinkConnector) ReplyToActivity(context.Context, string, string, string, *Activity) (string, error) {
	return "reply", nil
}

func (c *cancelSinkConnector) UpdateActivity(context.Context, string, string, string, *Activity) error {
	return nil
}

func TestSinkStopsStreamingWhenTurnContextIsCanceled(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	connector := &cancelSinkConnector{}
	sink := NewSink(ctx, SinkOptions{Connector: connector, Stream: true, Interval: time.Hour})

	sink.Partial("partial")
	sink.halt()

	if got := connector.sends.Load(); got != 0 {
		t.Fatalf("canceled turn context caused %d streaming sends", got)
	}
}
