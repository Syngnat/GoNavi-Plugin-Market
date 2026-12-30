// Command a6api-ai-provider forwards OpenAI-compatible chat requests to the A6API gateway.
// The declared models are configuration targets for the upstream, not locally implemented models.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"time"

	plugin "github.com/Syngnat/GoNavi/sdk/go"
)

const (
	providerID   = "a6api"
	providerName = "A6API"

	contextWindow128K = 128000
	contextWindow200K = 200000
	contextWindow256K = 262144
	maxOutputTokens   = 16384
)

func main() {
	root, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := serve(root); err != nil {
		// Keep diagnostics constant: upstream errors and configuration may contain secrets.
		if _, writeErr := fmt.Fprintln(os.Stderr, "AI provider stopped with an error"); writeErr != nil {
			os.Exit(2)
		}
		os.Exit(1)
	}
}

// providerModels mirrors contributes.aiProviders[0].models in gonavi.plugin.json exactly.
func providerModels() []plugin.AIModel {
	return []plugin.AIModel{
		{ID: "gpt-5.4", Name: "GPT-5.4", ContextWindow: contextWindow200K, MaxOutputTokens: maxOutputTokens},
		{ID: "gpt-5.2", Name: "GPT-5.2", ContextWindow: contextWindow200K, MaxOutputTokens: maxOutputTokens},
		{ID: "gpt-4.1", Name: "GPT-4.1", ContextWindow: contextWindow128K, MaxOutputTokens: maxOutputTokens},
		{ID: "gpt-4o", Name: "GPT-4o", ContextWindow: contextWindow128K, MaxOutputTokens: maxOutputTokens},
		{ID: "claude-sonnet-4-5", Name: "Claude Sonnet 4.5", ContextWindow: contextWindow200K, MaxOutputTokens: maxOutputTokens},
		{ID: "claude-opus-4-1", Name: "Claude Opus 4.1", ContextWindow: contextWindow200K, MaxOutputTokens: maxOutputTokens},
		{ID: "gemini-2.5-pro", Name: "Gemini 2.5 Pro", ContextWindow: contextWindow256K, MaxOutputTokens: maxOutputTokens},
		{ID: "gemini-2.5-flash", Name: "Gemini 2.5 Flash", ContextWindow: contextWindow256K, MaxOutputTokens: maxOutputTokens},
		{ID: "deepseek-chat", Name: "DeepSeek Chat", ContextWindow: contextWindow128K, MaxOutputTokens: maxOutputTokens},
		{ID: "deepseek-reasoner", Name: "DeepSeek Reasoner", ContextWindow: contextWindow128K, MaxOutputTokens: maxOutputTokens},
		{ID: "qwen3-max", Name: "Qwen3 Max", ContextWindow: contextWindow128K, MaxOutputTokens: maxOutputTokens},
		{ID: "glm-4.7", Name: "GLM-4.7", ContextWindow: contextWindow128K, MaxOutputTokens: maxOutputTokens},
	}
}

func serve(ctx context.Context) error {
	upstream := newHTTPProvider()
	defer upstream.client.CloseIdleConnections()
	dispatcher, err := plugin.NewAIProviderDispatcher(ctx, plugin.AIProviderOptions{
		Providers: map[string]plugin.AIProviderRegistration{
			providerID: {Models: providerModels(), SupportsTools: true, Generate: upstream.generate},
		},
	})
	if err != nil {
		return failure("generation_failed")
	}
	server := plugin.NewServer(plugin.Options{
		Handlers: newHandlers(dispatcher, newAccountService()),
		OnClose:  dispatcher.Abort,
	})
	serveErr := server.ServeStdio(ctx)
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	if err := dispatcher.Close(cleanup); err != nil {
		return err
	}
	if serveErr != nil && !errors.Is(serveErr, context.Canceled) {
		return failure("generation_failed")
	}
	return nil
}

// newHandlers binds every command declared in gonavi.plugin.json to its
// implementation, so a missing entry fails this build rather than the window.
func newHandlers(dispatcher *plugin.AIProviderDispatcher, account *accountService) map[string]plugin.Handler {
	return map[string]plugin.Handler{
		"provider":                   dispatcher.Handle,
		"account.login":              account.login,
		"account.poll":               account.poll,
		"account.status":             account.status,
		"account.keys":               account.keys,
		"account.groups":             account.groups,
		"account.listModels":         account.listModels,
		"account.createKey":          account.createKey,
		"account.updateKey":          account.updateKey,
		"account.deleteKey":          account.deleteKey,
		"account.logout":             account.logout,
		"account.benefits":           account.benefits,
		"account.benefitsCredential": account.benefitsCredential,
		"account.benefitsCheckin":    account.benefitsCheckin,
	}
}
