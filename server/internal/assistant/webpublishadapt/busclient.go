package webpublishadapt

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
)

type busClientAdapter struct {
	client *bus.Client
}

// BusHubClientFrom adapts a Hub implementation (such as *assistant.BusHub) exposing Client() *bus.Client
// into a typed HubClient without adding wrapper methods to the assistant root package.
func BusHubClientFrom(hub any) HubClient {
	if hub == nil {
		return nil
	}
	if hc, ok := hub.(HubClient); ok {
		return hc
	}
	if provider, ok := hub.(interface{ Client() *bus.Client }); ok {
		if c := provider.Client(); c != nil {
			return busClientAdapter{client: c}
		}
	}
	return nil
}

func (b busClientAdapter) ArtifactsConfig(ctx context.Context) (assistantwire.ArtifactBusConfig, error) {
	return buswire.Call(ctx, b.client, assistantwire.MethodArtifactsConfig, buswire.None{})
}

func (b busClientAdapter) ArtifactsBlobsHas(ctx context.Context, p assistantwire.ArtifactBlobsHasParams) (assistantwire.ArtifactBlobsHasResult, error) {
	return buswire.Call(ctx, b.client, assistantwire.MethodArtifactsBlobsHas, p)
}

func (b busClientAdapter) ArtifactsBlobPut(ctx context.Context, p assistantwire.ArtifactBlobPutParams) (assistantwire.ArtifactBlobPutResult, error) {
	return buswire.Call(ctx, b.client, assistantwire.MethodArtifactsBlobPut, p)
}

func (b busClientAdapter) ArtifactsDraftSubmit(ctx context.Context, p assistantwire.ArtifactDraftSubmitParams) (assistantwire.ArtifactDraftSubmitResult, error) {
	return buswire.Call(ctx, b.client, assistantwire.MethodArtifactsDraftSubmit, p)
}

func (b busClientAdapter) ArtifactsDraftBindCard(ctx context.Context, p assistantwire.ArtifactDraftBindCardParams) error {
	_, err := buswire.Call(ctx, b.client, assistantwire.MethodArtifactsDraftBindCard, p)
	return err
}

func (b busClientAdapter) ArtifactsDraftWithdraw(ctx context.Context, p assistantwire.ArtifactDraftWithdrawParams) (assistantwire.ArtifactDraftWithdrawResult, error) {
	return buswire.Call(ctx, b.client, assistantwire.MethodArtifactsDraftWithdraw, p)
}

func (b busClientAdapter) ArtifactsUnpublish(ctx context.Context, p assistantwire.ArtifactUnpublishParams) (assistantwire.ArtifactUnpublishResult, error) {
	return buswire.Call(ctx, b.client, assistantwire.MethodArtifactsUnpublish, p)
}

func (b busClientAdapter) ArtifactsConversationList(ctx context.Context, p assistantwire.ArtifactConversationListParams) (assistantwire.ArtifactConversationListResult, error) {
	return buswire.Call(ctx, b.client, assistantwire.MethodArtifactsConversationList, p)
}
