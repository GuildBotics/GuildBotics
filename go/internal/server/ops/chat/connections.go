package chat

import (
	"context"
	"sync"

	"guildbotics/go/internal/integrations"
)

// Connections fans out one provider connection to its subscribed members.
type Connections struct {
	mu     sync.Mutex
	groups map[string]*connection
}

type connection struct {
	failed      chan struct{}
	listener    integrations.EventListener
	wake        chan struct{}
	subscribers map[*subscriber]struct{}
}

type subscriber struct {
	integrations.EventListener
	parent  *Connections
	key     string
	group   *connection
	wake    func()
	pending []integrations.ChatEvent
}

func (c *Connections) subscribe(ctx context.Context, factory *integrations.Factory, wake func()) (*subscriber, error) {
	key, err := factory.ListenerKey()
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	group := c.groups[key]
	if group == nil {
		group = &connection{failed: make(chan struct{}), wake: make(chan struct{}, 1), subscribers: map[*subscriber]struct{}{}}
		group.listener, err = factory.EventListener(func() {
			select {
			case group.wake <- struct{}{}:
			default:
			}
		})
		if err != nil {
			return nil, err
		}
		if err := group.listener.Start(ctx); err != nil {
			return nil, err
		}
		if c.groups == nil {
			c.groups = map[string]*connection{}
		}
		c.groups[key] = group
		go c.broadcast(ctx, group)
	}
	sub := &subscriber{EventListener: group.listener, parent: c, key: key, group: group, wake: wake}
	group.subscribers[sub] = struct{}{}
	return sub, nil
}

func (c *Connections) broadcast(ctx context.Context, group *connection) {
	defer func() {
		if recover() != nil {
			close(group.failed)
		}
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-group.wake:
			events := group.listener.DrainEvents()
			c.mu.Lock()
			for sub := range group.subscribers {
				sub.pending = append(sub.pending, events...)
				sub.wake()
			}
			c.mu.Unlock()
		}
	}
}

func (s *subscriber) DrainEvents() []integrations.ChatEvent {
	s.parent.mu.Lock()
	defer s.parent.mu.Unlock()
	events := s.pending
	s.pending = nil
	return events
}

func (s *subscriber) Stop(ctx context.Context) error {
	s.parent.mu.Lock()
	delete(s.group.subscribers, s)
	last := len(s.group.subscribers) == 0
	if last {
		delete(s.parent.groups, s.key)
	}
	s.parent.mu.Unlock()
	if last {
		return s.EventListener.Stop(ctx)
	}
	return nil
}
