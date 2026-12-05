// Test doubles and helpers shared by more than one test file; a single file's helper stays in that file.

package providers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"pentagi/pkg/cast"
	"pentagi/pkg/config"
	"pentagi/pkg/database"
	"pentagi/pkg/providers/pconfig"
	"pentagi/pkg/providers/provider"
	"pentagi/pkg/providers/tester/mock"
	"pentagi/pkg/templates"
	"pentagi/pkg/tools"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/vxcontrol/langchaingo/llms"
)

func newFlowProvider() *flowProvider {
	return &flowProvider{
		mx:              &sync.RWMutex{},
		cfg:             &config.Config{DataDir: "testdata"},
		summarizerCache: newSummarizerCache(),
		callCounter:     &atomic.Int64{},
		maxGACallsLimit: maxGeneralAgentChainIterations,
		maxLACallsLimit: maxLimitedAgentChainIterations,
		buildMonitor: func() *executionMonitor {
			return &executionMonitor{
				enabled: false,
			}
		},
	}
}

// errPromptRecorded ends an entry once the system prompt it renders has been recorded.
var errPromptRecorded = errors.New("prompt recorded")

// recordingPrompter renders every template with the shipped prompts and records the one of type stop.
type recordingPrompter struct {
	templates.Prompter
	stop     templates.PromptType
	rendered string
}

func (p *recordingPrompter) RenderTemplate(promptType templates.PromptType, params any) (string, error) {
	out, err := p.Prompter.RenderTemplate(promptType, params)
	if err != nil || promptType != p.stop {
		return out, err
	}
	p.rendered = out
	return "", errPromptRecorded
}

// promptQuerier answers the reads the prompt-rendering entries make for a flow with one task, of the given
// input, and no subtasks.
type promptQuerier struct {
	database.Querier
	input string
}

func (q promptQuerier) GetFlowTasks(context.Context, int64) ([]database.Task, error) {
	return []database.Task{{ID: 1, FlowID: 1, Title: "task", Input: q.input}}, nil
}

func (promptQuerier) GetFlowSubtasks(context.Context, int64) ([]database.Subtask, error) {
	return nil, nil
}

func (q promptQuerier) GetTask(context.Context, int64) (database.Task, error) {
	return database.Task{ID: 1, FlowID: 1, Title: "task", Input: q.input}, nil
}

func (promptQuerier) GetAssistantUseAgents(context.Context, int64) (bool, error) {
	return true, nil
}

// webSessionOfferExecutor offers web_session and web_session_help as its fields say.
type webSessionOfferExecutor struct {
	tools.FlowToolsExecutor
	session, help bool
}

func (e webSessionOfferExecutor) WebSessionOffer() (session, help bool) { return e.session, e.help }

// assertWebSessionOffer runs entry once per offer of the executor and checks that the system prompt of type
// stop names web_session and web_session_help exactly when they are offered.
func assertWebSessionOffer(t *testing.T, stop templates.PromptType, entry func(fp *flowProvider) error) {
	t.Helper()
	for _, tt := range []struct {
		name          string
		session, help bool
	}{
		{"session and help", true, true},
		{"session only", true, false},
		{"neither", false, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			prompter := &recordingPrompter{Prompter: templates.NewDefaultPrompter(), stop: stop}
			fp := newFlowProvider()
			fp.flowID = 1
			fp.db = promptQuerier{input: "input"}
			fp.prompter = prompter
			fp.executor = webSessionOfferExecutor{session: tt.session, help: tt.help}
			fp.Provider = mock.NewProvider(provider.ProviderOpenAI, "openai", "model")

			require.ErrorIs(t, entry(fp), errPromptRecorded)
			withoutHelp := strings.ReplaceAll(prompter.rendered, "web_session_help", "")
			assert.Equal(t, tt.session, strings.Contains(withoutHelp, "web_session"), "web_session named")
			assert.Equal(t, tt.help, strings.Contains(prompter.rendered, "web_session_help"), "web_session_help named")
		})
	}
}

// fakeCallProvider stands in for the provider callWithSetupRetries calls; only Call is implemented.
type fakeCallProvider struct {
	provider.Provider
	callCount int
	failTimes int
	err       error
	result    string
}

func (f *fakeCallProvider) Call(ctx context.Context, opt pconfig.ProviderOptionsType, prompt string) (string, error) {
	f.callCount++
	if f.callCount <= f.failTimes {
		return "", f.err
	}
	return f.result, nil
}

func checkFor(t *testing.T, door string, checks []RoutingCheck) RoutingCheck {
	t.Helper()

	for _, check := range checks {
		if check.Door == door {
			return check
		}
	}
	t.Fatalf("no check for door %q", door)
	return RoutingCheck{}
}

// customDoor builds door against a gateway serving model, with block as the simple section of the empty config.
func customDoor(
	t *testing.T, model string, block map[string]any, door registryEntry,
) (provider.Provider, *map[string]any) {
	t.Helper()

	srv, body := gatewayServing(t, model)
	cfg := &config.Config{LLMServerKey: "k", LLMServerURL: srv.URL, LLMServerModel: model}

	var asMap map[string]any
	if err := json.Unmarshal([]byte(pconfig.EmptyProviderConfigRaw), &asMap); err != nil {
		t.Fatalf("template: %v", err)
	}
	asMap[string(pconfig.OptionsTypeSimple)] = block
	patched, _ := json.Marshal(asMap)

	providerConfig, err := door.BuildConfig(cfg, patched)
	if err != nil {
		t.Fatalf("config: %v", err)
	}

	prov, err := door.New(cfg, provider.DefaultProviderNameCustom, providerConfig)
	if err != nil {
		t.Fatalf("provider: %v", err)
	}

	return prov, body
}

func gatewayServing(t *testing.T, name string) (*httptest.Server, *map[string]any) {
	t.Helper()

	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/models" {
			fmt.Fprintf(w, `{"data":[{"id":%q,"supported_parameters":["tools","reasoning"]}]}`, name)
			return
		}
		raw, _ := io.ReadAll(r.Body)
		body = nil
		_ = json.Unmarshal(raw, &body)
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":"x","object":"chat.completion","choices":[{"index":0,`+
			`"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	t.Cleanup(srv.Close)

	return srv, &body
}

func windowCompactionChain(turns, bytesPerTurn int) []llms.MessageContent {
	chain := []llms.MessageContent{
		llms.TextParts(llms.ChatMessageTypeSystem, "you are a tester"),
	}
	for range turns {
		chain = append(chain,
			llms.TextParts(llms.ChatMessageTypeHuman, strings.Repeat("q", bytesPerTurn)),
			llms.TextParts(llms.ChatMessageTypeAI, strings.Repeat("a", bytesPerTurn)),
		)
	}

	return chain
}

func windowCompactionBytes(chain []llms.MessageContent) int {
	size := 0
	for idx := range chain {
		size += cast.CalculateMessageSize(&chain[idx])
	}

	return size
}

// windowCompactionTools is one tool whose schema marshals to description+100 bytes.
func windowCompactionTools(description int) []llms.Tool {
	return []llms.Tool{{
		Type: "function",
		Function: &llms.FunctionDefinition{
			Name:        "terminal",
			Description: strings.Repeat("d", description),
			Parameters:  map[string]any{"type": "object"},
		},
	}}
}
