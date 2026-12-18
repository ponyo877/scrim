package gameservers

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	agonesv1 "agones.dev/agones/pkg/apis/agones/v1"
	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	scrimv1 "github.com/ponyo877/scrim/pkg/apis/scrim/v1"
	"github.com/ponyo877/scrim/pkg/control"
	"github.com/ponyo877/scrim/pkg/events"
	"github.com/ponyo877/scrim/pkg/scheduling"
	"github.com/ponyo877/scrim/pkg/store"
)

const (
	// resyncPeriod is how often every GameServer is looked at again, in case
	// a change notification was missed.
	resyncPeriod = 30 * time.Second
	// Kind is the name GameServers go by in manifests and in the event history.
	Kind = "GameServer"
	// LastAllocatedAnnotation records when a GameServer was last allocated.
	// Same key as upstream's gameserverallocations.LastAllocatedAnnotationKey.
	LastAllocatedAnnotation = "agones.dev/last-allocated"
	// LastCountsChangeAnnotation names the last change to Counters and Lists
	// made through the SDK. The sidecar sends a change again when the answer
	// got lost; the name keeps it from being made twice.
	LastCountsChangeAnnotation = "scrim/last-counts-change"
	// LastRequestAnnotation names the last request for a state that a game
	// server made through the SDK and that was carried out. The sidecar
	// sends a request again when the answer got lost. Carried out twice, a
	// Ready would take back a game server that a matchmaker was given in
	// between, players and all.
	LastRequestAnnotation = "scrim/last-request"
)

// Report is an Event that an agent or a sidecar saw happen to a GameServer.
type Report struct {
	Namespace string
	Name      string
	// UID, when set, says which GameServer of that name is meant. One made
	// later under the same name is another GameServer: what an agent saw
	// happen to the first one's containers says nothing about it.
	UID   types.UID
	Event Event
	// Reserve is how long an SDKReserve lasts. Zero means until told otherwise.
	Reserve time.Duration
	// Detail is what the reporter knows of the cause, for the event history:
	// for CreateFailed, what Docker said. It may be empty.
	Detail string
	// ID, when set, names the request of a game server that the Report
	// passes on. One that arrives a second time is carried out only once:
	// see LastRequestAnnotation.
	ID string
}

// about reports whether gs is the GameServer the Report speaks of.
func (r Report) about(gs *agonesv1.GameServer) bool {
	return r.UID == "" || r.UID == gs.UID
}

// repeats reports whether gs has carried the Report out already.
func (r Report) repeats(gs *agonesv1.GameServer) bool {
	return r.ID != "" && gs.Annotations[LastRequestAnnotation] == r.ID
}

// maxDetail is how much of a Report's detail the event history keeps.
const maxDetail = 300

// message is the line the event history gets for a move out of from.
func (r Report) message(from agonesv1.GameServerState) string {
	message := fmt.Sprintf("%s: was %s", r.Event, from)
	if detail := brief(r.Detail); detail != "" {
		message += ": " + detail
	}
	return message
}

// brief makes a detail fit one line of the event history. It comes from
// another machine, which had it from Docker, so it may be long and have line
// breaks. Of a long one the two ends are kept: an error names what was tried
// first and the cause last.
func brief(detail string) string {
	line := []rune(strings.Join(strings.Fields(detail), " "))
	if len(line) <= maxDetail {
		return string(line)
	}
	half := maxDetail / 2
	return string(line[:half]) + " ... " + string(line[len(line)-half:])
}

// Controller owns the state of every GameServer.
type Controller struct {
	servers store.Typed[*agonesv1.GameServer]
	nodes   store.Typed[*scrimv1.Node]
	events  *events.Recorder
	now     func() time.Time
	// Entered, when set, is told about every state a GameServer enters.
	// It is how the metrics learn of transitions.
	Entered func(gs *agonesv1.GameServer, state agonesv1.GameServerState)
	// waiting holds the GameServers that found no node, and why, so that
	// the reason is recorded once and not on every pass. Only the sync loop
	// touches it.
	waiting map[store.Key]string
	// heard holds every node as it was when last heard of, to tell a change
	// from a sign of life. Only what follows the nodes touches it.
	heard map[string]*scrimv1.Node
}

// thoseWaiting is the key under which the GameServers without a node are
// looked at: all of them in one pass, see placeWaiting. No GameServer has
// this key, because none is without a name.
var thoseWaiting = store.Key{Kind: store.GameServers}

// NewController returns a Controller working on s. History goes to recorder,
// which may be nil.
func NewController(s *store.Store, recorder *events.Recorder) *Controller {
	return &Controller{
		servers: store.GameServersOf(s),
		nodes:   store.NodesOf(s),
		events:  recorder,
		now:     s.Now,
		waiting: map[store.Key]string{},
		heard:   map[string]*scrimv1.Node{},
	}
}

// Loop says what the controller looks at, and when. Run runs it; a test may
// step through it with a control.Stepper instead.
func (c *Controller) Loop() (control.Loop, []control.Watch) {
	return control.Loop{Sync: c.sync, All: c.all, Resync: resyncPeriod}, []control.Watch{
		{Subscribe: c.servers.Watch, Keys: afterServerChange},
		{Subscribe: c.nodes.Watch, Keys: c.afterNodeChange},
	}
}

// Run keeps GameServers moving until ctx is done.
func (c *Controller) Run(ctx context.Context) {
	control.Run(ctx, c)
}

// afterServerChange names what to look at after a GameServer changed:
// itself, and those that wait for a node when it is one of them. One that
// is gone has left room on its node, which any of them may use.
func afterServerChange(e store.Event) []store.Key {
	switch {
	case e.Type == store.Deleted:
		return []store.Key{thoseWaiting}
	case e.Object.(*agonesv1.GameServer).Status.NodeName == "":
		return []store.Key{e.Key, thoseWaiting}
	}
	return control.Self(e)
}

// afterNodeChange names what to look at after a node changed: those that
// wait for a node, which may have room now, and the GameServers on it that
// are being deleted, which are dropped when its agent cannot be reached.
//
// Every node says that it is still there every few seconds, and that is a
// change to its record too. It concerns no GameServer. Looking at all of
// them each time would be work in proportion to nodes times GameServers,
// for ever, with nothing going on.
func (c *Controller) afterNodeChange(e store.Event) []store.Key {
	node := e.Object.(*scrimv1.Node)
	was := c.heard[node.Name]
	c.heard[node.Name] = node
	if e.Type == store.Deleted {
		delete(c.heard, node.Name)
	} else if onlyASignOfLife(was, node) {
		return nil
	}
	keys := []store.Key{thoseWaiting}
	for _, gs := range store.OnNode(c.servers, node.Name) {
		if StageOf(gs) == Leaving {
			keys = append(keys, store.KeyOf(store.GameServers, gs))
		}
	}
	return keys
}

// onlyASignOfLife reports whether a node differs from what it was in
// nothing but the time it was last heard from.
func onlyASignOfLife(was, node *scrimv1.Node) bool {
	if was == nil {
		return false
	}
	before, after := was.Status, node.Status
	before.LastHeartbeatTime, after.LastHeartbeatTime = metav1.Time{}, metav1.Time{}
	return apiequality.Semantic.DeepEqual(was.Spec, node.Spec) && apiequality.Semantic.DeepEqual(before, after)
}

func (c *Controller) all() []store.Key {
	keys := []store.Key{thoseWaiting}
	for _, gs := range c.servers.View("") {
		keys = append(keys, store.KeyOf(store.GameServers, gs))
	}
	return keys
}

// sync is the execution half of the sync loop: it reports the Event that
// decide (lifecycle.go) chose. Placed is not reported here, for one
// GameServer: placeWaiting does that for all that wait, under a key of its
// own.
func (c *Controller) sync(_ context.Context, key store.Key) error {
	if key == thoseWaiting {
		return c.placeWaiting()
	}
	gs, ok := c.servers.Peek(key.Namespace, key.Name) // only to decide: most of the time there is nothing to do
	if !ok {
		return nil
	}
	switch event := decide(gs, c.reachable(gs.Status.NodeName)); event {
	case Readied, DeletionAsked, Abandoned:
		return c.Report(Report{Namespace: gs.Namespace, Name: gs.Name, Event: event})
	}
	return nil
}

// reachable reports whether the node's agent is connected.
func (c *Controller) reachable(nodeName string) bool {
	node, ok := c.nodes.Peek("", nodeName)
	return ok && node.Status.Phase == scrimv1.NodeReady
}

// placeWaiting chooses a node and host ports for every GameServer that has
// none, the one that has waited longest first.
//
// It is one pass for all of them because the choice needs to know what
// every node holds, which takes a look at every GameServer. Looking once
// per GameServer, a Fleet of ten thousand would look a hundred million
// times.
func (c *Controller) placeWaiting() error {
	waiting := waitingForANode(store.OnNode(c.servers, ""))
	if len(waiting) == 0 {
		clear(c.waiting)
		return nil
	}
	room := scheduling.RoomOn(c.nodes.View(""), c.servers.View(""))
	unplaced := map[store.Key]string{}
	var errs error
	for _, gs := range waiting {
		if placed, found := room.Place(gs); found {
			errs = errors.Join(errs, c.settle(placed))
		} else {
			unplaced[store.KeyOf(store.GameServers, gs)] = whyUnplaced(room, gs)
		}
	}
	c.sayWhoWaits(unplaced)
	return errs
}

// waitingForANode returns those of the GameServers without a node that
// are to be placed, by how long they have waited, and by name where that
// does not tell them apart. A development GameServer is never placed: its
// game runs on a developer's machine.
func waitingForANode(unplaced []*agonesv1.GameServer) []*agonesv1.GameServer {
	var waiting []*agonesv1.GameServer
	for _, gs := range unplaced {
		if _, development := Development(gs); !development && decide(gs, false) == Placed {
			waiting = append(waiting, gs)
		}
	}
	slices.SortFunc(waiting, func(a, b *agonesv1.GameServer) int {
		return cmp.Or(a.CreationTimestamp.Compare(b.CreationTimestamp.Time), cmp.Compare(a.Namespace, b.Namespace), cmp.Compare(a.Name, b.Name))
	})
	return waiting
}

// settle stores a GameServer that was given its node.
func (c *Controller) settle(placed *agonesv1.GameServer) error {
	placed.Status.State, _ = Next(placed.Status.State, Placed)
	if _, err := c.servers.Update(placed); err != nil {
		return err
	}
	c.events.Record(Kind, placed.Namespace, placed.Name, events.Normal, "Placed", "on node %s", placed.Status.NodeName)
	return nil
}

// whyUnplaced says why no node took gs.
func whyUnplaced(room *scheduling.Room, gs *agonesv1.GameServer) string {
	if name, missing := room.Missing(gs); missing {
		return fmt.Sprintf("no node has the port range %q; waiting for one", name)
	}
	return "no node has room; waiting for one"
}

// sayWhoWaits records, for each GameServer that found no node, why it is
// waiting: once, and not again on every pass that finds the same.
func (c *Controller) sayWhoWaits(unplaced map[store.Key]string) {
	for key, why := range unplaced {
		if c.waiting[key] != why {
			c.events.Record(Kind, key.Namespace, key.Name, events.Warning, "Unschedulable", "%s", why)
		}
	}
	c.waiting = unplaced
}

// Delete asks for a GameServer to be removed. The record stays until its
// containers are gone, which the agent reports with ContainersRemoved.
func (c *Controller) Delete(namespace, name string) error {
	return c.Report(Report{Namespace: namespace, Name: name, Event: DeletionAsked})
}

// Report applies an Event to a GameServer. Events that do not apply in the
// GameServer's current state, or at the Stage its record has reached, are
// ignored.
func (c *Controller) Report(r Report) error {
	if _, known := stageRules[r.Event]; known {
		return c.moveOn(r)
	}
	var from, to agonesv1.GameServerState
	var moved *agonesv1.GameServer
	err := c.servers.Change(r.Namespace, r.Name, func(gs *agonesv1.GameServer) bool {
		next, ok := Next(gs.Status.State, r.Event)
		if !ok || StageOf(gs) != Live || !r.about(gs) || r.repeats(gs) {
			return false
		}
		node, known := c.nodes.Peek("", gs.Status.NodeName)
		if !known && reachable(next) {
			// Players would be sent to a node nobody knows any more: it was
			// deleted, and the node controller is about to give this
			// GameServer up. Until then it stays what it is.
			return false
		}
		from, to, moved = gs.Status.State, next, gs
		apply(gs, next, r, node, c.now())
		return true
	})
	if err != nil || moved == nil {
		return err
	}
	c.events.Record(Kind, r.Namespace, r.Name, severity(to), string(to), "%s", r.message(from))
	if c.Entered != nil {
		c.Entered(moved, to)
	}
	return nil
}

// severity marks the two states an operator should look into.
func severity(s agonesv1.GameServerState) events.Type {
	if s == agonesv1.GameServerStateUnhealthy || s == agonesv1.GameServerStateError {
		return events.Warning
	}
	return events.Normal
}

// moveOn applies an Event that moves the record of a GameServer to its next
// Stage and leaves its state alone: see lifecycle.go.
func (c *Controller) moveOn(r Report) error {
	gs, ok := c.servers.Peek(r.Namespace, r.Name)
	if !ok || !r.about(gs) {
		return nil
	}
	switch next, applies := NextStage(StageOf(gs), r.Event); {
	case !applies:
		return nil
	case next == Leaving:
		return c.servers.MarkDeleted(r.Namespace, r.Name, c.now())
	}
	return ignoreNotFound(c.servers.Delete(r.Namespace, r.Name))
}

// apply moves gs to next and records what comes with the move.
func apply(gs *agonesv1.GameServer, next agonesv1.GameServerState, r Report, node *scrimv1.Node, now time.Time) {
	if next == agonesv1.GameServerStateUnhealthy {
		// Before Ready, this also notes the moment, and the GameServerSet
		// waits a while from it before replacing gs (backoff.go there).
		gs.MarkUnhealthy(now.UTC())
	}
	gs.Status.State = next
	gs.Status.ReservedUntil = reservedUntil(next, r.Reserve, now)
	if r.ID != "" {
		metav1.SetMetaDataAnnotation(&gs.ObjectMeta, LastRequestAnnotation, r.ID)
	}
	if r.Event == SDKAllocate {
		stamp, _ := now.UTC().MarshalText()
		metav1.SetMetaDataAnnotation(&gs.ObjectMeta, LastAllocatedAnnotation, string(stamp))
	}
	if next == agonesv1.GameServerStateError {
		// A GameServerSet waits a little from this moment before replacing
		// it. Upstream: moveToErrorState in pkg/gameservers/controller.go.
		metav1.SetMetaDataAnnotation(&gs.ObjectMeta, agonesv1.GameServerErroredAtAnnotation, now.UTC().Format(time.RFC3339))
	}
	if reachable(next) {
		publishAddress(gs, node)
	}
}

func reservedUntil(next agonesv1.GameServerState, d time.Duration, now time.Time) *metav1.Time {
	if next != agonesv1.GameServerStateReserved || d <= 0 {
		return nil
	}
	until := metav1.NewTime(now.Add(d))
	return &until
}

// reachable reports whether players can connect in this state, which is when
// the address must be published. Scheduled alone would not do: a game server
// that calls Ready, Reserve or Allocate before its agent reports it running
// never is Scheduled.
//
// Upstream: syncGameServerStartingState, and for Ready the second chance in
// syncGameServerRequestReadyState. Reserve and Allocate have none there.
func reachable(s agonesv1.GameServerState) bool {
	switch s {
	case agonesv1.GameServerStateScheduled, agonesv1.GameServerStateReady,
		agonesv1.GameServerStateReserved, agonesv1.GameServerStateAllocated:
		return true
	}
	return false
}

// publishAddress fills in where players connect.
// Upstream: applyGameServerAddressAndPort in pkg/gameservers/gameservers.go.
func publishAddress(gs *agonesv1.GameServer, node *scrimv1.Node) {
	gs.Status.Address = node.Status.Address
	gs.Status.Addresses = []corev1.NodeAddress{{Type: corev1.NodeExternalIP, Address: node.Status.Address}}
	gs.Status.Ports = make([]agonesv1.GameServerStatusPort, len(gs.Spec.Ports))
	for i, p := range gs.Spec.Ports {
		gs.Status.Ports[i] = p.Status()
	}
}

func ignoreNotFound(err error) error {
	if errors.Is(err, store.ErrNotFound) {
		return nil
	}
	return err
}

// SDKPrefix goes in front of every label and annotation set through the SDK,
// so a game server cannot overwrite anything else. Same as upstream.
const SDKPrefix = "agones.dev/sdk-"

// UpdateCounts changes Counters and Lists as a game server asked through the
// SDK. It returns the GameServer afterwards, or nil when it is gone. A change
// that arrives a second time, under the same name, is made only once.
func (c *Controller) UpdateCounts(namespace, name, change string, counters []CounterUpdate, lists []ListUpdate) (*agonesv1.GameServer, error) {
	err := c.servers.Change(namespace, name, func(gs *agonesv1.GameServer) bool {
		made := change != "" && gs.Annotations[LastCountsChangeAnnotation] == change
		if made || StageOf(gs) != Live {
			return false
		}
		ApplyCounts(gs, counters, lists)
		metav1.SetMetaDataAnnotation(&gs.ObjectMeta, LastCountsChangeAnnotation, change)
		return true
	})
	if err != nil {
		return nil, err
	}
	gs, _ := c.servers.Get(namespace, name)
	return gs, nil
}

// SetMetadata adds labels and annotations a game server set through the SDK.
func (c *Controller) SetMetadata(namespace, name string, labels, annotations map[string]string) error {
	return c.servers.Change(namespace, name, func(gs *agonesv1.GameServer) bool {
		if StageOf(gs) != Live {
			return false
		}
		for key, value := range labels {
			metav1.SetMetaDataLabel(&gs.ObjectMeta, SDKPrefix+key, value)
		}
		for key, value := range annotations {
			metav1.SetMetaDataAnnotation(&gs.ObjectMeta, SDKPrefix+key, value)
		}
		return true
	})
}
