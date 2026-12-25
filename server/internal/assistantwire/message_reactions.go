package assistantwire

// ReactionRoutes are relayed only after the hub checks the device or guest.
var ReactionRoutes = []string{
	"GET /api/v1/sessions/{mid}/{sid}/reactions",
	"PUT /api/v1/sessions/{mid}/{sid}/reactions",
	"DELETE /api/v1/sessions/{mid}/{sid}/reactions",
}

func init() { Routes = append(Routes, ReactionRoutes...) }
