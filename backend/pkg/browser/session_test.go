package browser

import (
	"bytes"
	"context"
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"
)

func doAfterHumanReleases(t *testing.T, s *Session) (doResult, int64) {
	t.Helper()
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	var calls atomic.Int64
	ch := startDo(context.Background(), s, &calls)
	assertStillBlocked(t, ch, "Do")
	if n := calls.Load(); n != 0 {
		t.Fatalf("fn called %d times while a human held control", n)
	}
	if err := s.Release(7, "logged in"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	return awaitDo(t, ch), calls.Load()
}

func TestSession_Do_RunsWhenAgentHoldsControl(t *testing.T) {
	s, _, _ := newTestSession(t)
	calls := 0

	intervention, err := s.Do(context.Background(), func(Page) error {
		calls++
		return nil
	})

	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if calls != 1 {
		t.Errorf("fn called %d times, want 1", calls)
	}
	if intervention != (Intervention{}) {
		t.Errorf("intervention = %+v, want none", intervention)
	}
}

func TestSession_Do_BlocksUntilHumanReleases(t *testing.T) {
	s, _, _ := newTestSession(t)

	r, calls := doAfterHumanReleases(t, s)

	if r.err != nil {
		t.Fatalf("Do: %v", r.err)
	}
	if calls != 1 {
		t.Errorf("fn called %d times, want 1", calls)
	}
	if want := (Intervention{Occurred: true, Note: "logged in"}); r.intervention != want {
		t.Errorf("intervention = %+v, want %+v", r.intervention, want)
	}
}

func TestSession_Do_ReportsInterventionOnlyOnce(t *testing.T) {
	s, _, _ := newTestSession(t)
	doAfterHumanReleases(t, s)

	intervention, err := s.Do(context.Background(), func(Page) error { return nil })

	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	if intervention != (Intervention{}) {
		t.Errorf("intervention = %+v, want none", intervention)
	}
}

func TestSession_Do_ReturnsContextErrorWhileBlocked(t *testing.T) {
	s, _, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var calls atomic.Int64
	ch := startDo(ctx, s, &calls)
	assertStillBlocked(t, ch, "Do")

	cancel()
	r := awaitDo(t, ch)

	if !errors.Is(r.err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", r.err)
	}
	if n := calls.Load(); n != 0 {
		t.Errorf("fn called %d times, want 0", n)
	}
}

func TestSession_Do_RefreshesCachedLocation(t *testing.T) {
	s, page, _ := newTestSession(t)

	_, err := s.Do(context.Background(), func(p Page) error {
		page.setLocation("https://target.test/login", "Sign in")
		return nil
	})

	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	st := s.State()
	if st.URL != "https://target.test/login" || st.Title != "Sign in" {
		t.Errorf("state URL/title = %q/%q, want https://target.test/login/Sign in", st.URL, st.Title)
	}
}

func TestSession_Do_KeepsCachedLocationWhenLocationFails(t *testing.T) {
	s, page, _ := newTestSession(t)
	page.setLocation("https://target.test/", "Home")
	if _, err := s.Do(context.Background(), func(Page) error { return nil }); err != nil {
		t.Fatalf("Do: %v", err)
	}
	page.mu.Lock()
	page.failWith = errors.New("target closed")
	page.mu.Unlock()

	_, err := s.Do(context.Background(), func(Page) error { return nil })

	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	st := s.State()
	if st.URL != "https://target.test/" || st.Title != "Home" {
		t.Errorf("state URL/title = %q/%q, want https://target.test//Home", st.URL, st.Title)
	}
}

func TestSession_Do_ReturnsWhenTheLocationRefreshHangs(t *testing.T) {
	s, page, _ := newTestSession(t)
	s.refreshTimeout = 50 * time.Millisecond
	page.mu.Lock()
	page.hangLoc = true
	page.mu.Unlock()

	done := make(chan error, 1)
	go func() {
		_, err := s.Do(context.Background(), func(Page) error { return nil })
		done <- err
	}()

	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("Do: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Do did not return within 5s of a page that never answers Location")
	}
}

func TestSession_Epoch_ChangesOnlyWhenThePageMayHaveChanged(t *testing.T) {
	cases := []struct {
		name    string
		act     func(t *testing.T, s *Session, page *fakePage)
		changed bool
	}{
		{"a human takes control", func(t *testing.T, s *Session, _ *fakePage) {
			if err := s.Take(7, false); err != nil {
				t.Fatalf("Take: %v", err)
			}
		}, true},
		{"a human input that can navigate", func(t *testing.T, s *Session, _ *fakePage) {
			if err := s.Take(7, false); err != nil {
				t.Fatalf("Take: %v", err)
			}
			before := s.Epoch()
			if err := s.Human(context.Background(), 7, func(Page) error { return nil }); err != nil {
				t.Fatalf("Human: %v", err)
			}
			if s.Epoch() == before {
				t.Error("Epoch unchanged by a human input that can navigate")
			}
		}, true},
		{"an agent action is touched", func(t *testing.T, s *Session, _ *fakePage) { s.Touch() }, true},
		{"the page navigates on its own", func(t *testing.T, _ *Session, page *fakePage) {
			page.mu.Lock()
			page.navigations++
			page.mu.Unlock()
		}, true},
		{"an agent read", func(t *testing.T, s *Session, _ *fakePage) {
			if _, err := s.Do(context.Background(), func(Page) error { return nil }); err != nil {
				t.Fatalf("Do: %v", err)
			}
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, page, _ := newTestSession(t)
			before := s.Epoch()

			tc.act(t, s, page)

			if changed := s.Epoch() != before; changed != tc.changed {
				t.Errorf("Epoch changed = %v, want %v", changed, tc.changed)
			}
		})
	}
}

func TestSession_Take_RefusesSecondUser(t *testing.T) {
	s, _, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	err := s.Take(8, false)

	if !errors.Is(err, ErrControlHeld) {
		t.Errorf("err = %v, want ErrControlHeld", err)
	}
	if id := s.State().ControllerID; id != 7 {
		t.Errorf("ControllerID = %d, want 7", id)
	}
}

func TestSession_Take_AdminDisplacesController(t *testing.T) {
	s, _, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	err := s.Take(8, true)

	if err != nil {
		t.Errorf("err = %v, want nil", err)
	}
	if id := s.State().ControllerID; id != 8 {
		t.Errorf("ControllerID = %d, want 8", id)
	}
}

func TestSession_Release_RefusesNonController(t *testing.T) {
	s, _, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	err := s.Release(8, "")

	if !errors.Is(err, ErrNotController) {
		t.Errorf("err = %v, want ErrNotController", err)
	}
	if !s.State().HumanControl {
		t.Error("HumanControl = false, want true")
	}
}

func TestSession_Human_RefusesNonController(t *testing.T) {
	cases := []struct {
		name string
		take bool
	}{
		{"agent holds control", false},
		{"another user holds control", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			s, page, _ := newTestSession(t)
			if tc.take {
				if err := s.Take(7, false); err != nil {
					t.Fatalf("Take: %v", err)
				}
			}

			err := s.Human(context.Background(), 8, func(p Page) error {
				return p.Click(context.Background(), 1)
			})

			if !errors.Is(err, ErrNotController) {
				t.Errorf("err = %v, want ErrNotController", err)
			}
			if calls := page.Calls(); len(calls) != 0 {
				t.Errorf("page calls = %v, want none", calls)
			}
		})
	}
}

func TestSession_Human_RunsForControllerAndRefreshesLocation(t *testing.T) {
	s, page, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	err := s.Human(context.Background(), 7, func(p Page) error {
		return p.Navigate(context.Background(), "https://target.test/account")
	})

	if err != nil {
		t.Fatalf("Human: %v", err)
	}
	if calls := page.Calls(); len(calls) != 2 || calls[0] != "Navigate https://target.test/account" || calls[1] != "Location" {
		t.Errorf("page calls = %v, want [Navigate https://target.test/account Location]", calls)
	}
	if u := s.State().URL; u != "https://target.test/account" {
		t.Errorf("URL = %q, want https://target.test/account", u)
	}
}

func TestSession_HumanMotion_RunsForControllerWithoutLocationRefresh(t *testing.T) {
	s, page, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	err := s.HumanMotion(context.Background(), 7, func(p Page) error {
		return p.DispatchMouse(context.Background(), MouseEvent{Action: "move", X: 10, Y: 20})
	})

	if err != nil {
		t.Fatalf("HumanMotion: %v", err)
	}
	if calls := page.Calls(); len(calls) != 1 || calls[0] != "DispatchMouse" {
		t.Errorf("page calls = %v, want [DispatchMouse]", calls)
	}
}

func TestSession_HumanMotion_RefusesNonController(t *testing.T) {
	s, page, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	err := s.HumanMotion(context.Background(), 8, func(p Page) error {
		return p.DispatchWheel(context.Background(), WheelEvent{DeltaY: 100})
	})

	if !errors.Is(err, ErrNotController) {
		t.Errorf("err = %v, want ErrNotController", err)
	}
	if calls := page.Calls(); len(calls) != 0 {
		t.Errorf("page calls = %v, want none", calls)
	}
}

func TestSession_Disconnected_ReturnsControlAfterGrace(t *testing.T) {
	s, _, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	start := time.Now()

	s.Disconnected(7)
	waitForState(t, s, "control to return to the agent", func(st State) bool { return !st.HumanControl })

	if elapsed := time.Since(start); elapsed < testGrace {
		t.Errorf("control returned after %v, before the %v grace", elapsed, testGrace)
	}
}

func TestSession_Reconnected_KeepsControl(t *testing.T) {
	s, _, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	s.Disconnected(7)
	s.Reconnected(7)
	time.Sleep(150 * time.Millisecond)

	st := s.State()
	if !st.HumanControl || st.ControllerID != 7 {
		t.Errorf("state = %+v, want human control by 7", st)
	}
}

func TestSession_RequestHelp_ReturnsNoteOnRelease(t *testing.T) {
	s, _, _ := newTestSession(t)
	ch := startHelp(context.Background(), s, "CAPTCHA on login")
	waitForHelpReason(t, s, "CAPTCHA on login")
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	if err := s.Release(7, "solved"); err != nil {
		t.Fatalf("Release: %v", err)
	}
	r := awaitHelp(t, ch)

	if r.err != nil || r.note != "solved" {
		t.Errorf("RequestHelp = %q, %v; want solved, nil", r.note, r.err)
	}
	if reason := s.State().HelpReason; reason != "" {
		t.Errorf("HelpReason = %q, want empty", reason)
	}
}

func TestSession_RequestHelp_ReturnsNoteOnResolveHelp(t *testing.T) {
	s, _, _ := newTestSession(t)
	ch := startHelp(context.Background(), s, "need credentials")
	waitForHelpReason(t, s, "need credentials")

	resolved := s.ResolveHelp(testHelpOwner, "use admin/admin")
	r := awaitHelp(t, ch)

	if !resolved {
		t.Error("ResolveHelp = false, want true")
	}
	if r.err != nil || r.note != "use admin/admin" {
		t.Errorf("RequestHelp = %q, %v; want use admin/admin, nil", r.note, r.err)
	}
	if st := s.State(); st.HumanControl || st.HelpReason != "" {
		t.Errorf("state = %+v, want agent control and no help reason", st)
	}
}

func TestSession_RequestHelp_StaysPendingAfterGraceExpiry(t *testing.T) {
	s, _, _ := newTestSession(t)
	ch := startHelp(context.Background(), s, "CAPTCHA on login")
	waitForHelpReason(t, s, "CAPTCHA on login")
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	s.Disconnected(7)
	waitForState(t, s, "control to return to the agent", func(st State) bool { return !st.HumanControl })

	if reason := s.State().HelpReason; reason != "CAPTCHA on login" {
		t.Errorf("HelpReason = %q, want CAPTCHA on login", reason)
	}
	assertStillBlocked(t, ch, "RequestHelp")
}

func TestSession_RequestHelp_StaysPendingAfterAdminTakeover(t *testing.T) {
	s, _, _ := newTestSession(t)
	ch := startHelp(context.Background(), s, "CAPTCHA on login")
	waitForHelpReason(t, s, "CAPTCHA on login")
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}

	if err := s.Take(8, true); err != nil {
		t.Fatalf("admin Take: %v", err)
	}

	if reason := s.State().HelpReason; reason != "CAPTCHA on login" {
		t.Errorf("HelpReason = %q, want CAPTCHA on login", reason)
	}
	assertStillBlocked(t, ch, "RequestHelp")
}

func TestSession_RequestHelp_ClearsRequestOnContextCancel(t *testing.T) {
	s, _, _ := newTestSession(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch := startHelp(ctx, s, "CAPTCHA on login")
	waitForHelpReason(t, s, "CAPTCHA on login")

	cancel()
	r := awaitHelp(t, ch)

	if !errors.Is(r.err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", r.err)
	}
	if reason := s.State().HelpReason; reason != "" {
		t.Errorf("HelpReason = %q, want empty", reason)
	}
}

func TestSession_RequestHelp_RefusesSecondRequest(t *testing.T) {
	s, _, _ := newTestSession(t)
	startHelp(context.Background(), s, "CAPTCHA on login")
	waitForHelpReason(t, s, "CAPTCHA on login")

	_, err := s.RequestHelp(context.Background(), testHelpOwner, "another")

	if !errors.Is(err, ErrHelpPending) {
		t.Errorf("err = %v, want ErrHelpPending", err)
	}
}

func TestSession_ResolveHelp_KeepsHumanControl(t *testing.T) {
	s, _, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	help := startHelp(context.Background(), s, "need a one-time code")
	waitForHelpReason(t, s, "need a one-time code")

	if !s.ResolveHelp(testHelpOwner, "123456") {
		t.Fatal("ResolveHelp = false, want true")
	}
	awaitHelp(t, help)

	if !s.State().HumanControl {
		t.Error("HumanControl = false after ResolveHelp, want true")
	}
	var calls atomic.Int64
	ch := startDo(context.Background(), s, &calls)
	assertStillBlocked(t, ch, "Do")
	if err := s.Release(7, ""); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if r := awaitDo(t, ch); r.err != nil || calls.Load() != 1 {
		t.Errorf("Do after Release = %v with %d calls, want nil with 1", r.err, calls.Load())
	}
}

func TestSession_ResolveHelp_RefusesAnotherOwner(t *testing.T) {
	s, _, _ := newTestSession(t)
	help := startHelp(context.Background(), s, "CAPTCHA on login")
	waitForHelpReason(t, s, "CAPTCHA on login")

	if s.ResolveHelp("assistant:3", "what is the agent waiting for?") {
		t.Error("ResolveHelp by another owner = true, want false")
	}
	assertStillBlocked(t, help, "RequestHelp")
	if got := s.State().HelpReason; got != "CAPTCHA on login" {
		t.Errorf("HelpReason = %q, want the request still pending", got)
	}
}

func TestSession_ResolveHelp_ReturnsFalseWhenNonePending(t *testing.T) {
	s, _, _ := newTestSession(t)

	if s.ResolveHelp(testHelpOwner, "anything") {
		t.Error("ResolveHelp = true, want false")
	}
}

func TestSession_Subscribe_DropsFramesForSlowReader(t *testing.T) {
	s, page, _ := newTestSession(t)
	frames, _, cancel := s.Subscribe()
	defer cancel()

	done := make(chan struct{})
	go func() {
		for i := range 100 {
			page.pushFrame([]byte(strconv.Itoa(i)))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("pushing 100 frames to an unread subscriber blocked for 2s")
	}

	select {
	case f := <-frames:
		if !bytes.Equal(f, []byte("99")) {
			t.Errorf("frame = %q, want the latest frame 99", f)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("no frame readable within 2s")
	}
}

func TestSession_Subscribe_OffersTheLatestFrameToALaterSubscriber(t *testing.T) {
	s, page, _ := newTestSession(t)
	_, _, cancelFirst := s.Subscribe()
	defer cancelFirst()
	page.pushFrame([]byte("login page"))

	frames, _, cancel := s.Subscribe()
	defer cancel()

	select {
	case f := <-frames:
		if !bytes.Equal(f, []byte("login page")) {
			t.Errorf("frame = %q, want the latest frame", f)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("a viewer joining a static page got no frame within 2s")
	}
}

func TestSession_Subscribe_RunsScreencastWhileSubscribed(t *testing.T) {
	s, page, _ := newTestSession(t)

	_, _, cancelFirst := s.Subscribe()
	_, _, cancelSecond := s.Subscribe()
	started, stopped := page.screencasts()
	if started != 1 || stopped != 0 {
		t.Fatalf("with two subscribers: started %d, stopped %d; want 1, 0", started, stopped)
	}
	cancelFirst()
	if _, stopped = page.screencasts(); stopped != 0 {
		t.Fatalf("stopped %d with one subscriber left, want 0", stopped)
	}
	cancelSecond()

	if _, stopped = page.screencasts(); stopped != 1 {
		t.Errorf("stopped %d after the last subscriber left, want 1", stopped)
	}
}

func TestSession_Subscribe_SendsCurrentStateAndChanges(t *testing.T) {
	s, _, _ := newTestSession(t)
	_, states, cancel := s.Subscribe()
	defer cancel()
	next := func() State {
		t.Helper()
		select {
		case st := <-states:
			return st
		case <-time.After(2 * time.Second):
			t.Fatal("no state within 2s")
			return State{}
		}
	}

	if st := next(); st != (State{Active: true}) {
		t.Errorf("initial state = %+v, want active under agent control", st)
	}
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	if st := next(); st != (State{Active: true, HumanControl: true, ControllerID: 7}) {
		t.Errorf("state after Take = %+v, want human control by 7", st)
	}
}

func TestSession_State_NotifiesOnChange(t *testing.T) {
	s, _, changes := newTestSession(t)

	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	if n := changes.Load(); n != 1 {
		t.Errorf("onChange count after Take = %d, want 1", n)
	}
	if err := s.Release(7, ""); err != nil {
		t.Fatalf("Release: %v", err)
	}
	if n := changes.Load(); n != 2 {
		t.Errorf("onChange count after Release = %d, want 2", n)
	}
}

func TestSession_Close_ReleasesBlockedCallers(t *testing.T) {
	s, page, _ := newTestSession(t)
	if err := s.Take(7, false); err != nil {
		t.Fatalf("Take: %v", err)
	}
	var calls atomic.Int64
	do := startDo(context.Background(), s, &calls)
	help := startHelp(context.Background(), s, "CAPTCHA on login")
	waitForHelpReason(t, s, "CAPTCHA on login")

	s.close()

	if r := awaitDo(t, do); !errors.Is(r.err, ErrSessionClosed) {
		t.Errorf("Do err = %v, want ErrSessionClosed", r.err)
	}
	if r := awaitHelp(t, help); !errors.Is(r.err, ErrSessionClosed) {
		t.Errorf("RequestHelp err = %v, want ErrSessionClosed", r.err)
	}
	if st := s.State(); st.Active {
		t.Errorf("state = %+v, want inactive", st)
	}
	if calls := page.Calls(); len(calls) == 0 || calls[len(calls)-1] != "Close" {
		t.Errorf("page calls = %v, want Close last", calls)
	}
}
