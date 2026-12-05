package providers

import (
	"testing"

	"pentagi/pkg/templates"
)

func TestAssistant_PrepareAgentChain_OffersWebSessionOnlyWhenTheExecutorDoes(t *testing.T) {
	assertWebSessionOffer(t, templates.PromptTypeAssistant, func(fp *flowProvider) error {
		ap := &assistantProvider{id: 1, fp: *fp}
		_, err := ap.PrepareAgentChain(t.Context())
		return err
	})
}
