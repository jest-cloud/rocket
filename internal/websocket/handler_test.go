package websocket

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"github.com/jest-cloud/rocket/internal/types"
)

// burstSchema streams many results per subscription at once, so two
// subscriptions on one connection write concurrently.
type burstSchema struct{ results int }

func (s burstSchema) Subscribe(ctx context.Context, _ types.Request) (<-chan *types.Result, *types.Result) {
	out := make(chan *types.Result)
	go func() {
		defer close(out)
		for i := 0; i < s.results; i++ {
			select {
			case out <- &types.Result{Executed: true, Data: map[string]interface{}{"n": i}}:
			case <-ctx.Done():
				return
			}
		}
	}()
	return out, nil
}

// Regression: concurrent subscription writes panicked with "concurrent write
// to websocket connection" and killed the service. Run with -race.
func TestConcurrentSubscriptionsShareOneWriter(t *testing.T) {
	const perSubscription = 200
	server := httptest.NewServer(Handler(burstSchema{results: perSubscription}))
	defer server.Close()

	dialer := websocket.Dialer{Subprotocols: []string{SubprotocolGraphQLTransportWS}}
	conn, _, err := dialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()

	send := func(msg Message) {
		if err := conn.WriteJSON(msg); err != nil {
			t.Fatal(err)
		}
	}
	send(ConnectionInitMessage())
	payload, _ := json.Marshal(SubscribePayload{Query: "subscription { a }"})
	send(Message{ID: "count", Type: MessageTypeSubscribe, Payload: payload})
	send(Message{ID: "received", Type: MessageTypeSubscribe, Payload: payload})

	next := map[string]int{}
	completed := map[string]bool{}
	_ = conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	for len(completed) < 2 {
		var msg Message
		if err := conn.ReadJSON(&msg); err != nil {
			t.Fatalf("read after %v next / %v complete: %v", next, completed, err)
		}
		switch msg.Type {
		case MessageTypeNext:
			next[msg.ID]++
		case MessageTypeComplete:
			completed[msg.ID] = true
		}
	}
	if next["count"] != perSubscription || next["received"] != perSubscription {
		t.Fatalf("next messages = %v, want %d each", next, perSubscription)
	}
}
