package gameserversets

import (
	"fmt"
	"testing"
	"time"

	agonesv1 "agones.dev/agones/pkg/apis/agones/v1"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Most tests here are upstream's (unhealthy_backoff_test.go), with the
// longest delay at 40 seconds as there.

var backoffSet = setOf(1)

// at is a moment, in seconds after noon.
func at(seconds int) time.Time {
	return noon.Add(time.Duration(seconds) * time.Second)
}

var named int

// failing is a GameServer that became Unhealthy before Ready at the moment.
func failing(seconds int) *agonesv1.GameServer {
	gs := fresh(unhealthy)
	failBeforeReady(gs, seconds)
	return gs
}

// fresh is a GameServer with a name of its own.
func fresh(state agonesv1.GameServerState) *agonesv1.GameServer {
	named++
	return server(fmt.Sprint("gs-", named), state)
}

func failBeforeReady(gs *agonesv1.GameServer, seconds int) {
	gs.Status.State = unhealthy
	failedBeforeReadyAt(at(seconds).Format(time.RFC3339))(gs)
}

// delayed fails a GameServer at 5s and another at 15s, which leaves the
// delay at its first step.
func delayed(t *testing.T, b *backoff) []*agonesv1.GameServer {
	t.Helper()
	require.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{failing(5)}, at(5)))
	servers := []*agonesv1.GameServer{failing(15)}
	require.Equal(t, backoffBase, b.delay(backoffSet, servers, at(15)))
	return servers
}

func TestNoFailureNoDelay(t *testing.T) {
	b := newBackoff(40 * time.Second)
	// Unhealthy after Ready says nothing about starting up.
	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{fresh(ready), fresh(unhealthy)}, at(5)))
	assert.Empty(t, b.sets)
}

func TestTheFirstFailureIsReplacedAtOnceThenTheDelayDoublesUpToTheLongest(t *testing.T) {
	b := newBackoff(40 * time.Second)
	steps := []struct {
		failed, now int
		want        time.Duration
	}{
		{5, 5, 0}, {5, 6, 0},
		{15, 15, 10 * time.Second}, {15, 24, 10 * time.Second},
		{30, 30, 20 * time.Second},
		{55, 55, 40 * time.Second},
		{100, 100, 40 * time.Second},
	}
	for _, step := range steps {
		got := b.delay(backoffSet, []*agonesv1.GameServer{failing(step.failed)}, at(step.now))
		assert.Equal(t, step.want, got, "at %ds", step.now)
	}
}

func TestFailuresSoonAfterTheFirstAreReplacedAtOnceToo(t *testing.T) {
	b := newBackoff(40 * time.Second)
	second, third := fresh(agonesv1.GameServerStateScheduled), fresh(agonesv1.GameServerStateScheduled)
	servers := []*agonesv1.GameServer{failing(5), second, third}
	assert.Zero(t, b.delay(backoffSet, servers, at(5)))

	failBeforeReady(second, 7)
	assert.Zero(t, b.delay(backoffSet, servers, at(7)))
	failBeforeReady(third, 9)
	assert.Zero(t, b.delay(backoffSet, servers, at(9)))

	servers = append(servers, failing(15))
	assert.Equal(t, 10*time.Second, b.delay(backoffSet, servers, at(15)))
}

func TestFailuresWithinOneDelayCountOnce(t *testing.T) {
	b := newBackoff(40 * time.Second)
	servers := delayed(t, b)

	servers = append(servers, failing(17))
	assert.Equal(t, 10*time.Second, b.delay(backoffSet, servers, at(17)))
	servers = append(servers, failing(19))
	assert.Equal(t, 10*time.Second, b.delay(backoffSet, servers, at(19)))
}

func TestAGameServerThatMakesItToReadyEndsTheDelay(t *testing.T) {
	b := newBackoff(40 * time.Second)
	servers := delayed(t, b)

	sibling := fresh(agonesv1.GameServerStateScheduled)
	servers = append(servers, failing(25), sibling)
	assert.Equal(t, 20*time.Second, b.delay(backoffSet, servers, at(25)))

	sibling.Status.State = ready
	assert.Zero(t, b.delay(backoffSet, servers, at(32)))
	assert.Empty(t, b.sets)
}

func TestReadyAndANewFailureSeenTogetherEndTheDelay(t *testing.T) {
	b := newBackoff(40 * time.Second)
	delayed(t, b)

	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{failing(25), fresh(ready)}, at(25)))
	assert.Empty(t, b.sets)
}

func TestAGameServerThatWasReadyAllAlongSaysNothing(t *testing.T) {
	b := newBackoff(40 * time.Second)
	older := fresh(ready)
	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{older, failing(5)}, at(5)))
	failed := failing(15)
	assert.Equal(t, 10*time.Second, b.delay(backoffSet, []*agonesv1.GameServer{older, failed}, at(15)))

	starting := fresh(agonesv1.GameServerStateScheduled)
	assert.Equal(t, 10*time.Second, b.delay(backoffSet, []*agonesv1.GameServer{older, failed, starting}, at(21)))

	starting.Status.State = ready
	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{older, failed, starting}, at(23)))
	assert.Empty(t, b.sets)
}

func TestTheReplacementOfTheFirstFailureMakingItToReadyEndsTheDelay(t *testing.T) {
	b := newBackoff(40 * time.Second)
	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{failing(5)}, at(5)))
	assert.Len(t, b.sets, 1)

	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{fresh(ready)}, at(10)))
	assert.Empty(t, b.sets)
}

func TestAFailedGameServerBeingDeletedSaysNothing(t *testing.T) {
	b := newBackoff(40 * time.Second)
	gs := failing(5)
	beingDeleted(gs)
	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{gs}, at(6)))
	assert.Empty(t, b.sets)
}

func TestTheDelayEndsAfterALongQuiet(t *testing.T) {
	b := newBackoff(40 * time.Second)
	delayed(t, b)

	assert.Equal(t, 10*time.Second, b.delay(backoffSet, nil, at(65)))
	assert.Zero(t, b.delay(backoffSet, nil, at(96)))
	assert.Empty(t, b.sets)
}

func TestAFailureLongAfterTheLastStartsAgain(t *testing.T) {
	b := newBackoff(40 * time.Second)
	delayed(t, b)

	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{failing(96)}, at(96)))
	assert.Equal(t, 10*time.Second, b.delay(backoffSet, []*agonesv1.GameServer{failing(106)}, at(106)))
}

func TestASetThatIsGoneIsForgotten(t *testing.T) {
	b := newBackoff(40 * time.Second)
	assert.Zero(t, b.delay(backoffSet, []*agonesv1.GameServer{failing(5)}, at(5)))
	b.forget(backoffSet.Namespace, backoffSet.Name)
	assert.Empty(t, b.sets)
}

func TestTheNextKeptGameServerIsDueFirst(t *testing.T) {
	servers := []*agonesv1.GameServer{fresh(ready), fresh(unhealthy), failing(8), failing(5), failing(1)}

	assert.Equal(t, 3*time.Second, nextDue(servers, 10*time.Second, at(12)))
	assert.Zero(t, nextDue(servers, 10*time.Second, at(18)), "all are due")
	assert.Zero(t, nextDue(servers, 0, at(12)), "none is kept")
}

func TestPlanKeepsAGameServerThatFailedBeforeReadyWhileTheDelayLasts(t *testing.T) {
	tests := map[string]struct {
		servers  []*agonesv1.GameServer
		replicas int32
		delay    time.Duration
		create   int
		remove   []int // indexes into servers
	}{
		"kept within the delay": {
			servers: []*agonesv1.GameServer{failing(-5), fresh(ready)}, replicas: 2, delay: 30 * time.Second,
		},
		"replaced once it has passed": {
			servers: []*agonesv1.GameServer{failing(-45), fresh(ready)}, replicas: 2, delay: 30 * time.Second,
			create: 1, remove: []int{0},
		},
		"replaced at once without a delay": {
			servers: []*agonesv1.GameServer{failing(0)}, replicas: 1, create: 1, remove: []int{0},
		},
		"Unhealthy after Ready is replaced at once": {
			servers: []*agonesv1.GameServer{fresh(unhealthy)}, replicas: 1, delay: 30 * time.Second,
			create: 1, remove: []int{0},
		},
		"kept ones go on a scale down": {
			servers: []*agonesv1.GameServer{failing(0), failing(0)}, delay: 30 * time.Second, remove: []int{0, 1},
		},
		"kept ones go before Ready ones": {
			servers:  []*agonesv1.GameServer{server("a", ready, created(at(-60))), failing(0), server("b", ready, created(at(-120)))},
			replicas: 2, delay: 30 * time.Second, remove: []int{1},
		},
		"and the Ready ones in their usual order": {
			servers:  []*agonesv1.GameServer{server("a", ready, created(at(-60))), failing(0), server("b", ready, created(at(-120)))},
			replicas: 1, delay: 30 * time.Second, remove: []int{1, 2},
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			actions := Plan(setOf(tc.replicas), tc.servers, nil, noon, tc.delay)

			assert.Equal(t, tc.create, actions.Create)
			var want []*agonesv1.GameServer
			for _, i := range tc.remove {
				want = append(want, tc.servers[i])
			}
			assert.Equal(t, want, actions.Delete)
		})
	}
}
