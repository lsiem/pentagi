package providers

import (
	"encoding/json"
	"testing"

	"pentagi/pkg/templates"
	"pentagi/pkg/tools"
)

func TestHandlers_GetAskAdviceHandler_OffersWebSessionToTheEnricherOnlyWhenTheExecutorDoes(t *testing.T) {
	assertWebSessionOffer(t, templates.PromptTypeEnricher, func(fp *flowProvider) error {
		handler, err := fp.GetAskAdviceHandler(t.Context(), nil, nil)
		if err != nil {
			return err
		}
		_, err = handler(t.Context(), tools.AdviceToolName, json.RawMessage(`{"question":"how?"}`))
		return err
	})
}

func TestHandlers_GetSubtaskSearcherHandler_OffersWebSessionOnlyWhenTheExecutorDoes(t *testing.T) {
	assertWebSessionOffer(t, templates.PromptTypeSearcher, func(fp *flowProvider) error {
		handler, err := fp.GetSubtaskSearcherHandler(t.Context(), nil, nil)
		if err != nil {
			return err
		}
		_, err = handler(t.Context(), tools.SearchToolName, json.RawMessage(`{"question":"what?"}`))
		return err
	})
}

func TestHandlers_GetTaskSearcherHandler_OffersWebSessionOnlyWhenTheExecutorDoes(t *testing.T) {
	assertWebSessionOffer(t, templates.PromptTypeSearcher, func(fp *flowProvider) error {
		handler, err := fp.GetTaskSearcherHandler(t.Context(), 1)
		if err != nil {
			return err
		}
		_, err = handler(t.Context(), tools.SearchToolName, json.RawMessage(`{"question":"what?"}`))
		return err
	})
}
