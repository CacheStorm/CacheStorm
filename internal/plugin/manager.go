package plugin

import (
	"slices"
	"sync"
	"sync/atomic"

	"github.com/cachestorm/cachestorm/internal/command"
)

type Manager struct {
	mu            sync.RWMutex
	plugins       []Plugin
	beforeHooks   []BeforeCommandHook
	afterHooks    []AfterCommandHook
	countHooks    []CountCommandsHook
	evictHooks    []OnEvictHook
	expireHooks   []OnExpireHook
	tagHooks      []OnTagInvalidateHook
	startupHooks  []OnStartupHook
	shutdownHooks []OnShutdownHook
	// before, after and count publish their hooks to the command path, which runs them for every command without taking mu or copying.
	before atomic.Pointer[[]BeforeCommandHook]
	after  atomic.Pointer[[]AfterCommandHook]
	count  atomic.Pointer[[]CountCommandsHook]
}

func NewManager() *Manager {
	return &Manager{
		plugins:       make([]Plugin, 0),
		beforeHooks:   make([]BeforeCommandHook, 0),
		afterHooks:    make([]AfterCommandHook, 0),
		evictHooks:    make([]OnEvictHook, 0),
		expireHooks:   make([]OnExpireHook, 0),
		tagHooks:      make([]OnTagInvalidateHook, 0),
		startupHooks:  make([]OnStartupHook, 0),
		shutdownHooks: make([]OnShutdownHook, 0),
	}
}

func (m *Manager) Register(p Plugin) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.plugins = append(m.plugins, p)

	if hook, ok := p.(BeforeCommandHook); ok {
		m.beforeHooks = append(m.beforeHooks, hook)
		hooks := slices.Clip(m.beforeHooks)
		m.before.Store(&hooks)
	}
	if hook, ok := p.(AfterCommandHook); ok {
		m.afterHooks = append(m.afterHooks, hook)
		hooks := slices.Clip(m.afterHooks)
		m.after.Store(&hooks)
	}
	if hook, ok := p.(CountCommandsHook); ok {
		m.countHooks = append(m.countHooks, hook)
		hooks := slices.Clip(m.countHooks)
		m.count.Store(&hooks)
	}
	if hook, ok := p.(OnEvictHook); ok {
		m.evictHooks = append(m.evictHooks, hook)
	}
	if hook, ok := p.(OnExpireHook); ok {
		m.expireHooks = append(m.expireHooks, hook)
	}
	if hook, ok := p.(OnTagInvalidateHook); ok {
		m.tagHooks = append(m.tagHooks, hook)
	}
	if hook, ok := p.(OnStartupHook); ok {
		m.startupHooks = append(m.startupHooks, hook)
	}
	if hook, ok := p.(OnShutdownHook); ok {
		m.shutdownHooks = append(m.shutdownHooks, hook)
	}

	return nil
}

func (m *Manager) InitAll(configs map[string]interface{}) error {
	m.mu.RLock()
	plugins := slices.Clone(m.plugins)
	m.mu.RUnlock()

	for _, p := range plugins {
		cfg := configs[p.Name()]
		if err := p.Init(cfg); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) CloseAll() error {
	m.mu.RLock()
	plugins := slices.Clone(m.plugins)
	m.mu.RUnlock()

	var firstErr error
	for i := len(plugins) - 1; i >= 0; i-- {
		if err := plugins[i].Close(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m *Manager) RunBeforeHooks(ctx *command.Context) error {
	hooks := m.before.Load()
	if hooks == nil {
		return nil
	}
	for _, hook := range *hooks {
		if err := hook.BeforeCommand(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) RunAfterHooks(ctx *command.Context) {
	hooks := m.after.Load()
	if hooks == nil {
		return
	}
	for _, hook := range *hooks {
		hook.AfterCommand(ctx)
	}
}

// RunCountHooks tells the plugins that count commands of n runs of name.
func (m *Manager) RunCountHooks(name string, n int64) {
	hooks := m.count.Load()
	if hooks == nil {
		return
	}
	for _, hook := range *hooks {
		hook.CountCommands(name, n)
	}
}

func (m *Manager) RunEvictHooks(key string, value interface{}) {
	m.mu.RLock()
	hooks := slices.Clone(m.evictHooks)
	m.mu.RUnlock()

	for _, hook := range hooks {
		hook.OnEvict(key, value)
	}
}

func (m *Manager) RunExpireHooks(key string, value interface{}) {
	m.mu.RLock()
	hooks := slices.Clone(m.expireHooks)
	m.mu.RUnlock()

	for _, hook := range hooks {
		hook.OnExpire(key, value)
	}
}

func (m *Manager) RunTagInvalidateHooks(tag string, keys []string) {
	m.mu.RLock()
	hooks := slices.Clone(m.tagHooks)
	m.mu.RUnlock()

	for _, hook := range hooks {
		hook.OnTagInvalidate(tag, slices.Clone(keys))
	}
}

func (m *Manager) RunStartupHooks() error {
	m.mu.RLock()
	hooks := slices.Clone(m.startupHooks)
	m.mu.RUnlock()

	for _, hook := range hooks {
		if err := hook.OnStartup(); err != nil {
			return err
		}
	}
	return nil
}

func (m *Manager) RunShutdownHooks() error {
	m.mu.RLock()
	hooks := slices.Clone(m.shutdownHooks)
	m.mu.RUnlock()

	var firstErr error
	for _, hook := range hooks {
		if err := hook.OnShutdown(); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m *Manager) Plugins() []Plugin {
	m.mu.RLock()
	defer m.mu.RUnlock()
	result := make([]Plugin, len(m.plugins))
	copy(result, m.plugins)
	return result
}
