package browser

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/chromedp/cdproto/cdp"
	"github.com/chromedp/cdproto/dom"
	"github.com/chromedp/cdproto/emulation"
	"github.com/chromedp/cdproto/fetch"
	"github.com/chromedp/cdproto/input"
	"github.com/chromedp/cdproto/network"
	"github.com/chromedp/cdproto/page"
	"github.com/chromedp/cdproto/runtime"
	"github.com/chromedp/cdproto/target"
	"github.com/chromedp/chromedp"
	"github.com/chromedp/chromedp/kb"
	"github.com/chromedp/chromedp/remote"
)

// ErrPageLost wraps a page operation that failed because the browser, its connection or the
// page's target is gone; the page is unusable afterwards.
var ErrPageLost = errors.New("browser page lost")

const (
	viewportWidth  = 1280
	viewportHeight = 800

	maxElements      = 200
	maxPageTextRunes = 64 * 1024
	screencastJPEG   = 70
	snapshotGroup    = "pentagi-snapshot"
	releaseTimeout   = 5 * time.Second

	// An input that navigates, such as submitting a form, starts loading within this window.
	navigationStartWindow = 250 * time.Millisecond
	navigationLoadTimeout = 15 * time.Second
)

// cdpDriver holds one connection to the browser service, opened by the first page and reopened
// when it drops, so a service that starts late or restarts serves the next page.
type cdpDriver struct {
	wsURL     string
	debugPort string

	mu         sync.Mutex
	closed     bool
	browserCtx context.Context
	disconnect func()
}

// NewCDPDriver returns a driver for the browser at wsURL: its DevTools websocket address, or the
// bare http or ws address of its debugging port. It connects on the first page.
func NewCDPDriver(wsURL string) (Driver, error) {
	u, err := url.Parse(wsURL)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid browser URL %q", wsURL)
	}
	switch u.Scheme {
	case "ws", "wss", "http", "https":
	default:
		return nil, fmt.Errorf("invalid browser URL %q: the scheme must be ws, wss, http or https", wsURL)
	}
	return &cdpDriver{wsURL: wsURL, debugPort: u.Port()}, nil
}

// connect binds the connection to a context of its own: chromedp ties a browser's lifetime to
// the context of the first call on it.
func (d *cdpDriver) connect(ctx context.Context) error {
	allocCtx, allocCancel := remote.NewAllocator(context.Background(), d.wsURL)
	// chromedp's logs may quote protocol traffic, which carries human input.
	browserCtx, browserCancel := chromedp.NewContext(allocCtx,
		chromedp.WithLogf(func(string, ...any) {}),
		chromedp.WithErrorf(func(string, ...any) {}),
	)
	disconnect := func() {
		browserCancel()
		allocCancel()
	}

	err := awaitOrCancel(ctx, disconnect, func() error {
		_, err := chromedp.Targets(browserCtx)
		return err
	})
	if err != nil {
		return fmt.Errorf("failed to connect to the browser: %w", err)
	}
	d.browserCtx, d.disconnect = browserCtx, disconnect
	return nil
}

func (d *cdpDriver) browser(ctx context.Context) (context.Context, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil, errors.New("browser driver closed")
	}
	if d.browserCtx == nil || d.browserCtx.Err() != nil {
		if d.disconnect != nil {
			d.disconnect()
		}
		if err := d.connect(ctx); err != nil {
			return nil, err
		}
	}
	return d.browserCtx, nil
}

func (d *cdpDriver) NewPage(ctx context.Context) (Page, error) {
	browserCtx, err := d.browser(ctx)
	if err != nil {
		return nil, err
	}

	pageCtx, cancel := chromedp.NewContext(browserCtx, chromedp.WithNewBrowserContext())
	err = awaitOrCancel(ctx, cancel, func() error {
		_, err := chromedp.Call(pageCtx, emulation.SetDeviceMetricsOverride, emulation.SetDeviceMetricsOverrideParams{
			Width:             viewportWidth,
			Height:            viewportHeight,
			DeviceScaleFactor: 1,
		})
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("failed to open a browser page: %w", err)
	}

	p := &cdpPage{
		ctx:         pageCtx,
		cancel:      cancel,
		targetID:    chromedp.FromContext(pageCtx).Target.TargetID,
		loadStarted: make(chan struct{}),
	}
	if p.detached, err = chromedp.Detached(pageCtx); err != nil {
		cancel()
		return nil, err
	}
	if err := chromedp.Listen(pageCtx, p.onEvent); err != nil {
		cancel()
		return nil, err
	}
	if err := awaitOrCancel(ctx, cancel, func() error { return blockDebugPort(pageCtx, d.debugPort) }); err != nil {
		return nil, fmt.Errorf("failed to open a browser page: %w", err)
	}
	return p, nil
}

// blockDebugPort fails every request of the page, its redirects and frames included, to the
// browser's DevTools port on any host: the endpoint lists every flow's page, and the browser
// reaches it on its own loopback and container address alike.
func blockDebugPort(pageCtx context.Context, port string) error {
	if port == "" {
		return nil
	}
	_, err := chromedp.Call(pageCtx, fetch.Enable, fetch.EnableParams{
		Patterns: []*fetch.RequestPattern{{URLPattern: "*://*:" + port + "/*", RequestStage: fetch.RequestStageRequest}},
	})
	return err
}

func (d *cdpDriver) Close() error {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.closed {
		return nil
	}
	d.closed = true
	if d.disconnect != nil {
		d.disconnect()
	}
	return nil
}

// awaitOrCancel runs fn, which must stop once cancel is called, and gives up when ctx ends.
// chromedp binds what fn starts to the context fn runs on, so ctx cannot be passed in.
func awaitOrCancel(ctx context.Context, cancel func(), fn func() error) error {
	errc := make(chan error, 1)
	go func() { errc <- fn() }()
	select {
	case err := <-errc:
		if err != nil {
			cancel()
		}
		return err
	case <-ctx.Done():
		cancel()
		return ctx.Err()
	}
}

// cdpPage is one tab in a browser context of its own, so pages share no cookies or storage.
// Operations hold mu so that a popup's redirect into the tab does not interleave with them.
type cdpPage struct {
	ctx      context.Context
	cancel   context.CancelFunc
	targetID target.ID
	detached <-chan struct{}

	mu      sync.Mutex
	popups  sync.Map // target.ID -> struct{}, the popups already redirected
	closing sync.Once

	navigations atomic.Uint64

	loadMu      sync.Mutex
	loadStarted chan struct{} // closed when the main frame starts loading, then replaced
	loadStopped chan struct{} // non-nil while the main frame loads; closed when it stops
}

func (p *cdpPage) do(ctx context.Context, fn func(ctx context.Context) error) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.run(ctx, fn)
}

func (p *cdpPage) run(ctx context.Context, fn func(ctx context.Context) error) error {
	opCtx, cancel := context.WithCancel(p.ctx)
	defer cancel()
	defer context.AfterFunc(ctx, cancel)()

	err := fn(opCtx)
	switch {
	case err == nil:
		return nil
	case ctx.Err() != nil:
		return ctx.Err()
	case p.lost(err):
		return fmt.Errorf("%w: %v", ErrPageLost, err)
	default:
		return err
	}
}

func (p *cdpPage) lost(err error) bool {
	if p.ctx.Err() != nil || errors.Is(err, chromedp.ErrTargetDetached) {
		return true
	}
	select {
	case <-p.detached:
		return true
	default:
		return false
	}
}

func (p *cdpPage) Navigate(ctx context.Context, url string) error {
	return p.do(ctx, func(ctx context.Context) error { return chromedp.Do(ctx, chromedp.Navigate(url)) })
}

func (p *cdpPage) Back(ctx context.Context) error {
	return p.do(ctx, func(ctx context.Context) error { return chromedp.Do(ctx, chromedp.NavigateBack()) })
}

func (p *cdpPage) Reload(ctx context.Context) error {
	return p.do(ctx, func(ctx context.Context) error { return chromedp.Do(ctx, chromedp.Reload()) })
}

func (p *cdpPage) Location(ctx context.Context) (url, title string, err error) {
	err = p.do(ctx, func(ctx context.Context) error {
		if url, err = chromedp.Run(ctx, chromedp.Location()); err != nil {
			return err
		}
		title, err = chromedp.Run(ctx, chromedp.Title())
		return err
	})
	return url, title, err
}

// collectElementsJS returns the visible interactive elements in document order.
const collectElementsJS = `(() => {
	const selector = 'a[href], button, input:not([type=hidden]), select, textarea, [role=button], [role=link]';
	const found = [];
	for (const el of document.querySelectorAll(selector)) {
		if (found.length >= ` + "%d" + `) break;
		const box = el.getBoundingClientRect();
		const style = getComputedStyle(el);
		if (box.width === 0 || box.height === 0 || style.visibility === 'hidden') continue;
		found.push(el);
	}
	return found;
})()`

// describeElementsJS runs on the array of collectElementsJS.
const describeElementsJS = `function() {
	const clean = s => (s || '').replace(/\s+/g, ' ').trim().slice(0, 100);
	const role = el => {
		const tag = el.tagName.toLowerCase();
		if (tag === 'a' || el.getAttribute('role') === 'link') return 'link';
		if (tag === 'select' || tag === 'textarea') return tag;
		if (tag === 'input') {
			const type = (el.getAttribute('type') || 'text').toLowerCase();
			return ['button', 'submit', 'reset', 'image'].includes(type) ? 'button' : 'input';
		}
		return 'button';
	};
	return this.map(el => {
		const r = role(el);
		const label = el.labels && el.labels.length ? el.labels[0].innerText : '';
		const name = clean(el.getAttribute('aria-label') || label ||
			(r === 'input' || r === 'textarea' || r === 'select' ? '' : el.innerText || el.value) ||
			el.getAttribute('placeholder') || el.getAttribute('title') || el.getAttribute('alt') ||
			el.getAttribute('name'));
		let value = '';
		if (r === 'select') {
			value = el.selectedIndex >= 0 ? clean(el.options[el.selectedIndex].text) : '';
		} else if (el.type === 'checkbox' || el.type === 'radio') {
			value = el.checked ? 'checked' : '';
		} else if (r === 'input' || r === 'textarea') {
			value = (el.value || '').slice(0, 1000);
		}
		return {
			role: r,
			name: name,
			type: el.tagName === 'INPUT' ? (el.getAttribute('type') || 'text') : '',
			value: value,
			options: r === 'select' ? Array.from(el.options).slice(0, 51).map(o => clean(o.text)) : [],
		};
	});
}`

const pageTextJS = `document.body ? document.body.innerText.slice(0, %d) : ''`

type jsElement struct {
	Role    string   `json:"role"`
	Name    string   `json:"name"`
	Type    string   `json:"type"`
	Value   string   `json:"value"`
	Options []string `json:"options"`
}

func (p *cdpPage) Elements(ctx context.Context) ([]Element, string, error) {
	var (
		elements []Element
		text     string
	)
	err := p.do(ctx, func(ctx context.Context) error {
		defer releaseSnapshotGroup(ctx)

		list, err := evaluate(ctx, fmt.Sprintf(collectElementsJS, maxElements), false)
		if err != nil {
			return err
		}
		described, err := chromedp.Call(ctx, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
			FunctionDeclaration: describeElementsJS,
			ObjectID:            list.ObjectID,
			ReturnByValue:       new(true),
		})
		if err != nil {
			return err
		}
		if err := exceptionError(described.ExceptionDetails); err != nil {
			return err
		}
		var raw []jsElement
		if err := json.Unmarshal(described.Result.Value, &raw); err != nil {
			return fmt.Errorf("failed to decode the page's elements: %w", err)
		}
		nodes, err := backendNodeIDs(ctx, list.ObjectID, len(raw))
		if err != nil {
			return err
		}

		elements = make([]Element, 0, len(raw))
		for i, el := range raw {
			if nodes[i] == 0 {
				continue
			}
			elements = append(elements, Element{
				NodeID:  int64(nodes[i]),
				Role:    el.Role,
				Name:    el.Name,
				Type:    strings.ToLower(el.Type),
				Value:   el.Value,
				Options: el.Options,
			})
		}

		textObj, err := evaluate(ctx, fmt.Sprintf(pageTextJS, maxPageTextRunes), true)
		if err != nil {
			return err
		}
		return json.Unmarshal(textObj.Value, &text)
	})
	return elements, text, err
}

func evaluate(ctx context.Context, expression string, byValue bool) (*runtime.RemoteObject, error) {
	res, err := chromedp.Call(ctx, runtime.Evaluate, runtime.EvaluateParams{
		Expression:    expression,
		ObjectGroup:   snapshotGroup,
		ReturnByValue: &byValue,
	})
	if err != nil {
		return nil, err
	}
	if err := exceptionError(res.ExceptionDetails); err != nil {
		return nil, err
	}
	return res.Result, nil
}

// releaseSnapshotGroup outlives the operation's context: a timed-out or cancelled operation would
// otherwise leave its remote objects, and the nodes they pin, alive until the page navigates.
func releaseSnapshotGroup(ctx context.Context) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), releaseTimeout)
	defer cancel()
	_, _ = chromedp.Call(ctx, runtime.ReleaseObjectGroup, runtime.ReleaseObjectGroupParams{ObjectGroup: snapshotGroup})
}

func exceptionError(details *runtime.ExceptionDetails) error {
	if details == nil {
		return nil
	}
	if details.Exception != nil && details.Exception.Description != "" {
		return errors.New(details.Exception.Description)
	}
	return errors.New(details.Text)
}

// backendNodeIDs maps each index of the array object to its element's backend node id, which
// stays valid for as long as the element is in the document.
func backendNodeIDs(ctx context.Context, array runtime.RemoteObjectID, n int) ([]cdp.BackendNodeID, error) {
	props, err := chromedp.Call(ctx, runtime.GetProperties, runtime.GetPropertiesParams{
		ObjectID:      array,
		OwnProperties: new(true),
	})
	if err != nil {
		return nil, err
	}
	ids := make([]cdp.BackendNodeID, n)
	for _, prop := range props.Result {
		i, err := strconv.Atoi(prop.Name)
		if err != nil || i < 0 || i >= n || prop.Value == nil || prop.Value.ObjectID == "" {
			continue
		}
		node, err := chromedp.Call(ctx, dom.DescribeNode, dom.DescribeNodeParams{ObjectID: prop.Value.ObjectID})
		if err != nil {
			return nil, err
		}
		ids[i] = node.Node.BackendNodeID
	}
	return ids, nil
}

func (p *cdpPage) Click(ctx context.Context, nodeID int64) error {
	return p.do(ctx, func(ctx context.Context) error {
		node := cdp.BackendNodeID(nodeID)
		if _, err := chromedp.Call(ctx, dom.ScrollIntoViewIfNeeded, dom.ScrollIntoViewIfNeededParams{BackendNodeID: node}); err != nil {
			return err
		}
		quads, err := chromedp.Call(ctx, dom.GetContentQuads, dom.GetContentQuadsParams{BackendNodeID: node})
		if err != nil {
			return err
		}
		if len(quads.Quads) == 0 || len(quads.Quads[0]) < 8 {
			return errors.New("the element is not visible")
		}
		var (
			x, y    float64
			started <-chan struct{}
		)
		for i := 0; i < 8; i += 2 {
			x += quads.Quads[0][i] / 4
			y += quads.Quads[0][i+1] / 4
		}
		for _, typ := range []input.DispatchMouseEventType{
			input.DispatchMouseEventTypeMouseMoved,
			input.DispatchMouseEventTypeMousePressed,
			input.DispatchMouseEventTypeMouseReleased,
		} {
			params := input.DispatchMouseEventParams{Type: typ, X: x, Y: y}
			if typ != input.DispatchMouseEventTypeMouseMoved {
				params.Button, params.Buttons, params.ClickCount = input.MouseButtonLeft, 1, 1
			}
			if typ == input.DispatchMouseEventTypeMouseReleased {
				started = p.nextLoadStart()
			}
			if _, err := chromedp.Call(ctx, input.DispatchMouseEvent, params); err != nil {
				return err
			}
		}
		p.awaitNavigation(ctx, started)
		return nil
	})
}

// Type replaces the element's text: it focuses the element, selects what it holds and inserts
// text over the selection.
func (p *cdpPage) Type(ctx context.Context, nodeID int64, text string) error {
	return p.do(ctx, func(ctx context.Context) error {
		node := cdp.BackendNodeID(nodeID)
		if _, err := chromedp.Call(ctx, dom.Focus, dom.FocusParams{BackendNodeID: node}); err != nil {
			return err
		}
		if err := callOnNode(ctx, node, `function() { if (typeof this.select === 'function') this.select(); }`); err != nil {
			return err
		}
		_, err := chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: text})
		return err
	})
}

// Select chooses the option whose value or visible text is value.
func (p *cdpPage) Select(ctx context.Context, nodeID int64, value string) error {
	return p.do(ctx, func(ctx context.Context) error {
		return callOnNode(ctx, cdp.BackendNodeID(nodeID), `function(want) {
			if (!this.options) throw new Error('the element is not a select');
			const option = Array.from(this.options).find(o => o.value === want || o.text.trim() === want);
			if (!option) throw new Error('the select has no option ' + JSON.stringify(want));
			this.value = option.value;
			this.dispatchEvent(new Event('input', {bubbles: true}));
			this.dispatchEvent(new Event('change', {bubbles: true}));
		}`, value)
	})
}

func callOnNode(ctx context.Context, node cdp.BackendNodeID, fn string, args ...string) error {
	resolved, err := chromedp.Call(ctx, dom.ResolveNode, dom.ResolveNodeParams{BackendNodeID: node, ObjectGroup: snapshotGroup})
	if err != nil {
		return err
	}
	defer releaseSnapshotGroup(ctx)
	callArgs := make([]*runtime.CallArgument, 0, len(args))
	for _, arg := range args {
		raw, err := json.Marshal(arg)
		if err != nil {
			return err
		}
		callArgs = append(callArgs, &runtime.CallArgument{Value: raw})
	}
	res, err := chromedp.Call(ctx, runtime.CallFunctionOn, runtime.CallFunctionOnParams{
		FunctionDeclaration: fn,
		ObjectID:            resolved.Object.ObjectID,
		Arguments:           callArgs,
	})
	if err != nil {
		return err
	}
	return exceptionError(res.ExceptionDetails)
}

func (p *cdpPage) Press(ctx context.Context, key string) error {
	r, ok := keyRune(key)
	if !ok {
		return fmt.Errorf("unknown key %q", key)
	}
	return p.do(ctx, func(ctx context.Context) error {
		started := p.nextLoadStart()
		for _, ev := range kb.Encode(r) {
			if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, *ev); err != nil {
				return err
			}
		}
		p.awaitNavigation(ctx, started)
		return nil
	})
}

func (p *cdpPage) nextLoadStart() <-chan struct{} {
	p.loadMu.Lock()
	defer p.loadMu.Unlock()
	return p.loadStarted
}

// awaitNavigation holds the input until a navigation it started has loaded, or for at most
// navigationLoadTimeout: Chromium leaves a screenshot requested while the new document commits
// unanswered.
func (p *cdpPage) awaitNavigation(ctx context.Context, started <-chan struct{}) {
	select {
	case <-started:
	case <-time.After(navigationStartWindow):
		return
	case <-ctx.Done():
		return
	}

	p.loadMu.Lock()
	stopped := p.loadStopped
	p.loadMu.Unlock()
	if stopped == nil {
		return
	}
	select {
	case <-stopped:
	case <-time.After(navigationLoadTimeout):
	case <-ctx.Done():
	}
}

func (p *cdpPage) onLoading(frame cdp.FrameID, started bool) {
	if frame != cdp.FrameID(p.targetID) {
		return
	}
	p.loadMu.Lock()
	defer p.loadMu.Unlock()
	switch {
	case started:
		if p.loadStopped == nil {
			p.loadStopped = make(chan struct{})
		}
		close(p.loadStarted)
		p.loadStarted = make(chan struct{})
	case p.loadStopped != nil:
		close(p.loadStopped)
		p.loadStopped = nil
	}
}

// keyNames maps DOM key names, such as "Enter" and "ArrowDown", to the rune kb encodes them by.
var keyNames = func() map[string]rune {
	names := make(map[string]rune)
	for r, k := range kb.Keys {
		if k.Shift || utf8.RuneCountInString(k.Key) < 2 {
			continue
		}
		if prev, ok := names[k.Key]; !ok || r < prev {
			names[k.Key] = r
		}
	}
	return names
}()

func keyRune(key string) (rune, bool) {
	if r, size := utf8.DecodeRuneInString(key); size == len(key) && r != utf8.RuneError {
		return r, true
	}
	r, ok := keyNames[key]
	return r, ok
}

func (p *cdpPage) Scroll(ctx context.Context, deltaY float64) error {
	return p.DispatchWheel(ctx, WheelEvent{X: viewportWidth / 2, Y: viewportHeight / 2, DeltaY: deltaY})
}

func (p *cdpPage) Screenshot(ctx context.Context) ([]byte, error) {
	var png []byte
	err := p.do(ctx, func(ctx context.Context) error {
		res, err := chromedp.Call(ctx, page.CaptureScreenshot, page.CaptureScreenshotParams{Format: page.CaptureScreenshotFormatPng})
		png = res.Data
		return err
	})
	return png, err
}

// StartScreencast acknowledges every frame, without which Chromium stops sending them. It does
// not hold mu: a long navigation must not freeze the live view.
func (p *cdpPage) StartScreencast(ctx context.Context, onFrame func(jpeg []byte)) (func(), error) {
	castCtx, cancel := context.WithCancel(p.ctx)
	stopWatch := context.AfterFunc(ctx, cancel)
	acks := make(chan int64, 16)

	err := chromedp.Listen(castCtx, func(ev any) {
		frame, ok := ev.(*page.EventScreencastFrame)
		if !ok {
			return
		}
		onFrame(frame.Data)
		select {
		case acks <- frame.SessionID:
		default:
		}
	})
	if err == nil {
		err = p.run(ctx, func(ctx context.Context) error {
			_, err := chromedp.Call(ctx, page.StartScreencast, page.StartScreencastParams{
				Format:    page.StartScreencastFormatJpeg,
				Quality:   new(int64(screencastJPEG)),
				MaxWidth:  viewportWidth,
				MaxHeight: viewportHeight,
			})
			return err
		})
	}
	if err != nil {
		stopWatch()
		cancel()
		return nil, err
	}

	go func() {
		for {
			select {
			case <-castCtx.Done():
				return
			case id := <-acks:
				_, _ = chromedp.Call(castCtx, page.ScreencastFrameAck, page.ScreencastFrameAckParams{SessionID: id})
			}
		}
	}()

	var once sync.Once
	return func() {
		once.Do(func() {
			stopWatch()
			if p.ctx.Err() == nil {
				_, _ = chromedp.Call(castCtx, page.StopScreencast, cdp.Empty{})
			}
			cancel()
		})
	}, nil
}

func (p *cdpPage) DispatchMouse(ctx context.Context, ev MouseEvent) error {
	var typ input.DispatchMouseEventType
	switch ev.Action {
	case "move":
		typ = input.DispatchMouseEventTypeMouseMoved
	case "down":
		typ = input.DispatchMouseEventTypeMousePressed
	case "up":
		typ = input.DispatchMouseEventTypeMouseReleased
	default:
		return fmt.Errorf("unknown mouse action %q", ev.Action)
	}
	params := input.DispatchMouseEventParams{Type: typ, X: ev.X, Y: ev.Y, Button: input.MouseButtonNone}
	switch ev.Button {
	case "left", "middle", "right":
		params.Button = input.MouseButton(ev.Button)
	case "":
	default:
		return fmt.Errorf("unknown mouse button %q", ev.Button)
	}
	if typ != input.DispatchMouseEventTypeMouseMoved {
		params.ClickCount = 1
	}
	return p.do(ctx, func(ctx context.Context) error {
		_, err := chromedp.Call(ctx, input.DispatchMouseEvent, params)
		return err
	})
}

func (p *cdpPage) DispatchWheel(ctx context.Context, ev WheelEvent) error {
	return p.do(ctx, func(ctx context.Context) error {
		_, err := chromedp.Call(ctx, input.DispatchMouseEvent, input.DispatchMouseEventParams{
			Type:   input.DispatchMouseEventTypeMouseWheel,
			X:      ev.X,
			Y:      ev.Y,
			DeltaX: ev.DeltaX,
			DeltaY: ev.DeltaY,
		})
		return err
	})
}

// DispatchKey sends a key. A down with Text is a keyDown carrying it, which fires keydown,
// keypress and input as a typed character does; without Text it is a rawKeyDown, and only Enter
// also sends the character that submits a form.
func (p *cdpPage) DispatchKey(ctx context.Context, ev KeyEvent) error {
	params := input.DispatchKeyEventParams{Key: ev.Key, Code: ev.Code, Modifiers: int64(ev.Modifiers)}
	if r, ok := keyRune(ev.Key); ok {
		if k, ok := kb.Keys[r]; ok {
			params.WindowsVirtualKeyCode, params.NativeVirtualKeyCode = k.Windows, k.Native
		}
	}
	events := []input.DispatchKeyEventParams{params}
	switch ev.Action {
	case "down":
		events[0].Type = input.DispatchKeyEventTypeRawKeyDown
		if ev.Text != "" {
			events[0].Type, events[0].Text, events[0].UnmodifiedText = input.DispatchKeyEventTypeKeyDown, ev.Text, ev.Text
		} else if ev.Key == "Enter" {
			char := params
			char.Type, char.Text, char.UnmodifiedText = input.DispatchKeyEventTypeChar, "\r", "\r"
			events = append(events, char)
		}
	case "up":
		events[0].Type = input.DispatchKeyEventTypeKeyUp
	default:
		return fmt.Errorf("unknown key action %q", ev.Action)
	}
	return p.do(ctx, func(ctx context.Context) error {
		for _, e := range events {
			if _, err := chromedp.Call(ctx, input.DispatchKeyEvent, e); err != nil {
				return err
			}
		}
		return nil
	})
}

func (p *cdpPage) InsertText(ctx context.Context, text string) error {
	return p.do(ctx, func(ctx context.Context) error {
		_, err := chromedp.Call(ctx, input.InsertText, input.InsertTextParams{Text: text})
		return err
	})
}

func (p *cdpPage) Navigations() uint64 {
	return p.navigations.Load()
}

// Close closes the tab and disposes of its browser context, with its cookies and storage.
func (p *cdpPage) Close() error {
	var err error
	p.closing.Do(func() {
		if cerr := chromedp.Cancel(p.ctx); cerr != nil && !errors.Is(cerr, context.Canceled) {
			err = cerr
		}
	})
	return err
}

// onEvent answers JavaScript dialogs, which the live view does not show and which would
// otherwise block every later operation on the page, and keeps the page in one tab: a window it
// opens is closed and its URL opened in the tab instead. The target events arrive on the page's
// session because chromedp turns on target discovery there.
func (p *cdpPage) onEvent(ev any) {
	var info *target.Info
	switch ev := ev.(type) {
	case *page.EventJavascriptDialogOpening:
		go func() {
			_, _ = chromedp.Call(p.ctx, page.HandleJavaScriptDialog, page.HandleJavaScriptDialogParams{Accept: true})
		}()
		return
	case *fetch.EventRequestPaused:
		go func() {
			_, _ = chromedp.Call(p.ctx, fetch.FailRequest, fetch.FailRequestParams{
				RequestID:   ev.RequestID,
				ErrorReason: network.ErrorReasonBlockedByClient,
			})
		}()
		return
	case *page.EventFrameNavigated:
		if ev.Frame != nil && ev.Frame.ID == cdp.FrameID(p.targetID) {
			p.navigations.Add(1)
		}
		return
	case *page.EventFrameStartedLoading:
		p.onLoading(ev.FrameID, true)
		return
	case *page.EventFrameStoppedLoading:
		p.onLoading(ev.FrameID, false)
		return
	case *target.EventTargetCreated:
		info = ev.TargetInfo
	case *target.EventTargetInfoChanged:
		info = ev.TargetInfo
	default:
		return
	}
	if info == nil || info.Type != "page" || info.OpenerID != p.targetID {
		return
	}
	// The page could navigate itself to the same URL, so only the scheme is checked here.
	if _, err := parseWebURL(info.URL); err != nil {
		return
	}
	if _, seen := p.popups.LoadOrStore(info.TargetID, struct{}{}); seen {
		return
	}
	go p.redirectPopup(info.TargetID, info.URL)
}

func (p *cdpPage) redirectPopup(popup target.ID, url string) {
	_, _ = chromedp.CallBrowser(p.ctx, target.CloseTarget, target.CloseTargetParams{TargetID: popup})
	_ = p.do(p.ctx, func(ctx context.Context) error {
		_, err := chromedp.Call(ctx, page.Navigate, page.NavigateParams{URL: url})
		return err
	})
}
