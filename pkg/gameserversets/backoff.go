package gameserversets

import (
	"sync"
	"time"

	agonesv1 "agones.dev/agones/pkg/apis/agones/v1"
)

// A GameServer that fails before it is Ready will likely fail again: an
// image that crashes as it starts, a port the game cannot bind. Replacing
// each one at once would make and break GameServers as fast as the set can
// create them. So a set whose GameServers keep failing keeps the failed
// ones for a while, counted as if they were up, and longer each time. It
// stops once one of its GameServers makes it to Ready.
//
// Upstream: pkg/gameserversets/unhealthy_backoff.go, since Agones 1.63.
const (
	// backoffBase is the first delay, and also how long after its first
	// failure a set replaces failed GameServers at once.
	backoffBase = 10 * time.Second
	// backoffMax is the longest delay.
	backoffMax = 5 * time.Minute
)

// backoff is the delay of every set that has failed lately. It is kept in
// memory only, as upstream's is: after a restart every set starts again.
type backoff struct {
	mu   sync.Mutex
	sets map[string]*setBackoff // by namespace/name
	// longest is the longest delay. A set that goes twice as long without a
	// new failure starts again with none.
	longest time.Duration
}

// setBackoff is the delay of one set.
type setBackoff struct {
	delay       time.Duration
	lastStep    time.Time       // when delay last grew
	lastFailure time.Time       // the newest failure seen so far
	usable      map[string]bool // the GameServers that were up at lastFailure
}

// seen is what delay needs to know about a set's GameServers.
type seen struct {
	latest time.Time       // the newest failure before Ready; zero if none
	usable map[string]bool // Ready, Reserved or Allocated
}

func newBackoff(longest time.Duration) *backoff {
	return &backoff{sets: map[string]*setBackoff{}, longest: longest}
}

// delay notes what has failed among the GameServers of set and returns how
// long to keep a GameServer that failed before Ready.
//
// Upstream: unhealthyBackoff.observe.
func (b *backoff) delay(set *agonesv1.GameServerSet, servers []*agonesv1.GameServer, now time.Time) time.Duration {
	key := set.Namespace + "/" + set.Name
	look := lookAt(servers)
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.sets[key]
	switch {
	case s == nil && look.latest.IsZero():
		return 0
	case s != nil && s.over(look, now, 2*b.longest):
		delete(b.sets, key)
		return 0
	case s == nil || look.latest.Sub(s.lastFailure) > 2*b.longest:
		// The first failure, or the first after a long quiet: no delay yet.
		s = &setBackoff{lastStep: now}
		b.sets[key] = s
	}
	s.note(look, now, b.longest)
	return s.delay
}

// forget drops the delay of a set that is gone.
func (b *backoff) forget(namespace, name string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.sets, namespace+"/"+name)
}

// over reports whether the set has stopped failing: a GameServer that was
// not up at the last failure is up now, or there has been no failure for
// quiet.
func (s *setBackoff) over(look seen, now time.Time, quiet time.Duration) bool {
	for name := range look.usable {
		if !s.usable[name] {
			return true
		}
	}
	return look.latest.IsZero() && now.Sub(s.lastFailure) > quiet
}

// note takes in a new failure. The delay doubles at most once per delay,
// so that GameServers failing together count as one failure.
func (s *setBackoff) note(look seen, now time.Time, longest time.Duration) {
	if !look.latest.After(s.lastFailure) {
		return
	}
	if now.Sub(s.lastStep) >= max(s.delay, backoffBase) {
		s.delay = min(max(s.delay*2, backoffBase), longest)
		s.lastStep = now
	}
	s.lastFailure = look.latest
	s.usable = look.usable
}

func lookAt(servers []*agonesv1.GameServer) seen {
	look := seen{usable: map[string]bool{}}
	for _, gs := range servers {
		if gs.IsBeingDeleted() {
			continue
		}
		if gs.IsActive() {
			look.usable[gs.Name] = true
		}
		if at, ok := failedBeforeReady(gs); ok && at.After(look.latest) {
			look.latest = at
		}
	}
	return look
}

// failedBeforeReady returns when gs became Unhealthy, if it did before it
// was Ready. The GameServer controller notes the moment in an annotation.
func failedBeforeReady(gs *agonesv1.GameServer) (time.Time, bool) {
	if gs.Status.State != agonesv1.GameServerStateUnhealthy {
		return time.Time{}, false
	}
	at, err := time.Parse(time.RFC3339, gs.Annotations[agonesv1.GameServerUnhealthyBeforeReadyAtAnnotation])
	return at, err == nil
}

// keptFor returns how much longer gs is kept under delay. Zero or less
// means it is replaced now.
//
// Upstream: unhealthyDelayRemaining.
func keptFor(gs *agonesv1.GameServer, delay time.Duration, now time.Time) time.Duration {
	at, ok := failedBeforeReady(gs)
	if !ok || delay <= 0 {
		return 0
	}
	return at.Add(delay).Sub(now)
}

// nextDue returns how long until the first kept GameServer is due to be
// replaced; zero if none is kept. Nothing changes when that time comes, so
// the controller has to look again by itself.
//
// Upstream: nextUnhealthyDelayEnd.
func nextDue(servers []*agonesv1.GameServer, delay time.Duration, now time.Time) time.Duration {
	var next time.Duration
	for _, gs := range servers {
		if gs.IsBeingDeleted() {
			continue
		}
		if left := keptFor(gs, delay, now); left > 0 && (next == 0 || left < next) {
			next = left
		}
	}
	return next
}
