// Package manager owns the pieces that change while the server runs: which
// chords are bound, what the screenshot defaults are, and whether the control
// panel is listening.
//
// It exists because the chords are not fixed. A person can edit them in the panel
// or in the config file, and the change has to take effect without restarting the
// MCP session — a restart would drop the tool list the client negotiated and, more
// to the point, would release the stop for as long as it took to come back.
package manager

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"winmcp/internal/config"
	"winmcp/internal/keyspec"
	"winmcp/internal/platform"
	"winmcp/internal/safety"
)

// Binder is the platform side of binding hotkeys. It is an interface so the
// rebinding logic can be tested without a desktop.
type Binder interface {
	// Start binds the chords and begins the message loop.
	Start() error
	// Close releases the chords and stops the loop.
	Close() error
	// Chords reports what is currently bound, canonically.
	Chords() (stop, resume string)
}

// NewBinder builds a platform binder. It is a package-level variable so tests can
// substitute a fake.
var NewBinder func(state *safety.State, stop, resume string) (Binder, error)

// Settings is the snapshot the tool layer reads. It is replaced wholesale on a
// reload so a reader never sees half of one config and half of another.
type Settings struct {
	StopHotkey   string
	ResumeHotkey string
	Downscale    int
	Scale        string
	Backend      string
	MonitorIndex int
	LogFile      string
	UIEnabled    bool
	UIListen     string
	// ReservedStop/ReservedResume are the chords the tool layer must refuse to
	// synthesise. They are the CURRENT bindings, which is why this has to be
	// reloaded with them.
	ReservedStop   keyspec.Chord
	ReservedResume keyspec.Chord
}

// Manager holds the live settings and the bound listener.
type Manager struct {
	state *safety.State
	file  *config.File

	mu     sync.RWMutex
	cfg    *config.Config
	sett   Settings
	binder Binder
	// bindErr records why the last bind attempt failed, if it did.
	bindErr error

	// changed is closed and replaced on every successful reload, so a watcher can
	// react (restart the panel on a new address, reopen the log).
	changed chan struct{}
	// sig is the file's signature as of the last load or save. Watch compares
	// against it rather than capturing its own baseline when it starts, because an
	// edit landing between Load and the watcher's first read would otherwise be
	// missed forever — the file would already have "changed" before anyone was
	// looking.
	sig string
	// logf is the diagnostic sink, set once.
	logf func(format string, args ...any)
}

// New builds a manager around an initial config and binds nothing yet.
func New(state *safety.State, file *config.File, cfg *config.Config) *Manager {
	m := &Manager{
		state:   state,
		file:    file,
		changed: make(chan struct{}),
		logf:    func(string, ...any) {},
	}
	m.apply(cfg)
	return m
}

// SetLogger installs the diagnostic sink.
func (m *Manager) SetLogger(fn func(format string, args ...any)) {
	if fn == nil {
		fn = func(string, ...any) {}
	}
	m.logf = fn
}

// apply stores a config and derives the settings snapshot. The caller holds no
// lock; this takes the write lock itself so it can be used from New.
func (m *Manager) apply(cfg *config.Config) {
	stop, _ := keyspec.Parse(cfg.StopHotkey)
	resume, _ := keyspec.Parse(cfg.ResumeHotkey)
	sett := Settings{
		StopHotkey:     stop.Name,
		ResumeHotkey:   resume.Name,
		Downscale:      cfg.Screenshot.Downscale,
		Scale:          cfg.Screenshot.Scale,
		Backend:        cfg.Screenshot.Backend,
		MonitorIndex:   cfg.Screenshot.MonitorIndex,
		LogFile:        cfg.LogFile,
		UIEnabled:      cfg.UI.Enabled,
		UIListen:       cfg.UI.Listen,
		ReservedStop:   stop,
		ReservedResume: resume,
	}
	m.mu.Lock()
	m.cfg = cfg
	m.sett = sett
	m.mu.Unlock()
	m.noteSignature()
}

// noteSignature records the file's current signature so the watcher has a
// baseline from the moment the config was read, not from when it started.
func (m *Manager) noteSignature() {
	if m.file == nil {
		return
	}
	sig, err := m.file.Signature()
	if err != nil {
		return
	}
	m.mu.Lock()
	m.sig = sig
	m.mu.Unlock()
}

// ConfigPath reports where the config lives, for the startup banner.
func (m *Manager) ConfigPath() string {
	if m.file == nil {
		return "(defaults, no file)"
	}
	return m.file.Path
}

// State returns the stop state, for the panel.
func (m *Manager) State() *safety.State { return m.state }

// Settings returns the current snapshot.
func (m *Manager) Settings() Settings {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.sett
}

// Config returns a copy of the current config.
func (m *Manager) Config() *config.Config {
	m.mu.RLock()
	defer m.mu.RUnlock()
	c := *m.cfg
	return &c
}

// Bindings returns what is actually registered, or the configured chords when no
// binder is running.
func (m *Manager) Bindings() (stop, resume string, err error) {
	m.mu.RLock()
	b := m.binder
	sett := m.sett
	berr := m.bindErr
	m.mu.RUnlock()
	if b == nil {
		if berr != nil {
			return sett.StopHotkey, sett.ResumeHotkey, berr
		}
		return sett.StopHotkey, sett.ResumeHotkey, nil
	}
	s, r := b.Chords()
	return s, r, nil
}

// Start binds the chords for the first time.
//
// A failure here is fatal for the caller: the process must not serve tools that
// move the pointer when the stop could not be registered. The error names the
// chord and what to do about it.
func (m *Manager) Start() error {
	sett := m.Settings()
	b, err := NewBinder(m.state, sett.StopHotkey, sett.ResumeHotkey)
	if err == nil {
		err = b.Start()
	}
	if err != nil {
		m.mu.Lock()
		m.bindErr = err
		m.mu.Unlock()
		if errors.Is(err, platform.ErrNoHotkeys) {
			// Nothing to change in the config: this build has no RegisterHotKey.
			return err
		}
		return fmt.Errorf("%w\nAnother program already owns one of these chords, or the chord is not usable. "+
			"Close that program, or set a different pair in winmcp.json (for example "+
			"\"stop_hotkey\": \"ctrl+alt+f12\", \"resume_hotkey\": \"ctrl+alt+f11\").", err)
	}
	m.mu.Lock()
	m.binder = b
	m.bindErr = nil
	m.mu.Unlock()
	m.logf("hotkeys bound: stop=%s resume=%s", sett.StopHotkey, sett.ResumeHotkey)
	return nil
}

// Close releases the chords.
func (m *Manager) Close() error {
	m.mu.Lock()
	b := m.binder
	m.binder = nil
	m.mu.Unlock()
	if b == nil {
		return nil
	}
	return b.Close()
}

// Reload reads the file and applies it. It is what the panel calls after a save
// and what the watcher calls after an external edit.
//
// The chords are rebound only when they actually changed. Rebinding on every
// reload would release the stop for a few milliseconds each time, which is a gap
// in the one guarantee this project makes.
func (m *Manager) Reload() error {
	if m.file == nil {
		return fmt.Errorf("no config file to reload from")
	}
	cfg, err := m.file.Load()
	if err != nil {
		return err
	}
	return m.Apply(cfg)
}

// Apply installs a config that has already been validated.
func (m *Manager) Apply(cfg *config.Config) error {
	if err := cfg.Validate(); err != nil {
		return err
	}
	old := m.Settings()
	m.apply(cfg)
	next := m.Settings()

	chordsChanged := old.StopHotkey != next.StopHotkey || old.ResumeHotkey != next.ResumeHotkey
	if chordsChanged {
		if err := m.rebind(next.StopHotkey, next.ResumeHotkey); err != nil {
			// The old binding is gone by now, so the honest thing is to say so and
			// leave the stop engaged: an unbindable stop must not look like a
			// working one.
			m.mu.Lock()
			m.bindErr = err
			m.mu.Unlock()
			m.state.Stop(safety.SourceRebindFailed)
			return fmt.Errorf("the new chords could not be bound (%w); the stop has been engaged and no hotkey is bound. "+
				"Fix the chord in winmcp.json, or restart the server.", err)
		}
		m.logf("hotkeys rebound: stop=%s resume=%s", next.StopHotkey, next.ResumeHotkey)
	}

	// Wake the watchers so the panel and the log follow the new settings.
	m.mu.Lock()
	close(m.changed)
	m.changed = make(chan struct{})
	m.mu.Unlock()
	return nil
}

// rebind swaps the bound chords for a new pair.
//
// The order matters. The old listener is closed FIRST because RegisterHotKey is
// per-chord: binding the new pair while the old one still holds the same chord
// would fail on a chord that is really free. The consequence is that there is a
// moment with nothing bound, which is why the caller engages the stop when the
// new pair does not bind.
func (m *Manager) rebind(stop, resume string) error {
	m.mu.Lock()
	old := m.binder
	m.binder = nil
	m.mu.Unlock()
	if old != nil {
		if err := old.Close(); err != nil {
			m.logf("closing the previous hotkey listener: %v", err)
		}
	}
	b, err := NewBinder(m.state, stop, resume)
	if err != nil {
		return err
	}
	if err := b.Start(); err != nil {
		return err
	}
	m.mu.Lock()
	m.binder = b
	m.bindErr = nil
	m.mu.Unlock()
	return nil
}

// Changed returns a channel that is closed on the next successful reload. It is
// how a goroutine waits for a settings change without polling the file.
func (m *Manager) Changed() <-chan struct{} {
	m.mu.RLock()
	defer m.mu.RUnlock()
	return m.changed
}

// Save writes a config to disk and applies it.
func (m *Manager) Save(cfg *config.Config) error {
	if m.file == nil {
		return fmt.Errorf("no config file to save to")
	}
	if err := m.file.Save(cfg); err != nil {
		return err
	}
	if err := m.Apply(cfg); err != nil {
		return err
	}
	// The panel just wrote the file; taking the signature here means the watcher
	// does not fire a redundant reload on its own write.
	m.noteSignature()
	return nil
}

// Watch polls the config file and reloads when it changes underneath the panel.
//
// A poll rather than an OS notification because the file is tiny, the interval is
// a second, and ReadDirectoryChangesW would be one more thing to bind and get
// right for a file a person edits maybe once a month.
func (m *Manager) Watch(interval time.Duration, stop <-chan struct{}) {
	if m.file == nil || interval <= 0 {
		return
	}
	m.mu.RLock()
	sig := m.sig
	m.mu.RUnlock()
	if sig == "" {
		// No baseline was recorded (the file could not be read at load time);
		// take one now so the first real edit is still noticed.
		s, err := m.file.Signature()
		if err != nil {
			m.logf("watching the config: %v", err)
		}
		sig = s
	}
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case <-stop:
			return
		case <-t.C:
		}
		next, err := m.file.Signature()
		if err != nil {
			m.logf("watching the config: %v", err)
			continue
		}
		if next == sig {
			continue
		}
		sig = next
		if err := m.Reload(); err != nil {
			// A bad edit must not take the server down or lose the good settings;
			// it is reported and the running config stays as it was.
			m.logf("config reload refused: %v", err)
			continue
		}
		m.noteSignature()
		m.logf("config reloaded from disk")
	}
}

// ReservedForSynthesis reports whether a chord is one of the emergency chords and
// therefore must not be synthesised by a tool.
//
// This is the hole that a RegisterHotKey design otherwise leaves open: the system
// delivers WM_HOTKEY for injected input too, so a press_key call sending
// "ctrl+alt+home" would clear the stop from inside the tool layer. The check is
// here, against the CURRENT bindings, so changing the chords changes it.
func (m *Manager) ReservedForSynthesis(c keyspec.Chord) (string, bool) {
	sett := m.Settings()
	if c.VK == sett.ReservedStop.VK && c.Mods == sett.ReservedStop.Mods {
		return "stop", true
	}
	if c.VK == sett.ReservedResume.VK && c.Mods == sett.ReservedResume.Mods {
		return "resume", true
	}
	return "", false
}

// String renders the manager's state for a log line.
func (m *Manager) String() string {
	sett := m.Settings()
	return strings.Join([]string{
		"stop=" + sett.StopHotkey,
		"resume=" + sett.ResumeHotkey,
		fmt.Sprintf("scale=%s", sett.Scale),
		"backend=" + sett.Backend,
	}, " ")
}
