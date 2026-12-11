// Package keyspec parses human key chords such as "ctrl+shift+esc" into a
// virtual-key code plus modifier bits, and renders them back.
//
// It is pure: no Win32, no build tags, so the parser is testable on any
// platform and the same parse feeds both RegisterHotKey (modifiers + one key)
// and SendInput (modifiers held down, key tapped).
package keyspec

import (
	"fmt"
	"strings"
)

// Modifier bits. The values are winuser.h's MOD_* so they can be handed to
// RegisterHotKey unchanged.
const (
	ModAlt   uint32 = 0x0001
	ModCtrl  uint32 = 0x0002
	ModShift uint32 = 0x0004
	ModWin   uint32 = 0x0008
)

// Chord is a parsed key combination: zero or more modifiers plus exactly one
// non-modifier key.
type Chord struct {
	Mods uint32
	VK   uint32
	// Name is the canonical spelling, e.g. "Ctrl+Alt+Pause".
	Name string
	// Extended reports that the key must be sent with KEYEVENTF_EXTENDEDKEY.
	// Arrow keys, Insert/Delete/Home/End/PgUp/PgDn, NumLock, PrintScreen and
	// the right-hand modifiers live in the "grey" block of the keyboard and
	// are distinguished from their numpad twins by that flag alone.
	Extended bool
}

// keyInfo is one row of the key table.
type keyInfo struct {
	vk       uint32
	extended bool
	// canonical name used when rendering a Chord
	canon string
}

// keys maps a lower-case spelling to its virtual-key code.
var keys = map[string]keyInfo{}

func init() {
	add := func(name string, vk uint32, canon string, ext bool) {
		keys[name] = keyInfo{vk: vk, extended: ext, canon: canon}
	}

	for c := 'a'; c <= 'z'; c++ {
		up := strings.ToUpper(string(c))
		add(string(c), uint32(0x41+c-'a'), up, false)
	}
	for c := '0'; c <= '9'; c++ {
		add(string(c), uint32(0x30+c-'0'), string(c), false)
	}
	for i := 1; i <= 24; i++ {
		name := fmt.Sprintf("f%d", i)
		add(name, uint32(0x6F+i), strings.ToUpper(name), false)
	}

	named := []struct {
		names []string
		vk    uint32
		canon string
		ext   bool
	}{
		{[]string{"esc", "escape"}, 0x1B, "Esc", false},
		{[]string{"tab"}, 0x09, "Tab", false},
		{[]string{"enter", "return"}, 0x0D, "Enter", false},
		{[]string{"space", "spacebar"}, 0x20, "Space", false},
		{[]string{"backspace", "back"}, 0x08, "Backspace", false},
		{[]string{"delete", "del"}, 0x2E, "Delete", true},
		{[]string{"insert", "ins"}, 0x2D, "Insert", true},
		{[]string{"home"}, 0x24, "Home", true},
		{[]string{"end"}, 0x23, "End", true},
		{[]string{"pageup", "pgup", "prior"}, 0x21, "PageUp", true},
		{[]string{"pagedown", "pgdn", "next"}, 0x22, "PageDown", true},
		{[]string{"up", "arrowup"}, 0x26, "Up", true},
		{[]string{"down", "arrowdown"}, 0x28, "Down", true},
		{[]string{"left", "arrowleft"}, 0x25, "Left", true},
		{[]string{"right", "arrowright"}, 0x27, "Right", true},
		{[]string{"pause", "break"}, 0x13, "Pause", false},
		{[]string{"printscreen", "prtsc", "prtscr"}, 0x2C, "PrintScreen", true},
		{[]string{"capslock"}, 0x14, "CapsLock", false},
		{[]string{"numlock"}, 0x90, "NumLock", true},
		{[]string{"scrolllock"}, 0x91, "ScrollLock", false},
		{[]string{"apps", "menu", "contextmenu"}, 0x5D, "Apps", true},

		{[]string{"numpad0"}, 0x60, "Numpad0", false},
		{[]string{"numpad1"}, 0x61, "Numpad1", false},
		{[]string{"numpad2"}, 0x62, "Numpad2", false},
		{[]string{"numpad3"}, 0x63, "Numpad3", false},
		{[]string{"numpad4"}, 0x64, "Numpad4", false},
		{[]string{"numpad5"}, 0x65, "Numpad5", false},
		{[]string{"numpad6"}, 0x66, "Numpad6", false},
		{[]string{"numpad7"}, 0x67, "Numpad7", false},
		{[]string{"numpad8"}, 0x68, "Numpad8", false},
		{[]string{"numpad9"}, 0x69, "Numpad9", false},
		{[]string{"numpadmul"}, 0x6A, "NumpadMul", false},
		{[]string{"numpadadd"}, 0x6B, "NumpadAdd", false},
		{[]string{"numpadsub"}, 0x6D, "NumpadSub", false},
		{[]string{"numpaddec"}, 0x6E, "NumpadDec", false},
		{[]string{"numpaddiv"}, 0x6F, "NumpadDiv", true},

		{[]string{"-", "minus"}, 0xBD, "-", false},
		{[]string{"=", "plus", "equal"}, 0xBB, "=", false},
		{[]string{"[", "lbracket"}, 0xDB, "[", false},
		{[]string{"]", "rbracket"}, 0xDD, "]", false},
		{[]string{"\\", "backslash"}, 0xDC, "\\", false},
		{[]string{";", "semicolon"}, 0xBA, ";", false},
		{[]string{"'", "quote", "apostrophe"}, 0xDE, "'", false},
		{[]string{",", "comma"}, 0xBC, ",", false},
		{[]string{".", "period", "dot"}, 0xBE, ".", false},
		{[]string{"/", "slash"}, 0xBF, "/", true},
		{[]string{"`", "grave", "backtick"}, 0xC0, "`", false},

		{[]string{"volup", "volumeup"}, 0xAF, "VolumeUp", true},
		{[]string{"voldown", "volumedown"}, 0xAE, "VolumeDown", true},
		{[]string{"volmute", "mute"}, 0xAD, "VolumeMute", true},
		{[]string{"nexttrack", "medianext"}, 0xB0, "MediaNext", true},
		{[]string{"prevtrack", "mediaprev"}, 0xB1, "MediaPrev", true},
		{[]string{"playpause", "mediaplay"}, 0xB3, "MediaPlayPause", true},
		{[]string{"mediastop"}, 0xB2, "MediaStop", true},
	}
	for _, n := range named {
		for _, alias := range n.names {
			add(alias, n.vk, n.canon, n.ext)
		}
	}

	// Every canonical spelling must parse back, so the name a tool reports is
	// one the caller can type again. Aliases never overwrite an explicit
	// spelling; only names nobody claimed yet are added.
	for _, k := range keys {
		name := strings.ToLower(k.canon)
		if _, exists := keys[name]; !exists {
			keys[name] = k
		}
	}
}

// modifiers maps a spelling to its modifier bit and its own virtual key.
var modifiers = map[string]struct {
	bit uint32
	vk  uint32
}{
	"ctrl":    {ModCtrl, 0x11},
	"control": {ModCtrl, 0x11},
	"shift":   {ModShift, 0x10},
	"alt":     {ModAlt, 0x12},
	"win":     {ModWin, 0x5B},
	"meta":    {ModWin, 0x5B},
	"super":   {ModWin, 0x5B},
	"lwin":    {ModWin, 0x5B},
	"rwin":    {ModWin, 0x5C},
	"lctrl":   {ModCtrl, 0xA2},
	"rctrl":   {ModCtrl, 0xA3},
	"lshift":  {ModShift, 0xA0},
	"rshift":  {ModShift, 0xA1},
	"lalt":    {ModAlt, 0xA4},
	"ralt":    {ModAlt, 0xA5},
}

// modOrder fixes the rendering order so a Chord always prints the same way.
var modOrder = []struct {
	bit  uint32
	name string
}{
	{ModCtrl, "Ctrl"},
	{ModAlt, "Alt"},
	{ModShift, "Shift"},
	{ModWin, "Win"},
}

// Parse turns "ctrl+shift+esc" into a Chord. Spellings are case-insensitive and
// surrounding spaces are ignored. A bare modifier ("ctrl") parses as a press of
// that modifier alone, which is what a user typing a single key means.
func Parse(s string) (Chord, error) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return Chord{}, fmt.Errorf("empty key chord")
	}
	parts := strings.Split(raw, "+")
	// "ctrl++" splits into ["ctrl", "", ""] — a literal "+" key has to be
	// spelled "plus", and saying so is better than guessing.
	if len(parts) > 1 && strings.TrimSpace(parts[len(parts)-1]) == "" {
		return Chord{}, fmt.Errorf("key chord %q ends with '+'; spell a literal plus as \"plus\"", s)
	}

	var mods uint32
	var key *keyInfo
	var keyName string
	var lastModVK uint32
	var lastModName string

	for _, p := range parts {
		name := strings.ToLower(strings.TrimSpace(p))
		if name == "" {
			return Chord{}, fmt.Errorf("key chord %q has an empty part", s)
		}
		if m, ok := modifiers[name]; ok {
			mods |= m.bit
			lastModVK = m.vk
			lastModName = name
			continue
		}
		if k, ok := keys[name]; ok {
			if key != nil {
				return Chord{}, fmt.Errorf("key chord %q names two keys (%s and %s); use type_text for sequences", s, keyName, name)
			}
			kk := k
			key = &kk
			keyName = name
			continue
		}
		return Chord{}, fmt.Errorf("unknown key %q in chord %q", p, s)
	}

	c := Chord{Mods: mods}
	if key != nil {
		c.VK = key.vk
		c.Extended = key.extended
		c.Name = key.canon
	} else {
		// Only modifiers: treat the last one as the key, with no modifier bits,
		// so press_key("ctrl") taps Ctrl.
		c.VK = lastModVK
		c.Extended = lastModName == "rctrl" || lastModName == "ralt"
		c.Mods = 0
		switch lastModVK {
		case 0x11:
			c.Name = "Ctrl"
		case 0x10:
			c.Name = "Shift"
		case 0x12:
			c.Name = "Alt"
		default:
			c.Name = strings.ToUpper(lastModName[:1]) + lastModName[1:]
		}
	}
	return c, c.finish()
}

// finish renders Name as "Mod+Mod+Key".
func (c *Chord) finish() error {
	if c.VK == 0 {
		return fmt.Errorf("key chord has no key")
	}
	var b strings.Builder
	for _, m := range modOrder {
		if c.Mods&m.bit != 0 {
			b.WriteString(m.name)
			b.WriteString("+")
		}
	}
	b.WriteString(c.Name)
	c.Name = b.String()
	return nil
}

// String returns the canonical spelling.
func (c Chord) String() string { return c.Name }

// IsModifierVK reports whether vk is one of the generic modifier keys, which a
// hotkey may not use as its main key.
func IsModifierVK(vk uint32) bool {
	switch vk {
	case 0x10, 0x11, 0x12, 0x5B, 0x5C, 0xA0, 0xA1, 0xA2, 0xA3, 0xA4, 0xA5:
		return true
	}
	return false
}

// ModNames renders a modifier bitmask, e.g. "Ctrl+Alt".
func ModNames(mods uint32) string {
	var names []string
	for _, m := range modOrder {
		if mods&m.bit != 0 {
			names = append(names, m.name)
		}
	}
	return strings.Join(names, "+")
}
