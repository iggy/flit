// Package models discovers the models each configured provider offers, from
// its /models endpoint, with small adapters for the shapes OpenRouter,
// llama.cpp and gomodel return. There is no model database and no name
// matching: what the provider says, corrected by an optional YAML override
// file, is all flit knows.
package models

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path"
	"slices"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/iggy/flit/server/internal/config"
)

// Model is one model as flit knows it.
type Model struct {
	Provider          string
	ID                string
	DisplayName       string
	ContextLength     int64
	SupportsTools     bool
	SupportsReasoning bool
	SupportsVision    bool
	Efforts           []string
	Loaded            bool
	// State is a llama.cpp router model's state ("" for other servers).
	State      State
	Discovered bool
	Overridden bool
}

// State is a llama.cpp router model's state, as it reports it.
type State string

// States a llama.cpp router reports (and StateFailed for a failed load).
const (
	StateUnloaded State = "unloaded"
	StateLoading  State = "loading"
	StateLoaded   State = "loaded"
	StateSleeping State = "sleeping"
	StateFailed   State = "failed"
)

// ProviderStatus is how discovery went for one provider.
type ProviderStatus struct {
	Name       string
	BaseURL    string
	Kind       Kind
	ModelCount int
	Refreshed  time.Time
	Err        string
	// CanLoad: a llama.cpp router, whose models flit can load and unload.
	CanLoad bool
}

// Override corrects or adds a model. Unset fields leave discovered values
// alone. YAML shape (file named by model_overrides_file):
//
//	local:                      # provider name
//	  qwen3-coder:              # model id
//	    context_length: 131072
//	    tools: true
//	    reasoning: true
//	    efforts: [low, medium, high]
//
// A model id may be a glob (path.Match: * ? [..]) to cover a family, e.g.
// "*gpt-6*" or "us.openai.*". An exact id beats a glob, and of two globs
// the one with more literal characters wins. Globs only adjust discovered
// models; they never add one.
type Override struct {
	DisplayName   string   `yaml:"display_name"`
	ContextLength *int64   `yaml:"context_length"`
	Tools         *bool    `yaml:"tools"`
	Reasoning     *bool    `yaml:"reasoning"`
	Vision        *bool    `yaml:"vision"`
	Efforts       []string `yaml:"efforts"`
}

// discoveryTimeout bounds one provider's /models call.
const discoveryTimeout = 20 * time.Second

// Catalog holds discovered models.
type Catalog struct {
	cfg           func() config.Config
	overridesPath func() string
	log           *slog.Logger
	http          *http.Client

	mu         sync.RWMutex
	discovered map[string][]Model // provider -> models as discovered
	status     map[string]ProviderStatus
	overrides  map[string]map[string]Override
	overErr    error
}

// NewCatalog returns an empty Catalog; call Refresh to fill it.
// overridesPath returns the override file's path (it may not exist).
func NewCatalog(cfg func() config.Config, overridesPath func() string, log *slog.Logger) *Catalog {
	return &Catalog{
		cfg:           cfg,
		overridesPath: overridesPath,
		log:           log,
		http:          &http.Client{Timeout: discoveryTimeout},
		discovered:    map[string][]Model{},
		status:        map[string]ProviderStatus{},
	}
}

// Refresh re-reads the override file and re-runs discovery for one provider,
// or all when name is empty. Providers are queried in parallel; a failing
// provider keeps its previous models and records the error.
func (c *Catalog) Refresh(ctx context.Context, name string) error {
	overrides, overErr := loadOverrides(c.overridesPath())
	c.mu.Lock()
	c.overrides, c.overErr = overrides, overErr
	c.mu.Unlock()
	if overErr != nil {
		c.log.Warn("model override file not applied", "err", overErr)
	}

	cfg := c.cfg()
	var wg sync.WaitGroup
	found := false
	for _, p := range cfg.Providers {
		if name != "" && p.Name != name {
			continue
		}
		found = true
		wg.Go(func() { c.refreshOne(ctx, p) })
	}
	wg.Wait()
	if name != "" && !found {
		return fmt.Errorf("provider %q is not configured", name)
	}
	return nil
}

func (c *Catalog) refreshOne(ctx context.Context, p config.Provider) {
	st := ProviderStatus{Name: p.Name, BaseURL: p.BaseURL}
	kind := Kind("")
	if p.Kind != "" && p.Kind != "auto" {
		kind = Kind(p.Kind)
	}
	kind, list, skipped, err := c.discover(ctx, p, kind)
	if skipped != nil {
		c.log.Warn("model discovery skipped entries", "provider", p.Name, "err", skipped)
	}
	st.Kind, st.Refreshed = kind, time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		st.Err = err.Error()
		if prev, ok := c.status[p.Name]; ok {
			st.Kind = prev.Kind
		}
		c.log.Warn("model discovery failed", "provider", p.Name, "err", err)
	} else {
		c.discovered[p.Name] = list
	}
	st.ModelCount = len(c.discovered[p.Name])
	st.CanLoad = st.Kind == KindLlamaCpp && slices.ContainsFunc(c.discovered[p.Name], func(m Model) bool { return m.State != "" })
	c.status[p.Name] = st
}

// discover queries one provider. skipped reports /models entries it could
// not read when it could read others (see parseModels).
func (c *Catalog) discover(ctx context.Context, p config.Provider, kind Kind) (_ Kind, _ []Model, skipped, err error) {
	if kind == KindBedrock {
		list, err := c.discoverBedrock(ctx, p)
		return kind, list, nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, discoveryTimeout)
	defer cancel()
	body, err := c.get(ctx, p, strings.TrimSuffix(p.BaseURL, "/")+"/models")
	if err != nil {
		return kind, nil, nil, err
	}
	return parseModels(p.Name, p.BaseURL, kind, body)
}

// get fetches url from the provider, with its key and headers, and returns
// the body of a 200 response.
func (c *Catalog) get(ctx context.Context, p config.Provider, url string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	if err := setHeaders(req, p); err != nil {
		return nil, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := strings.TrimSpace(string(body))
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		return nil, fmt.Errorf("GET %s: HTTP %d: %s", url, resp.StatusCode, msg)
	}
	return body, nil
}

// setHeaders adds the provider's API key and headers to req.
func setHeaders(req *http.Request, p config.Provider) error {
	h, err := p.Header()
	if err != nil {
		return err
	}
	if key := p.Key(); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for k, v := range h {
		req.Header[k] = v
	}
	return nil
}

func loadOverrides(path string) (map[string]map[string]Override, error) {
	if path == "" {
		return nil, nil
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out map[string]map[string]Override
	dec := yaml.NewDecoder(strings.NewReader(string(data)))
	dec.KnownFields(true)
	if err := dec.Decode(&out); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return out, nil
}

// Providers lists configured providers with their discovery status.
func (c *Catalog) Providers() []ProviderStatus {
	cfg := c.cfg()
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := make([]ProviderStatus, 0, len(cfg.Providers))
	for _, p := range cfg.Providers {
		st, ok := c.status[p.Name]
		if !ok {
			st = ProviderStatus{Name: p.Name, BaseURL: p.BaseURL}
		}
		st.BaseURL = p.BaseURL
		st.ModelCount = len(c.mergedLocked(p.Name))
		out = append(out, st)
	}
	return out
}

// Kind is the provider's kind: as configured, else as discovery detected
// it; empty when unknown.
func (c *Catalog) Kind(provider string) Kind {
	if p, ok := c.cfg().Provider(provider); ok && p.Kind != "" && p.Kind != "auto" {
		return Kind(p.Kind)
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.status[provider].Kind
}

// Models lists models for one provider, or all when provider is empty,
// with overrides applied, sorted by provider then id.
func (c *Catalog) Models(provider string) []Model {
	cfg := c.cfg()
	c.mu.RLock()
	defer c.mu.RUnlock()
	var out []Model
	for _, p := range cfg.Providers {
		if provider == "" || p.Name == provider {
			out = append(out, c.mergedLocked(p.Name)...)
		}
	}
	return out
}

// Lookup returns one model, with overrides applied.
func (c *Catalog) Lookup(provider, id string) (Model, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, m := range c.mergedLocked(provider) {
		if m.ID == id {
			return m, true
		}
	}
	return Model{}, false
}

// mergedLocked applies overrides to a provider's discovered models and adds
// models that only exist in the override file.
func (c *Catalog) mergedLocked(provider string) []Model {
	over := c.overrides[provider]
	disc := c.discovered[provider]
	out := make([]Model, 0, len(disc)+len(over))
	seen := map[string]bool{}
	// Globs apply least specific first, so a more specific one overrides.
	var globs []string
	for id := range over {
		if isGlob(id) {
			globs = append(globs, id)
		}
	}
	slices.SortFunc(globs, func(a, b string) int {
		if d := globLiterals(a) - globLiterals(b); d != 0 {
			return d
		}
		return strings.Compare(a, b)
	})
	for _, m := range disc {
		m.Efforts = slices.Clone(m.Efforts)
		for _, g := range globs {
			if ok, _ := path.Match(g, m.ID); ok {
				applyOverride(&m, over[g])
			}
		}
		if o, ok := over[m.ID]; ok {
			applyOverride(&m, o)
		}
		seen[m.ID] = true
		out = append(out, m)
	}
	ids := make([]string, 0, len(over))
	for id := range over {
		if !seen[id] && !isGlob(id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		m := Model{Provider: provider, ID: id}
		applyOverride(&m, over[id])
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b Model) int { return strings.Compare(a.ID, b.ID) })
	return out
}

func isGlob(id string) bool { return strings.ContainsAny(id, "*?[") }

// globLiterals counts a pattern's non-wildcard characters, its specificity.
func globLiterals(p string) int {
	return len(p) - strings.Count(p, "*") - strings.Count(p, "?")
}

func applyOverride(m *Model, o Override) {
	m.Overridden = true
	if o.DisplayName != "" {
		m.DisplayName = o.DisplayName
	}
	if o.ContextLength != nil {
		m.ContextLength = *o.ContextLength
	}
	if o.Tools != nil {
		m.SupportsTools = *o.Tools
	}
	if o.Vision != nil {
		m.SupportsVision = *o.Vision
	}
	if o.Reasoning != nil {
		m.SupportsReasoning = *o.Reasoning
		if !m.SupportsReasoning {
			m.Efforts = nil
		} else if len(m.Efforts) == 0 {
			m.Efforts = slices.Clone(defaultEfforts)
		}
	}
	if o.Efforts != nil {
		m.Efforts = o.Efforts
	}
}

// ErrCantLoad is returned for load and unload on a provider that isn't a
// llama.cpp router.
var ErrCantLoad = errors.New("this provider can't load or unload models (only a llama.cpp router can)")

// loadSettle bounds how long SetLoaded waits for the router to finish.
var loadSettle = 90 * time.Second

// SetLoaded asks a llama.cpp router to load or unload a model, then
// refreshes the provider until the model has settled (or loadSettle
// passes) and returns it as it is then.
func (c *Catalog) SetLoaded(ctx context.Context, provider, model string, load bool) (Model, error) {
	p, ok := c.cfg().Provider(provider)
	if !ok {
		return Model{}, fmt.Errorf("no provider %q in the config", provider)
	}
	c.mu.RLock()
	canLoad := c.status[provider].CanLoad
	c.mu.RUnlock()
	if !canLoad {
		return Model{}, ErrCantLoad
	}
	action := "unload"
	if load {
		action = "load"
	}
	// The router's own endpoints sit at the server root, beside /v1.
	root := strings.TrimSuffix(strings.TrimSuffix(p.BaseURL, "/"), "/v1")
	body, _ := json.Marshal(map[string]string{"model": model})
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, root+"/models/"+action, bytes.NewReader(body))
	if err != nil {
		return Model{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	if err := setHeaders(req, p); err != nil {
		return Model{}, err
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return Model{}, err
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	var res struct {
		Success bool `json:"success"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(b, &res) != nil || !res.Success {
		msg := strings.TrimSpace(string(b))
		if len(msg) > 300 {
			msg = msg[:300] + "…"
		}
		return Model{}, fmt.Errorf("%s %s: HTTP %d: %s", action, model, resp.StatusCode, msg)
	}

	settled := func(m Model) bool {
		if load {
			return m.State != StateLoading && m.State != StateUnloaded
		}
		return m.State != StateLoaded && m.State != StateSleeping
	}
	deadline := time.Now().Add(loadSettle)
	for {
		c.refreshOne(ctx, p)
		m, ok := c.Lookup(provider, model)
		if !ok {
			return Model{}, fmt.Errorf("%s is no longer listed by %s", model, provider)
		}
		if settled(m) || !time.Now().Before(deadline) {
			return m, nil
		}
		select {
		case <-ctx.Done():
			return m, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}
