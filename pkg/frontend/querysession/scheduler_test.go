package querysession

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPageSchedulerFairDispatch(t *testing.T) {
	var s pageScheduler
	var order []string
	for i := 0; i < 5; i++ {
		s.enqueue(false, func() { order = append(order, "interactive") })
		s.enqueue(true, func() { order = append(order, "background") })
	}
	for i := 0; i < 5; i++ {
		s.dispatch(1)
		s.running, s.runningBackground = 0, 0
	}
	require.Equal(t, []string{"interactive", "interactive", "interactive", "background", "interactive"}, order)
}

func TestPageSchedulerReservesInteractiveSlot(t *testing.T) {
	var s pageScheduler
	for i := 0; i < 4; i++ {
		s.enqueue(true, func() {})
	}
	s.dispatch(4)
	require.Equal(t, 3, s.running)
	ran := false
	s.enqueue(false, func() { ran = true })
	s.dispatch(4)
	require.True(t, ran)
}
