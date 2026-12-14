// Package scriptlib stores scripts a person chose to keep.
//
// # Why saving is manual
//
// Every script_run would otherwise be a candidate for saving, and a library that fills
// itself up is a library nobody reads: after a session it holds forty near-identical
// drags, and the one the person actually wanted is in there somewhere. So nothing is
// saved unless someone says so, and the file on disk changes only on an explicit save.
//
// # Why a separate file
//
// The config holds settings — the emergency chords, the screenshot defaults. A script
// library is user data: it grows, it is edited, and it is deleted item by item. Putting
// the two in one file would make "reset my settings" and "lose my scripts" the same
// action, which is a bad trade for one fewer filename.
package scriptlib

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"winmcp/internal/script"
)

// ErrNotFound is reported when a name does not exist. It is distinct from a read error
// so the caller can tell "you typed it wrong" from "the disk is gone".
var ErrNotFound = errors.New("scriptlib: no saved script with that name")

// MaxScripts bounds the library. A list nobody can scan is not a list; this is well past
// what a person keeps and far below what would make the file slow to read.
const MaxScripts = 200

// Saved is one script in the library.
type Saved struct {
	// Name identifies the script. It is the key, so it is unique and required.
	Name string `json:"name"`
	// Description is optional free text for the person reading the list later.
	Description string `json:"description,omitempty"`
	// Steps is the script itself, exactly as it was run.
	Steps []script.Step `json:"steps"`
	// SavedAt is when this version was written, RFC 3339.
	SavedAt string `json:"saved_at"`
	// UpdatedAt differs from SavedAt only when a name was saved again.
	UpdatedAt string `json:"updated_at,omitempty"`
	// Runs is how many times this script has been run from the library. It is a hint
	// for "which of these do I actually use", not a statistic.
	Runs int `json:"runs,omitempty"`
}

// Store is the library, backed by one JSON file.
//
// The whole file is read and written as a unit: a library is small, and a partial write
// would be worse than a failed one. Writes go through a temporary file and a rename so a
// crash mid-save cannot leave a truncated library behind.
type Store struct {
	mu   sync.Mutex
	path string
	// scripts is keyed by name for lookup; order is by SavedAt for the list.
	scripts map[string]*Saved
	loaded  bool
}

// Open returns a store backed by path. The file does not have to exist yet.
func Open(path string) *Store {
	return &Store{path: path, scripts: map[string]*Saved{}}
}

// Path is where the library lives.
func (s *Store) Path() string { return s.path }

// load reads the file if it has not been read yet.
//
// "Loaded" is only set once the read actually succeeded. Setting it first meant a
// transient read failure — on Windows, an antivirus or indexer holding the file for
// a moment is enough — left the store believing it had read an empty library; the
// next save then wrote that empty map back and the person's scripts were gone. A
// failure is retried on the next call instead.
func (s *Store) load() error {
	if s.loaded {
		return nil
	}
	if s.path == "" {
		s.loaded = true
		return nil
	}
	data, err := os.ReadFile(s.path)
	if err != nil {
		if os.IsNotExist(err) {
			// A missing library is an empty one, not an error: the first save creates it.
			s.loaded = true
			return nil
		}
		return fmt.Errorf("reading the script library: %w", err)
	}
	if len(data) == 0 {
		s.loaded = true
		return nil
	}
	var file struct {
		Scripts []Saved `json:"scripts"`
	}
	if err := json.Unmarshal(data, &file); err != nil {
		// A corrupt library is reported rather than replaced: silently starting from
		// empty would look like every script had been deleted.
		return fmt.Errorf("the script library at %s is not valid JSON (%w); fix or move it aside", s.path, err)
	}
	for i := range file.Scripts {
		sc := file.Scripts[i]
		s.scripts[sc.Name] = &sc
	}
	s.loaded = true
	return nil
}

// List returns every saved script, most recently updated first.
func (s *Store) List() ([]Saved, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return nil, err
	}
	out := make([]Saved, 0, len(s.scripts))
	for _, sc := range s.scripts {
		out = append(out, *sc)
	}
	sort.Slice(out, func(i, j int) bool {
		// Newest first. Ties fall back to the name so the order is stable, because a
		// list that reshuffles between identical calls is impossible to scan.
		a, b := out[i].UpdatedAt, out[j].UpdatedAt
		if a == "" {
			a = out[i].SavedAt
		}
		if b == "" {
			b = out[j].SavedAt
		}
		if a != b {
			return a > b
		}
		return out[i].Name < out[j].Name
	})
	return out, nil
}

// Get returns one script by name.
func (s *Store) Get(name string) (Saved, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Saved{}, err
	}
	sc, ok := s.scripts[name]
	if !ok {
		return Saved{}, fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	return *sc, nil
}

// Save writes a script, replacing one of the same name.
//
// The steps are validated first: a saved script that cannot run is worse than no saved
// script, because the failure appears later, at a moment the person has forgotten why.
func (s *Store) Save(name, description string, steps []script.Step) (Saved, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return Saved{}, fmt.Errorf("a name is required: it is how the script is found again")
	}
	if len(name) > 64 {
		return Saved{}, fmt.Errorf("name is %d characters; keep it under 64 so the list stays readable", len(name))
	}
	if err := script.Validate(steps); err != nil {
		return Saved{}, fmt.Errorf("this script would not run, so it is not saved: %w", err)
	}

	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return Saved{}, err
	}

	now := time.Now().Format(time.RFC3339)
	sc := &Saved{Name: name, Description: description, Steps: steps, SavedAt: now}
	prev, existed := s.scripts[name]
	if existed {
		// Overwriting keeps the original save time and the run count: those describe the
		// script, not this particular edit of it.
		sc.SavedAt = prev.SavedAt
		sc.Runs = prev.Runs
		sc.UpdatedAt = now
	}
	if !existed && len(s.scripts) >= MaxScripts {
		return Saved{}, fmt.Errorf("the library already holds %d scripts; delete one before saving another", MaxScripts)
	}
	s.scripts[name] = sc
	if err := s.flush(); err != nil {
		// The in-memory copy is rolled back so a failed write does not leave the store
		// claiming a script that is not on disk. An overwrite restores the version that
		// was there before: dropping it would make the next flush delete the original.
		if existed {
			s.scripts[name] = prev
		} else {
			delete(s.scripts, name)
		}
		return Saved{}, err
	}
	return *sc, nil
}

// Delete removes a script by name.
func (s *Store) Delete(name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return err
	}
	prev, ok := s.scripts[name]
	if !ok {
		return fmt.Errorf("%w: %q", ErrNotFound, name)
	}
	delete(s.scripts, name)
	if err := s.flush(); err != nil {
		s.scripts[name] = prev
		return err
	}
	return nil
}

// NoteRun records that a saved script was run, for the "which do I actually use" hint.
//
// A failure here is not worth reporting to the caller: the script ran, and losing a
// counter is not a reason to claim otherwise.
func (s *Store) NoteRun(name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.load(); err != nil {
		return
	}
	sc, ok := s.scripts[name]
	if !ok {
		return
	}
	sc.Runs++
	_ = s.flush()
}

// flush writes the library to disk through a temporary file.
//
// Write, sync, rename: a rename is atomic on the same filesystem, so a crash leaves
// either the old file or the new one and never a half-written list.
func (s *Store) flush() error {
	if s.path == "" {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(s.path), 0o755); err != nil {
		return fmt.Errorf("creating the directory for the script library: %w", err)
	}
	list := make([]Saved, 0, len(s.scripts))
	for _, sc := range s.scripts {
		list = append(list, *sc)
	}
	sort.Slice(list, func(i, j int) bool { return list[i].Name < list[j].Name })

	data, err := json.MarshalIndent(struct {
		Scripts []Saved `json:"scripts"`
	}{Scripts: list}, "", "  ")
	if err != nil {
		return fmt.Errorf("encoding the script library: %w", err)
	}
	data = append(data, '\n')

	tmp := s.path + ".tmp"
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return fmt.Errorf("writing the script library: %w", err)
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("writing the script library: %w", err)
	}
	// Synced before the rename: a rename that lands before the data does would leave the
	// new name pointing at a file whose contents never made it to disk.
	if err := f.Sync(); err != nil {
		f.Close()
		os.Remove(tmp)
		return fmt.Errorf("flushing the script library: %w", err)
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("closing the script library: %w", err)
	}
	if err := os.Rename(tmp, s.path); err != nil {
		os.Remove(tmp)
		return fmt.Errorf("replacing the script library: %w", err)
	}
	return nil
}
