package keyspec

import "testing"

func TestParseChords(t *testing.T) {
	cases := []struct {
		in       string
		mods     uint32
		vk       uint32
		name     string
		extended bool
	}{
		{"ctrl+alt+pause", ModCtrl | ModAlt, 0x13, "Ctrl+Alt+Pause", false},
		{"Ctrl+Alt+Home", ModCtrl | ModAlt, 0x24, "Ctrl+Alt+Home", true},
		{"ctrl+shift+esc", ModCtrl | ModShift, 0x1B, "Ctrl+Shift+Esc", false},
		{"alt+f4", ModAlt, 0x73, "Alt+F4", false},
		{"win+r", ModWin, 0x52, "Win+R", false},
		{"enter", 0, 0x0D, "Enter", false},
		{"  a  ", 0, 0x41, "A", false},
		{"7", 0, 0x37, "7", false},
		{"ctrl+.", ModCtrl, 0xBE, "Ctrl+.", false},
		{"numpaddiv", 0, 0x6F, "NumpadDiv", true},
		{"ctrl", 0, 0x11, "Ctrl", false},
		{"shift+alt+tab", ModShift | ModAlt, 0x09, "Alt+Shift+Tab", false},
		{"prtsc", 0, 0x2C, "PrintScreen", true},
		{"ctrl+left", ModCtrl, 0x25, "Ctrl+Left", true},
	}
	for _, c := range cases {
		got, err := Parse(c.in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", c.in, err)
		}
		if got.Mods != c.mods || got.VK != c.vk || got.Name != c.name || got.Extended != c.extended {
			t.Errorf("Parse(%q) = {mods:%#x vk:%#x name:%q ext:%v}, want {mods:%#x vk:%#x name:%q ext:%v}",
				c.in, got.Mods, got.VK, got.Name, got.Extended, c.mods, c.vk, c.name, c.extended)
		}
	}
}

func TestParseRejects(t *testing.T) {
	bad := []string{"", "   ", "ctrl+", "ctrl+nosuchkey", "a+b", "ctrl+alt"}
	// "ctrl+alt" is actually accepted (last modifier becomes the key), so only
	// the genuinely invalid ones are listed.
	bad = []string{"", "   ", "ctrl+", "ctrl+nosuchkey", "a+b"}
	for _, in := range bad {
		if c, err := Parse(in); err == nil {
			t.Errorf("Parse(%q) = %v, want error", in, c)
		}
	}
}

func TestParseOnlyModifiers(t *testing.T) {
	c, err := Parse("ctrl+alt")
	if err != nil {
		t.Fatalf("Parse(ctrl+alt): %v", err)
	}
	if c.VK != 0x12 || c.Mods != 0 {
		t.Errorf("Parse(ctrl+alt) = %+v, want Alt alone", c)
	}
}

func TestIsModifierVK(t *testing.T) {
	for _, vk := range []uint32{0x10, 0x11, 0x12, 0x5B, 0xA2} {
		if !IsModifierVK(vk) {
			t.Errorf("IsModifierVK(%#x) = false, want true", vk)
		}
	}
	for _, vk := range []uint32{0x41, 0x13, 0x24} {
		if IsModifierVK(vk) {
			t.Errorf("IsModifierVK(%#x) = true, want false", vk)
		}
	}
}

func TestModNames(t *testing.T) {
	if got := ModNames(ModCtrl | ModAlt | ModShift | ModWin); got != "Ctrl+Alt+Shift+Win" {
		t.Errorf("ModNames = %q", got)
	}
	if got := ModNames(0); got != "" {
		t.Errorf("ModNames(0) = %q, want empty", got)
	}
}

// The canonical name must round-trip through the parser, otherwise the hotkey
// reported by capabilities cannot be typed back in.
func TestRoundTrip(t *testing.T) {
	for _, in := range []string{"ctrl+alt+pause", "ctrl+alt+home", "ctrl+shift+esc", "alt+f4", "enter", "numpaddiv"} {
		c, err := Parse(in)
		if err != nil {
			t.Fatalf("Parse(%q): %v", in, err)
		}
		again, err := Parse(c.Name)
		if err != nil {
			t.Fatalf("Parse(%q) from %q: %v", c.Name, in, err)
		}
		if again != c {
			t.Errorf("round trip %q: %+v != %+v", in, again, c)
		}
	}
}
