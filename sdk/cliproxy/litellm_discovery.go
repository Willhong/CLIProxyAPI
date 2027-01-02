package cliproxy

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

func liteLLMDiscoveryGroup(cfg *config.Config, a *coreauth.Auth) *config.OpenAICompatibility {
	if cfg == nil || cfg.Home.Enabled || a == nil || a.Disabled || a.Status == coreauth.StatusDisabled || a.Attributes["litellm_discovery"] != "true" {
		return nil
	}
	name := a.Attributes["compat_name"]
	key := strings.TrimSpace(a.Attributes[coreauth.AttributeAPIKey])
	if key == "" || strings.TrimSpace(a.Attributes["base_url"]) == "" {
		return nil
	}
	group := coreauth.ResolveIndexedCatalogOpenAICompatConfig(cfg.OpenAICompatibility, a, name)
	if group == nil || !group.LiteLLMDiscovery || len(group.Models) != 0 || group.Prefix == "" || group.Prefix != a.Prefix || group.Name != name {
		return nil
	}
	for _, entry := range group.APIKeyEntries {
		if strings.TrimSpace(entry.APIKey) == key && strings.TrimSpace(entry.ProxyURL) == a.ProxyURL {
			return group
		}
	}
	return nil
}

func (s *Service) runLiteLLMDiscovery(ctx context.Context) {
	if s.coreManager == nil {
		return
	}
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for ctx.Err() == nil {
		s.refreshLiteLLMModels(ctx)
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) refreshLiteLLMModels(ctx context.Context) {
	cfg := s.currentConfig()
	if cfg == nil || cfg.Home.Enabled {
		return
	}
	for i, group := range cfg.OpenAICompatibility {
		if group.Disabled || !group.LiteLLMDiscovery {
			continue
		}
		provider := util.OpenAICompatibleProviderKey(group.Name)
		for _, id := range s.coreManager.IDsByProvider(provider) {
			a, ok := s.coreManager.GetByID(id)
			if !ok || liteLLMDiscoveryGroup(cfg, a) != &cfg.OpenAICompatibility[i] {
				continue
			}
			key, base := strings.TrimSpace(a.Attributes[coreauth.AttributeAPIKey]), strings.TrimSpace(group.BaseURL)
			proxy := a.ProxyURL
			if proxy == "" {
				proxy = cfg.ProxyURL
			}
			reg := registry.GetGlobalRegistry()
			previous, epoch := reg.GetModelsAndEpochForClient(id)
			data, errFetch := registry.ReadLiteLLMCatalog(ctx, base, key, proxy)
			if ctx.Err() != nil || s.currentConfig() != cfg {
				return
			}
			if errFetch != nil {
				log.WithField("provider", provider).Warn("LiteLLM discovery failed; keeping last catalog")
				continue
			}
			models, errParse := liteLLMModels(data, group.Name, a.Prefix)
			if errParse != nil {
				log.WithField("provider", provider).Warn("invalid LiteLLM catalog; keeping last catalog")
				continue
			}
			if reflect.DeepEqual(previous, models) {
				continue
			}
			// Fence both config reloads and credential replacement while the GET was in flight.
			changed := s.coreManager.PublishIfRegistrationCurrentContext(ctx, id, a.RegistrationEpoch, a.Prefix, a.Provider, false, a.AuthKind(), a.Attributes, func(*coreauth.Auth) bool {
				s.cfgMu.RLock()
				defer s.cfgMu.RUnlock()
				if s.cfg != cfg || ctx.Err() != nil {
					return false
				}
				_, applied := reg.ReplaceClientModels(id, provider, epoch, models)
				return applied
			})
			if changed {
				s.reconcileRegisteredModelStates(ctx, a)
				s.coreManager.RefreshSchedulerEntry(id)
				log.WithField("provider", provider).Infof("updated LiteLLM catalog: %d models", len(models))
			}
		}
	}
}

// Only use the public model name and capability metadata, never deployment parameters.
func liteLLMModels(data []byte, owner, prefix string) ([]*ModelInfo, error) {
	var catalog struct {
		Data []struct {
			Name string `json:"model_name"`
			Info struct {
				Mode      string   `json:"mode"`
				Context   int      `json:"max_input_tokens"`
				Output    int      `json:"max_output_tokens"`
				Vision    bool     `json:"supports_vision"`
				Reasoning bool     `json:"supports_reasoning"`
				Levels    []string `json:"reasoning_effort_levels"`
			} `json:"model_info"`
		} `json:"data"`
	}
	if errDecode := json.Unmarshal(data, &catalog); errDecode != nil || catalog.Data == nil {
		return nil, errors.New("missing LiteLLM model list")
	}
	var models []*ModelInfo
	seen := make(map[string]bool)
	for _, row := range catalog.Data {
		name, info := row.Name, row.Info
		if name == "" || strings.TrimSpace(name) != name || strings.ContainsAny(name, "\r\n\t()") {
			return nil, errors.New("invalid LiteLLM model name")
		}
		if seen[name] || strings.Contains(name, "*") || (info.Mode != "" && info.Mode != "chat") {
			continue
		}
		seen[name] = true
		model := &ModelInfo{
			ID: prefix + "/" + name, MetadataModelID: name, Object: "model", OwnedBy: owner,
			DisplayName: owner + " · " + name, Type: "openai-compatibility",
			ContextLength: info.Context, MaxContextLength: info.Context, MaxCompletionTokens: info.Output,
			ExplicitInputModalities: true, SupportedInputModalities: []string{"text"},
			SupportedOutputModalities: []string{"text"},
		}
		if info.Vision {
			model.SupportedInputModalities = append(model.SupportedInputModalities, "image")
		}
		if info.Reasoning {
			if len(info.Levels) == 0 {
				info.Levels = []string{"low", "medium", "high"}
			}
			model.Thinking = &registry.ThinkingSupport{Levels: info.Levels}
			model.ExplicitThinking = true
		}
		models = append(models, model)
	}
	return models, nil
}
