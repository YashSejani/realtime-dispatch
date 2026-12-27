package tracking

import (
	"testing"

	"github.com/google/uuid"
)

func TestSlowClientIsDroppedAndOthersAreNot(t *testing.T) {
	h, id := NewHub(nil), uuid.New()
	slow, fast := h.subscribe(id), h.subscribe(id)
	got := 0
	for range clientBuffer + 5 {
		h.broadcast("order:"+id.String(), `{"event":"eta","data":{}}`)
		<-fast.events
		got++
	}
	if got != clientBuffer+5 {
		t.Errorf("the fast client got %d events", got)
	}
	n := 0
	for range slow.events { // ends only because the hub closed it
		n++
	}
	if n != clientBuffer {
		t.Errorf("the slow client got %d events before it was dropped, want %d", n, clientBuffer)
	}
	h.unsubscribe(id, slow) // the handler still does this; it must be harmless
	h.unsubscribe(id, fast)
	if len(h.clients) != 0 {
		t.Error("streams left behind")
	}
}

func TestEventsReachOnlyTheirOwnOrder(t *testing.T) {
	h, mine, other := NewHub(nil), uuid.New(), uuid.New()
	c := h.subscribe(mine)
	h.broadcast("order:"+other.String(), `{"event":"eta","data":{}}`)
	h.broadcast("order:not-an-id", `{}`)
	h.broadcast("order:"+mine.String(), `not json`)
	if len(c.events) != 0 {
		t.Error("got an event of another order")
	}
}

func TestShutdownEndsStreams(t *testing.T) {
	h, id := NewHub(nil), uuid.New()
	before := h.subscribe(id)
	h.endAll(true)
	after := h.subscribe(id)
	for _, c := range []*client{before, after} {
		if _, open := <-c.events; open {
			t.Error("the stream is still open")
		}
	}
}
