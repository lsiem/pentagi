package browser

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func newTestManager(t *testing.T, maxSessions int) (*Manager, *fakeDriver) {
	t.Helper()
	driver := &fakeDriver{}
	m := NewManager(driver, maxSessions, WithDisconnectGrace(testGrace))
	t.Cleanup(func() {
		for _, flowID := range []int64{1, 2, 3, 5, 99} {
			m.Discard(flowID)
		}
	})
	return m, driver
}

func mustAcquire(t *testing.T, m *Manager, flowID int64) *Session {
	t.Helper()
	s, err := m.Acquire(context.Background(), flowID)
	if err != nil {
		t.Fatalf("Acquire(%d): %v", flowID, err)
	}
	return s
}

func assertPresent(t *testing.T, m *Manager, flowID int64, want bool) {
	t.Helper()
	if _, ok := m.Get(flowID); ok != want {
		t.Errorf("Get(%d) present = %v, want %v", flowID, ok, want)
	}
}

func TestManager_Enabled_FalseOnNilAndWithoutDriver(t *testing.T) {
	var nilManager *Manager
	if nilManager.Enabled() {
		t.Error("nil manager reports enabled")
	}
	if NewManager(nil, 10).Enabled() {
		t.Error("manager without driver reports enabled")
	}
}

func TestManager_Acquire_ReusesSessionOfFlow(t *testing.T) {
	m, driver := newTestManager(t, 2)

	first := mustAcquire(t, m, 1)
	second := mustAcquire(t, m, 1)

	if first != second {
		t.Error("second Acquire returned a different session")
	}
	if n := len(driver.Pages()); n != 1 {
		t.Errorf("driver created %d pages, want 1", n)
	}
}

func TestManager_Acquire_EvictsLeastRecentlyUsedIdleSession(t *testing.T) {
	m, driver := newTestManager(t, 2)
	mustAcquire(t, m, 1)
	mustAcquire(t, m, 2)
	mustAcquire(t, m, 1)

	mustAcquire(t, m, 3)

	assertPresent(t, m, 1, true)
	assertPresent(t, m, 2, false)
	assertPresent(t, m, 3, true)
	if calls := driver.Pages()[1].Calls(); !slices.Contains(calls, "Close") {
		t.Errorf("evicted page calls = %v, want Close", calls)
	}
}

func TestManager_Acquire_NeverEvictsHumanControlledOrHelpPending(t *testing.T) {
	m, driver := newTestManager(t, 2)
	if err := mustAcquire(t, m, 1).Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	helper := mustAcquire(t, m, 2)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	help := startHelp(ctx, helper, "CAPTCHA on login")
	waitForHelpReason(t, helper, "CAPTCHA on login")

	_, err := m.Acquire(context.Background(), 3)

	if !errors.Is(err, ErrSessionLimit) {
		t.Errorf("Acquire(3) err = %v, want ErrSessionLimit", err)
	}
	assertPresent(t, m, 1, true)
	assertPresent(t, m, 2, true)
	assertPresent(t, m, 3, false)
	if n := len(driver.Pages()); n != 2 {
		t.Errorf("driver created %d pages, want 2", n)
	}
	assertStillBlocked(t, help, "RequestHelp")
}

func TestManager_Acquire_FailsWhenDisabled(t *testing.T) {
	_, err := NewManager(nil, 10).Acquire(context.Background(), 1)
	if err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Errorf("Acquire err = %v, want one saying not configured", err)
	}
}

func TestManager_Discard_UnblocksWaitingAgent(t *testing.T) {
	m, driver := newTestManager(t, 2)
	s := mustAcquire(t, m, 1)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	var calls atomic.Int64
	do := startDo(context.Background(), s, &calls)
	assertStillBlocked(t, do, "Do")

	m.Discard(1)

	if r := awaitDo(t, do); !errors.Is(r.err, ErrSessionClosed) {
		t.Errorf("Do err = %v, want ErrSessionClosed", r.err)
	}
	if st := m.State(1); st != (State{}) {
		t.Errorf("State(1) = %+v, want zero", st)
	}
	assertPresent(t, m, 1, false)
	if pageCalls := driver.Pages()[0].Calls(); !slices.Contains(pageCalls, "Close") {
		t.Errorf("page calls = %v, want Close", pageCalls)
	}
}

func TestManager_Discard_AllowsStateFromOnChange(t *testing.T) {
	// No newTestManager: its cleanup would block on a deadlocked manager and hang the run.
	m := NewManager(&fakeDriver{}, 2, WithDisconnectGrace(testGrace))
	mustAcquire(t, m, 1)
	var seen atomic.Pointer[State]
	m.SetOnChange(func(flowID int64) {
		st := m.State(flowID)
		seen.Store(&st)
	})

	done := make(chan struct{})
	go func() {
		m.Discard(1)
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("Discard did not return within 2s: onChange calling State deadlocked")
	}
	if st := seen.Load(); st == nil || *st != (State{}) {
		t.Errorf("state seen by onChange = %+v, want zero", st)
	}
}

func TestManager_State_ZeroForUnknownFlow(t *testing.T) {
	m, _ := newTestManager(t, 2)
	if st := m.State(99); st != (State{}) {
		t.Errorf("State(99) = %+v, want zero", st)
	}
}

func TestManager_State_ReflectsSession(t *testing.T) {
	m, _ := newTestManager(t, 2)
	if err := mustAcquire(t, m, 1).Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	want := State{Active: true, HumanControl: true, ControllerID: 7}
	if st := m.State(1); st != want {
		t.Errorf("State(1) = %+v, want %+v", st, want)
	}
}

func TestManager_SetOnChange_ReceivesFlowID(t *testing.T) {
	m, _ := newTestManager(t, 2)
	s := mustAcquire(t, m, 5)
	got := make(chan int64, 4)
	m.SetOnChange(func(flowID int64) { got <- flowID })

	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	select {
	case flowID := <-got:
		if flowID != 5 {
			t.Errorf("onChange flow id = %d, want 5", flowID)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("onChange not called within 2s of Take")
	}
}

func TestManager_Acquire_NotifiesCreatedSession(t *testing.T) {
	m, _ := newTestManager(t, 2)
	got := make(chan State, 4)
	m.SetOnChange(func(flowID int64) { got <- m.State(flowID) })

	mustAcquire(t, m, 5)

	select {
	case st := <-got:
		if !st.Active {
			t.Errorf("state seen by onChange = %+v, want active", st)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("onChange not called within 2s of creating a session")
	}
	mustAcquire(t, m, 5)
	select {
	case st := <-got:
		t.Errorf("onChange called again on reuse with state %+v", st)
	case <-time.After(100 * time.Millisecond):
	}
}

func TestManager_ResolveHelp_AnswersPendingRequest(t *testing.T) {
	m, _ := newTestManager(t, 2)
	s := mustAcquire(t, m, 1)
	help := startHelp(context.Background(), s, "CAPTCHA on login")
	waitForHelpReason(t, s, "CAPTCHA on login")

	if !m.ResolveHelp(1, testHelpOwner, "solved it") {
		t.Fatal("ResolveHelp(1) = false, want true")
	}
	if r := awaitHelp(t, help); r.err != nil || r.note != "solved it" {
		t.Errorf("RequestHelp = (%q, %v), want (\"solved it\", nil)", r.note, r.err)
	}
	if m.ResolveHelp(99, testHelpOwner, "nobody asked") {
		t.Error("ResolveHelp(99) = true for a flow without a session")
	}
}
