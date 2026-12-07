package models

import (
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// POST /api/v1/launchers/catalog (#4975): the built-in catalog's metadata for model ids typed by hand, so a provider
// form can show a name, a context window and thinking levels without fetching the gateway's model list. It is the
// lookup discovery fills its models with (enrichModel), with the reference price the reply bar estimates a cost at
// (modelPrice, #25200: the catalog's, else the last OpenRouter list read); nothing is fetched, stored or keyed.

const (
	CatalogLookupMaxIDs   = 100
	CatalogLookupMaxIDLen = 200 // bytes, after trimming
)

func (c *Component) ProviderCatalogRoutes() {
	c.host.Handle("POST /api/v1/launchers/catalog", func(w http.ResponseWriter, r *http.Request) {
		var in struct {
			IDs []string `json:"ids"`
		}
		if err := decodeBody(w, r, &in, 1<<20); err != nil {
			writeBodyErr(w, err, i18n.Err("assistant-models_catalog_routes.err_bad_request"))
			return
		}
		models, err := catalogLookup(in.IDs, c.modelPrice)
		if err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		apierr.WriteJSON(w, struct {
			Models []proto.ProviderModel `json:"models"`
		}{models})
	})
}

// catalogLookup answers each trimmed, nonempty id once, in request order, with what enrichModel fills in for it and
// its price; an id it knows nothing of is left out. The answer is never nil.
func catalogLookup(ids []string, price func(string) *proto.ModelPrice) ([]proto.ProviderModel, error) {
	if len(ids) > CatalogLookupMaxIDs {
		return nil, i18n.Err("assistant-models_catalog_routes.err_too_many", i18n.Args{"max": CatalogLookupMaxIDs})
	}
	out := []proto.ProviderModel{}
	seen := map[string]bool{}
	for _, raw := range ids {
		id := strings.TrimSpace(raw)
		if len(id) > CatalogLookupMaxIDLen {
			return nil, i18n.Err("assistant-models_catalog_routes.err_id_too_long", i18n.Args{"max": CatalogLookupMaxIDLen})
		}
		if id == "" || seen[id] {
			continue
		}
		seen[id] = true
		m := EnrichModel(proto.ProviderModel{ID: id})
		m.Price = price(id)
		if m.Name == "" && m.ContextWindow == 0 && len(m.Efforts) == 0 && m.DefaultEffort == "" && m.Price == nil {
			continue
		}
		out = append(out, m)
	}
	return out, nil
}
