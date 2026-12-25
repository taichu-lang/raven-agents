package sandbox

import "context"

type providerContextKey struct{}

// ContextWithProvider picks the provider that runs the commands of the work done with ctx.
func ContextWithProvider(ctx context.Context, provider Provider) context.Context {
	return context.WithValue(ctx, providerContextKey{}, provider)
}

// ProviderFromContext returns the provider set by ContextWithProvider, nil when none was.
func ProviderFromContext(ctx context.Context) Provider {
	provider, _ := ctx.Value(providerContextKey{}).(Provider)
	return provider
}
