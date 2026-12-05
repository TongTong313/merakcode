package memories

import (
	"sync"

	"github.com/TongTong313/merakcode/internal/engine/messages"
)

// ShortTerm stores the active conversation history of a single session.
type ShortTerm interface {
	Append(msgs ...messages.Message) error
	Messages() []messages.Message
	Replace(msgs []messages.Message) error
	Clear() error
}

// InMemory holds a concurrency-safe history. Its zero value is ready to use.
type InMemory struct {
	mu   sync.RWMutex
	msgs []messages.Message
}

func NewInMemory() *InMemory {
	return &InMemory{}
}

func (m *InMemory) Append(msgs ...messages.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, msg := range msgs {
		m.msgs = append(m.msgs, msg.Clone())
	}
	return nil
}

func (m *InMemory) Messages() []messages.Message {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return cloneMessages(m.msgs)
}

func (m *InMemory) Replace(msgs []messages.Message) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgs = cloneMessages(msgs)
	return nil
}

func (m *InMemory) Clear() error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.msgs = nil
	return nil
}

func cloneMessages(msgs []messages.Message) []messages.Message {
	out := make([]messages.Message, len(msgs))
	for i, msg := range msgs {
		out[i] = msg.Clone()
	}
	return out
}
