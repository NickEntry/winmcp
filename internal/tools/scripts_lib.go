package tools

// The script library, as tools.
//
// Four tools, not one with a mode: saving, listing, reading and deleting are separate
// intentions, and a single tool that did all four would need a mode parameter that a
// caller has to get right before it can do anything.
//
// Nothing here runs a script. Running is script_run, and it does not consult the library:
// a saved script is a starting point to copy steps from, not a stored procedure the tool
// layer will execute on its own. That separation is what keeps "the AI ran something I
// saved" from happening without a person asking for it in that turn.

import (
	"context"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"winmcp/internal/script"
)

// ScriptSaveIn is a script to keep.
type ScriptSaveIn struct {
	Name        string        `json:"name" jsonschema:"what to call it. It is the key, so it must be unique; saving an existing name replaces that script and keeps its run count"`
	Description string        `json:"description,omitempty" jsonschema:"optional note for the person reading the list later"`
	Steps       []script.Step `json:"steps" jsonschema:"the ordered actions. They are validated before saving: a script that could not run is refused rather than stored broken"`
	// Overwrite is required to replace an existing name, so a typo cannot silently
	// destroy a script the person meant to keep.
	Overwrite bool `json:"overwrite,omitempty" jsonschema:"set this to replace an existing script of the same name. Without it, saving over an existing name is refused"`
}

// ScriptSaveOut reports what was written.
type ScriptSaveOut struct {
	Name    string `json:"name"`
	Saved   bool   `json:"saved"`
	Steps   int    `json:"steps"`
	Path    string `json:"path"`
	SavedAt string `json:"saved_at"`
	Note    string `json:"note,omitempty"`
}

// ScriptSave stores a script.
func (s *Server) ScriptSave(ctx context.Context, _ *mcp.CallToolRequest, in ScriptSaveIn) (*mcp.CallToolResult, ScriptSaveOut, error) {
	if s.Scripts == nil {
		return nil, ScriptSaveOut{}, fmt.Errorf("the script library is not available in this build")
	}
	name := strings.TrimSpace(in.Name)

	// Replacing requires saying so. A name collision is far more likely to be a typo than
	// an intention, and the loss is silent: the old steps are simply gone.
	if !in.Overwrite {
		if _, err := s.Scripts.Get(name); err == nil {
			return nil, ScriptSaveOut{}, fmt.Errorf(
				"a script named %q already exists. Pass overwrite=true to replace it, or choose another name", name)
		}
	}

	saved, err := s.Scripts.Save(name, in.Description, in.Steps)
	if err != nil {
		return nil, ScriptSaveOut{}, err
	}
	s.Logf("script_save %q (%d steps) -> %s", saved.Name, len(saved.Steps), s.Scripts.Path())

	out := ScriptSaveOut{
		Name:    saved.Name,
		Saved:   true,
		Steps:   len(saved.Steps),
		Path:    s.Scripts.Path(),
		SavedAt: saved.SavedAt,
		Note:    "nothing else is saved automatically; every script in the library was put there by a script_save call",
	}
	return nil, out, nil
}

// ScriptListIn filters the list.
type ScriptListIn struct {
	// Query filters by a case-insensitive substring of the name or description.
	Query string `json:"query,omitempty" jsonschema:"only scripts whose name or description contains this, case-insensitive"`
}

// ScriptListOut is the library's contents.
type ScriptListOut struct {
	Scripts []ScriptSummary `json:"scripts"`
	Count   int             `json:"count"`
	Path    string          `json:"path"`
	Note    string          `json:"note,omitempty"`
}

// ScriptSummary is one row of the list.
//
// The steps are NOT included: a list of twenty scripts with their steps is a wall of text
// nobody reads. script_get returns them for one script.
type ScriptSummary struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Steps       int    `json:"steps"`
	SavedAt     string `json:"saved_at"`
	UpdatedAt   string `json:"updated_at,omitempty"`
	Runs        int    `json:"runs,omitempty"`
}

// ScriptList shows what is saved.
func (s *Server) ScriptList(_ context.Context, _ *mcp.CallToolRequest, in ScriptListIn) (*mcp.CallToolResult, ScriptListOut, error) {
	if s.Scripts == nil {
		return nil, ScriptListOut{}, fmt.Errorf("the script library is not available in this build")
	}
	all, err := s.Scripts.List()
	if err != nil {
		return nil, ScriptListOut{}, err
	}
	out := ScriptListOut{Path: s.Scripts.Path()}
	needle := strings.ToLower(in.Query)
	for _, sc := range all {
		if needle != "" {
			if !strings.Contains(strings.ToLower(sc.Name), needle) &&
				!strings.Contains(strings.ToLower(sc.Description), needle) {
				continue
			}
		}
		out.Scripts = append(out.Scripts, ScriptSummary{
			Name: sc.Name, Description: sc.Description, Steps: len(sc.Steps),
			SavedAt: sc.SavedAt, UpdatedAt: sc.UpdatedAt, Runs: sc.Runs,
		})
	}
	out.Count = len(out.Scripts)
	switch {
	case len(all) == 0:
		out.Note = "the library is empty; nothing is saved unless you call script_save"
	case out.Count == 0:
		out.Note = fmt.Sprintf("%d scripts are saved but none matched the query; drop it to see them all", len(all))
	}
	return nil, out, nil
}

// ScriptGetIn selects one script.
type ScriptGetIn struct {
	Name string `json:"name" jsonschema:"the script's name, from script_list"`
}

// ScriptGetOut is one script in full.
type ScriptGetOut struct {
	Name        string        `json:"name"`
	Description string        `json:"description,omitempty"`
	Steps       []script.Step `json:"steps"`
	StepCount   int           `json:"step_count"`
	SavedAt     string        `json:"saved_at"`
	UpdatedAt   string        `json:"updated_at,omitempty"`
	Runs        int           `json:"runs,omitempty"`
	Note        string        `json:"note,omitempty"`
}

// ScriptGet returns one saved script with its steps.
func (s *Server) ScriptGet(_ context.Context, _ *mcp.CallToolRequest, in ScriptGetIn) (*mcp.CallToolResult, ScriptGetOut, error) {
	if s.Scripts == nil {
		return nil, ScriptGetOut{}, fmt.Errorf("the script library is not available in this build")
	}
	sc, err := s.Scripts.Get(strings.TrimSpace(in.Name))
	if err != nil {
		return nil, ScriptGetOut{}, err
	}
	out := ScriptGetOut{
		Name: sc.Name, Description: sc.Description, Steps: sc.Steps,
		StepCount: len(sc.Steps), SavedAt: sc.SavedAt, UpdatedAt: sc.UpdatedAt, Runs: sc.Runs,
	}
	out.Note = "these steps are a starting point: pass them to script_run to actually do something. " +
		"Reading a saved script never runs it."
	return nil, out, nil
}

// ScriptDeleteIn selects one script to remove.
type ScriptDeleteIn struct {
	Name string `json:"name" jsonschema:"the script's name, from script_list"`
}

// ScriptDeleteOut reports what was removed.
type ScriptDeleteOut struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
	// Remaining is how many are left, so a caller can tell "one gone" from "library empty".
	Remaining int `json:"remaining"`
}

// ScriptDelete removes one saved script.
func (s *Server) ScriptDelete(_ context.Context, _ *mcp.CallToolRequest, in ScriptDeleteIn) (*mcp.CallToolResult, ScriptDeleteOut, error) {
	if s.Scripts == nil {
		return nil, ScriptDeleteOut{}, fmt.Errorf("the script library is not available in this build")
	}
	name := strings.TrimSpace(in.Name)
	if err := s.Scripts.Delete(name); err != nil {
		return nil, ScriptDeleteOut{}, err
	}
	remaining := 0
	if list, err := s.Scripts.List(); err == nil {
		remaining = len(list)
	}
	s.Logf("script_delete %q, %d left", name, remaining)
	return nil, ScriptDeleteOut{Name: name, Deleted: true, Remaining: remaining}, nil
}

// scriptLibraryPathFor is where the library lives, given the config file's directory.
//
// Beside the config, not inside it: the config holds settings and the library holds user
// data, and putting them in one file would make "reset my settings" and "lose my scripts"
// the same action.
func ScriptLibraryPathFor(configPath string) string {
	if configPath == "" {
		return ""
	}
	i := strings.LastIndexAny(configPath, `/\`)
	if i < 0 {
		return "winmcp-scripts.json"
	}
	dir := configPath[:i]
	// Join with the separator the config path already uses.
	//
	// Hard-coding "/" produced "C:\Users\x\Downloads/winmcp-scripts.json" on Windows:
	// valid, because Windows accepts both, but it is the kind of mixed path that breaks
	// when someone pastes it into a command line or a config value that does not.
	sep := configPath[i : i+1]
	if dir == "" {
		// A rooted path like "/winmcp.json": the separator IS the directory, so joining
		// again would give "//".
		return sep + "winmcp-scripts.json"
	}
	return dir + sep + "winmcp-scripts.json"
}
