package cardbook

import (
	"github.com/nwverse/persona/server/internal/assistant/ownercard"
	"github.com/nwverse/persona/server/internal/proto"
)

func ownerProposal(ix proto.Interaction) bool { return ownercard.IsProposal(ix) }

// persistentProposal: the card can be made again from its record, so it has no deadline and needs no grace period.
func persistentProposal(ix proto.Interaction) bool {
	return ownerProposal(ix) && ix.Resumable && ix.NoExpiry
}
