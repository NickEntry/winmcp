package manager

import "testing"

// After a Save through the manager, the reported bindings must be the new ones.
//
// The panel renders bound_stop from Bindings() and the input fields from Config(),
// so a manager that wrote the config but left the old chords bound would show a
// page claiming chords that are not actually registered.
func TestSaveUpdatesBindings(t *testing.T) {
	withFakeBinder(t, "")
	m, _, _ := newManager(t)
	if err := m.Start(); err != nil {
		t.Fatal(err)
	}
	cfg := m.Config()
	cfg.StopHotkey = "ctrl+alt+f12"
	cfg.ResumeHotkey = "ctrl+alt+f11"
	if err := m.Save(cfg); err != nil {
		t.Fatal(err)
	}
	stop, resume, err := m.Bindings()
	if err != nil {
		t.Fatal(err)
	}
	if stop != "Ctrl+Alt+F12" || resume != "Ctrl+Alt+F11" {
		t.Fatalf("bindings after Save = %q / %q", stop, resume)
	}
	// And the config the panel reads back must agree with them.
	if got := m.Config().StopHotkey; got != "ctrl+alt+f12" {
		t.Errorf("config stop = %q", got)
	}
}
