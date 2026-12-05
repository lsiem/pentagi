package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	webbrowser "pentagi/pkg/browser"

	"github.com/sirupsen/logrus"
)

const (
	webSessionIntervened = "A human operated the browser since your last action."
	webSessionHelped     = "A human operated the browser."

	// Bounds one page operation, never the wait for a human to hand control back.
	webSessionActionTimeout = 60 * time.Second
)

type webSession struct {
	flowID    int64
	taskID    *int64
	subtaskID *int64
	dataDir   string
	bs        BrowserSessions
	scp       ScreenshotProvider
	gate      HelpGate

	mu   sync.Mutex
	refs map[int]int64 // replaced by every action, cleared by a failed one
}

func NewWebSessionTool(
	flowID int64, taskID, subtaskID *int64,
	dataDir string,
	bs BrowserSessions,
	scp ScreenshotProvider,
	gate HelpGate,
) Tool {
	return &webSession{
		flowID:    flowID,
		taskID:    taskID,
		subtaskID: subtaskID,
		dataDir:   dataDir,
		bs:        bs,
		scp:       scp,
		gate:      gate,
	}
}

func (w *webSession) IsAvailable() bool {
	return w.bs != nil && w.bs.Enabled()
}

type webSessionStep func(ctx context.Context, page webbrowser.Page) error

func (w *webSession) Handle(ctx context.Context, name string, args json.RawMessage) (string, error) {
	if !w.IsAvailable() {
		return "", errors.New("web_session is not available")
	}
	switch name {
	case WebSessionToolName:
	case WebSessionHelpToolName:
		return w.requestHelp(ctx, args)
	default:
		return "", fmt.Errorf("unknown tool: %s", name)
	}

	var action WebSessionAction
	if err := json.Unmarshal(args, &action); err != nil {
		return "", fmt.Errorf("failed to unmarshal web_session action: %w", err)
	}

	var step webSessionStep
	switch action.Action {
	case "read":
	case "open":
		target := strings.TrimSpace(action.Url)
		if err := webbrowser.ValidateURL(target); err != nil {
			return fmt.Sprintf("cannot open %q: %v", target, err), nil
		}
		step = func(ctx context.Context, page webbrowser.Page) error { return page.Navigate(ctx, target) }
	case "click", "type", "select":
		nodeID, ok := w.node(action.Ref)
		if !ok {
			return fmt.Sprintf("element [%d] is not on the current page: read the page again "+
				"and use a number from that result", action.Ref), nil
		}
		step = elementStep(action, nodeID)
	case "press":
		if action.Key == "" {
			return "press needs a key, such as Enter", nil
		}
		step = func(ctx context.Context, page webbrowser.Page) error { return page.Press(ctx, action.Key) }
	case "scroll":
		step = func(ctx context.Context, page webbrowser.Page) error {
			return page.Scroll(ctx, float64(action.DeltaY))
		}
	case "back":
		step = func(ctx context.Context, page webbrowser.Page) error { return page.Back(ctx) }
	default:
		return "", fmt.Errorf("unknown web_session action: %q", action.Action)
	}

	return w.run(ctx, action.Action, step)
}

func elementStep(action WebSessionAction, nodeID int64) webSessionStep {
	switch action.Action {
	case "click":
		return func(ctx context.Context, page webbrowser.Page) error { return page.Click(ctx, nodeID) }
	case "type":
		return func(ctx context.Context, page webbrowser.Page) error { return page.Type(ctx, nodeID, action.Text) }
	default:
		return func(ctx context.Context, page webbrowser.Page) error { return page.Select(ctx, nodeID, action.Text) }
	}
}

// requestHelp holds the agent, with its owner marked waiting, until a human answers by releasing
// control or by sending the flow or one of its assistants an input.
func (w *webSession) requestHelp(ctx context.Context, args json.RawMessage) (string, error) {
	if w.gate == nil {
		return "", errors.New("web_session_help is not available")
	}
	var help WebSessionHelp
	if err := json.Unmarshal(args, &help); err != nil {
		return "", fmt.Errorf("failed to unmarshal web_session_help arguments: %w", err)
	}
	reason := strings.TrimSpace(help.Message)
	if reason == "" {
		return "", errors.New("web_session_help message is required")
	}

	logger := w.logger(ctx, "help")
	session, result, err := w.acquire(ctx, logger)
	if session == nil {
		return result, err
	}

	leave, err := w.gate.EnterWaiting(ctx)
	if err != nil {
		return "", fmt.Errorf("failed to mark the agent waiting for help: %w", err)
	}
	note, err := session.RequestHelp(ctx, reason)
	leave()
	switch {
	case err == nil:
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, webbrowser.ErrHelpPending):
		return "another agent of this flow is already waiting for the operator; " +
			"continue without the browser or call web_session_help again later", nil
	default:
		return fmt.Sprintf("the browser session ended before the operator answered (%v); "+
			"the next web_session action starts a new browser with no page open", err), nil
	}

	var b strings.Builder
	b.WriteString(webSessionHelped + "\n")
	if note != "" {
		b.WriteString("Note: " + note + "\n")
	}
	b.WriteString("\n")
	_, page, err := w.perform(ctx, logger, session, "read", nil)
	if err != nil {
		return "", err
	}
	return b.String() + page, nil
}

func (w *webSession) logger(ctx context.Context, actionName string) *logrus.Entry {
	return logrus.WithContext(ctx).WithFields(enrichLogrusFields(w.flowID, w.taskID, w.subtaskID, logrus.Fields{
		"tool":   WebSessionToolName,
		"action": actionName,
	}))
}

// acquire returns the flow's session or, without one, the result to hand the agent.
func (w *webSession) acquire(ctx context.Context, logger *logrus.Entry) (*webbrowser.Session, string, error) {
	session, err := w.bs.Acquire(ctx, w.flowID)
	if err == nil {
		return session, "", nil
	}
	if ctx.Err() != nil {
		return nil, "", ctx.Err()
	}
	logger.WithError(err).Warn("failed to open a browser session")
	return nil, fmt.Sprintf("web_session could not open a browser: %v", err), nil
}

func (w *webSession) run(ctx context.Context, actionName string, step webSessionStep) (string, error) {
	logger := w.logger(ctx, actionName)
	session, result, err := w.acquire(ctx, logger)
	if session == nil {
		return result, err
	}
	intervention, result, err := w.perform(ctx, logger, session, actionName, step)
	if err != nil {
		return "", err
	}
	return interventionPrefix(intervention) + result, nil
}

// perform applies step, when there is one, and reads the page back in the same turn of control, so
// a human cannot change the page between the action and the snapshot the agent receives. Its
// result is the snapshot, or what went wrong, without the intervention prefix.
func (w *webSession) perform(
	ctx context.Context,
	logger *logrus.Entry,
	session *webbrowser.Session,
	actionName string,
	step webSessionStep,
) (webbrowser.Intervention, string, error) {

	var (
		snapshot   webbrowser.Snapshot
		pageURL    string
		screenshot []byte
	)
	intervention, err := session.Do(ctx, func(page webbrowser.Page) error {
		opCtx, cancel := context.WithTimeout(ctx, webSessionActionTimeout)
		defer cancel()

		if step != nil {
			if err := step(opCtx, page); err != nil {
				return err
			}
		}
		url, title, err := page.Location(opCtx)
		if err != nil {
			return err
		}
		elements, text, err := page.Elements(opCtx)
		if err != nil {
			return err
		}
		pageURL, snapshot = url, webbrowser.Render(url, title, text, elements)

		if step != nil {
			screenshot, err = page.Screenshot(opCtx)
			if errors.Is(err, webbrowser.ErrPageLost) {
				return err
			}
			if err != nil {
				logger.WithError(err).Warn("failed to take a web session screenshot")
			}
		}
		return nil
	})

	switch {
	case err == nil:
	case ctx.Err() != nil:
		return intervention, "", ctx.Err()
	case pageLost(err):
		w.setRefs(nil)
		// A lost page is discarded so the next Acquire opens a new one. A closed session has
		// already left the registry; discarding by flow would close the fresh session another
		// agent of the flow may have opened since.
		if !errors.Is(err, webbrowser.ErrSessionClosed) {
			w.bs.Discard(w.flowID)
		}
		logger.WithError(err).Warn("browser session lost")
		return intervention, fmt.Sprintf("the browser session was lost (%v); the next web_session action "+
			"starts a new browser with no page open", err), nil
	default:
		w.setRefs(nil)
		return intervention, fmt.Sprintf("web_session %s failed: %v. Read the page again before acting on it.",
			actionName, err), nil
	}

	w.setRefs(snapshot.Refs)
	if screenshot != nil {
		w.storeScreenshot(ctx, logger, screenshot, pageURL)
	}
	return intervention, snapshot.Text, nil
}

func (w *webSession) storeScreenshot(ctx context.Context, logger *logrus.Entry, png []byte, url string) {
	if w.scp == nil {
		return
	}
	name, err := saveScreenshot(w.dataDir, w.flowID, png)
	if err != nil {
		logger.WithError(err).Warn("failed to save a web session screenshot")
		return
	}
	if _, err := w.scp.PutScreenshot(ctx, name, url, w.taskID, w.subtaskID); err != nil {
		logger.WithError(err).Warn("failed to register a web session screenshot")
	}
}

func (w *webSession) node(ref int) (int64, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	nodeID, ok := w.refs[ref]
	return nodeID, ok
}

func (w *webSession) setRefs(refs map[int]int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.refs = refs
}

func interventionPrefix(intervention webbrowser.Intervention) string {
	if !intervention.Occurred {
		return ""
	}
	var b strings.Builder
	b.WriteString(webSessionIntervened + "\n")
	if intervention.Note != "" {
		b.WriteString("Note: " + intervention.Note + "\n")
	}
	b.WriteString("\n")
	return b.String()
}

// pageLost tells a browser that is gone from an action the agent can correct.
func pageLost(err error) bool {
	return errors.Is(err, webbrowser.ErrPageLost) ||
		errors.Is(err, webbrowser.ErrSessionClosed) ||
		errors.Is(err, io.ErrUnexpectedEOF) ||
		errors.Is(err, io.EOF)
}
