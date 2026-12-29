package assistantwire

// navigationRoutes are the user's navigation choices (the start page, #9071): the default manager keeps them in its
// settings (navigation.go there); the hub relays them like Routes, and the apps hear of a change as the `navigation`
// ws.broadcast.
var navigationRoutes = []string{
	"GET /api/v1/navigation",
	"PUT /api/v1/navigation",
	"PATCH /api/v1/navigation",
}

// CapabilityNavigationTabs: the default manager keeps navigation's `tabs`, the pages pinned to a phone's tab bar
// (#24479, docs/protocol/protocol.md "Navigation"); the hub lists it in hello.features with the manager's others. A
// client without it keeps its pins on the device and hands them over once it is there.
const CapabilityNavigationTabs = "navigation_tabs"

const CapabilityNavigationSidebarVisibilityV1 = "navigation_sidebar_visibility_v1"

// CapabilityNavigationSidebarVisibilityV2: all sidebar pages (built-in pages including the sidebar `settings` row,
// and `p:<extension>/<page>` extension pages) are hidden by default and enabled explicitly via `sidebar_enabled`
// (`enable_page` / `disable_page` on PATCH /api/v1/navigation); `sidebar_omitted` retains v1 omission precedence.
const CapabilityNavigationSidebarVisibilityV2 = "navigation_sidebar_visibility_v2"

func init() { Routes = append(Routes, navigationRoutes...) }
