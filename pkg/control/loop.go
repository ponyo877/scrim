// Package control holds the loop that every controller runs.
//
// A controller is two things. One is a judgement about a single resource: a
// pure function that lives in the controller's own package. The other is
// deciding when to make that judgement again, which is the same for all of
// them and lives here: after a change that may matter, and for everything
// now and then, in case a change was missed.
//
// Upstream counterpart: the informer event handlers and worker queues that
// each Agones controller sets up in its NewController.
package control

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/ponyo877/scrim/pkg/queue"
	"github.com/ponyo877/scrim/pkg/store"
)

// Watch is one kind of resource a controller wants to hear about.
type Watch struct {
	// Subscribe starts delivering the changes of that kind.
	Subscribe func() (events <-chan store.Event, cancel func())
	// Keys names what has to be looked at again after a change. Leave it
	// nil when a change may concern everything the controller owns.
	Keys func(store.Event) []store.Key
}

// Self is the Keys function for "a change concerns the changed resource".
func Self(e store.Event) []store.Key {
	return []store.Key{e.Key}
}

// Later is what a Sync returns when it went well, but has to look at the
// resource again after the time given, and nothing may change to make it:
// a delay that the controller waits out. It is not a failure.
//
// Upstream: workerqueue.EnqueueAfter.
type Later time.Duration

func (l Later) Error() string {
	return fmt.Sprintf("look again in %s", time.Duration(l))
}

// Loop looks at resources one at a time, whenever they may need attention.
type Loop struct {
	// Sync looks at one resource and does what it needs. An error means
	// "try again later", soon; Later asks for a time of its own.
	Sync func(ctx context.Context, key store.Key) error
	// All lists every resource the controller is responsible for.
	All func() []store.Key
	// Resync is how often everything is looked at again.
	Resync time.Duration
}

// Controller is anything that has a Loop: something to look at, and
// changes that say when.
type Controller interface {
	Loop() (Loop, []Watch)
}

// Run runs a controller's Loop until ctx is done.
func Run(ctx context.Context, c Controller) {
	loop, watches := c.Loop()
	loop.Run(ctx, watches...)
}

// Run works until ctx is done. It begins by queueing everything, before
// anything else runs: what was there before the loop started is looked at
// first, and at a moment that does not depend on which goroutine is quick.
func (l Loop) Run(ctx context.Context, watches ...Watch) {
	q := queue.New[store.Key]()
	l.addAll(q)
	for _, w := range watches {
		go l.follow(ctx, q, w)
	}
	go l.resync(ctx, q)
	q.Run(ctx, l.sync(q))
}

// sync is Sync, which queues the resource again when Sync asks for Later.
func (l Loop) sync(q *queue.Queue[store.Key]) func(context.Context, store.Key) error {
	return func(ctx context.Context, key store.Key) error {
		err := l.Sync(ctx, key)
		if later, ok := errors.AsType[Later](err); ok {
			q.AddAfter(key, time.Duration(later))
			return nil
		}
		return err
	}
}

// follow keeps one Watch feeding the queue until ctx is done. The store
// ends a subscription that falls too far behind, and the changes lost with
// it may concern anything. So every subscription, the first included,
// begins by queueing everything.
func (l Loop) follow(ctx context.Context, q *queue.Queue[store.Key], w Watch) {
	for ctx.Err() == nil {
		events, cancel := w.Subscribe()
		l.addAll(q)
		l.feed(ctx, q, events, w.Keys)
		cancel()
	}
}

// feed turns the changes of one kind into queue entries, for as long as
// the subscription lasts.
func (l Loop) feed(ctx context.Context, q *queue.Queue[store.Key], events <-chan store.Event, keys func(store.Event) []store.Key) {
	for {
		select {
		case <-ctx.Done():
			return
		case e, open := <-events:
			if !open {
				return
			}
			l.add(q, e, keys)
		}
	}
}

func (l Loop) add(q *queue.Queue[store.Key], e store.Event, keys func(store.Event) []store.Key) {
	if keys == nil {
		l.addAll(q)
		return
	}
	for _, key := range keys(e) {
		q.Add(key)
	}
}

func (l Loop) addAll(q *queue.Queue[store.Key]) {
	for _, key := range l.All() {
		q.Add(key)
	}
}

// resync queues everything every Resync.
func (l Loop) resync(ctx context.Context, q *queue.Queue[store.Key]) {
	tick := time.NewTicker(l.Resync)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			l.addAll(q)
		}
	}
}
