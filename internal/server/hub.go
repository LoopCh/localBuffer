package server

import (
	"sync"
)

// hub fans server-sent events out to the browsers watching a room.
type hub struct {
	mu    sync.Mutex
	rooms map[string]map[*subscriber]struct{}
}

type subscriber struct {
	room string
	ch   chan []byte
}

func newHub() *hub {
	return &hub{rooms: map[string]map[*subscriber]struct{}{}}
}

func (h *hub) subscribe(room string) *subscriber {
	s := &subscriber{room: room, ch: make(chan []byte, 16)}
	h.mu.Lock()
	if h.rooms[room] == nil {
		h.rooms[room] = map[*subscriber]struct{}{}
	}
	h.rooms[room][s] = struct{}{}
	h.mu.Unlock()
	return s
}

func (h *hub) unsubscribe(s *subscriber) {
	h.mu.Lock()
	if set, ok := h.rooms[s.room]; ok {
		delete(set, s)
		if len(set) == 0 {
			delete(h.rooms, s.room)
		}
	}
	h.mu.Unlock()
	close(s.ch)
}

// broadcast delivers a pre-encoded SSE frame to every subscriber of a room.
// Subscribers that cannot keep up are skipped rather than blocking the sender;
// they resynchronise on their next reconnect.
func (h *hub) broadcast(room string, frame []byte) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for s := range h.rooms[room] {
		select {
		case s.ch <- frame:
		default:
		}
	}
}

// count returns how many devices are watching a room.
func (h *hub) count(room string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.rooms[room])
}
