package application

import (
	"context"

	"github.com/taichu-lang/raven-agents/apiserver/configs"
	"github.com/taichu-lang/raven-agents/generative/underlying"
)

type DefaultProviderRouter struct {
	cfg    *configs.Config
	models map[string]*underlying.Catalog
}

func NewDefaultGenerativeRouter(
	cfg *configs.Config,
	catalogs configs.ModelCatalogSlice,
) *DefaultProviderRouter {
	models := make(map[string]*underlying.Catalog)
	for _, catalog := range catalogs {
		models[catalog.ID] = catalog
	}

	return &DefaultProviderRouter{
		cfg:    cfg,
		models: models,
	}
}

func (r *DefaultProviderRouter) Pick(_ context.Context, model string) *underlying.ProviderOptions {
	catalog, ok := r.models[model]
	if !ok {
		return nil
	}

	for _, p := range r.cfg.Providers {
		if underlying.Lab(p.Name) == catalog.Lab {
			return &underlying.ProviderOptions{
				ApiKey:        p.ApiKey,
				Protocol:      p.GetProtocol(catalog.Kind()),
				BaseURL:       p.BaseURL,
				TextPath:      p.TextPath,
				ImageGenPath:  p.ImageGenPath,
				ImageEditPath: p.ImageEditPath,
				Instructions:  r.cfg.Instructions,
				Catalog:       catalog,
				Alias:         p.GetAlias(model),
			}
		}
	}

	return nil
}
