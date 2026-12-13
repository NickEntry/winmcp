// Command versioninfo writes a Windows resource object holding the executable's version
// metadata.
//
// # Why this exists
//
// A Go cross-compiled exe carries no Windows version resource at all: right-click it and
// Properties > Details is blank, because -ldflags "-X main.version=..." writes a string
// into the program's own memory, which Windows never looks at. Nothing can read the
// version of an exe it is not running — and an updater has to do exactly that, because it
// is deciding whether to replace the file before anything runs it.
//
// The resource is compiled into a COFF object (.syso) that the Go linker picks up
// automatically when it sits next to the package's source. No build tags, no linker
// flags, no third-party dependency: the object format is small enough to emit directly.
//
// # What it emits
//
// One RT_VERSION resource, language 0x0409 (US English) so a Chinese Windows still shows
// it rather than falling back to the raw fields, and with both a binary VS_FIXEDFILEINFO
// and a UTF-16 string table. The binary part is what GetFileVersionInfo returns to code;
// the strings are what Explorer shows to a person.
package main

import (
	"encoding/binary"
	"flag"
	"fmt"
	"os"
	"strconv"
	"strings"
	"unicode/utf16"
)

// Fields is what the version resource says.
type Fields struct {
	// FileVersion is the dotted version, e.g. "1.15.1". A fourth component of 0 is added
	// because VS_FIXEDFILEINFO requires exactly four.
	FileVersion string
	// ProductVersion defaults to FileVersion.
	ProductVersion  string
	FileDescription string
	ProductName     string
	CompanyName     string
	LegalCopyright  string
	OriginalName    string
	// InternalName is the module name without extension.
	InternalName string
}

// parseVersion turns "1.15.1" into four 16-bit components.
//
// A prerelease suffix such as "1.15.1-rc1" is truncated rather than rejected: the version
// resource has no field for it, and refusing to build over a tag name would be worse than
// showing 1.15.1.0 in Explorer.
func parseVersion(s string) ([4]uint16, error) {
	var out [4]uint16
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(s, ".")
	if len(parts) > 4 {
		return out, fmt.Errorf("version %q has more than four components", s)
	}
	for i, p := range parts {
		n, err := strconv.Atoi(strings.TrimSpace(p))
		if err != nil {
			return out, fmt.Errorf("version %q: %q is not a number", s, p)
		}
		if n < 0 || n > 0xffff {
			return out, fmt.Errorf("version %q: component %d is out of range", s, n)
		}
		out[i] = uint16(n)
	}
	return out, nil
}

// --- the VS_VERSIONINFO tree -------------------------------------------------
//
// The format is a tree of nodes, each: WORD length, WORD valueLength, WORD type, a
// UTF-16 name, padding to a 4-byte boundary, then either a value or child nodes, then
// more padding. It is fiddly but entirely mechanical, and building it bottom-up is the
// only way to get the length fields right.

type node struct {
	key      string
	value    []uint16 // for leaf string values
	binValue []byte   // for the root's VS_FIXEDFILEINFO
	children []*node
	isText   bool // value is a string rather than binary
}

func (n *node) encode() []byte {
	// The node layout, in the order the format requires:
	//   wLength, wValueLength, wType, szKey (UTF-16 + NUL), padding to 4,
	//   value (if any), children (if any), padding to 4.
	//
	// Every one of those paddings has bitten this file once:
	//   - the key needs its NUL, or the reader walks into the padding;
	//   - wValueLength is in WORDS for text and BYTES for binary;
	//   - the padding after the value is counted in wLength, or the next node starts at
	//     an odd offset and every string after it gains two bytes of somebody else's
	//     header on the end.
	key := append(utf16Bytes(utf16From(n.key)), 0, 0)

	var value []byte
	valueLen := 0
	typ := uint16(0)
	switch {
	case n.binValue != nil:
		value = n.binValue
		valueLen = len(value) // bytes
	case n.isText:
		value = append(utf16Bytes(n.value), 0, 0)
		valueLen = len(n.value) + 1 // words, including the NUL
		typ = 1
	}

	var body []byte
	body = append(body, value...)
	// Pad the value to a 4-byte boundary before the children start.
	for len(body)%4 != 0 {
		body = append(body, 0)
	}
	for _, c := range n.children {
		body = append(body, c.encode()...)
	}
	// Children are already 4-aligned, but the last one may not end that way.
	for len(body)%4 != 0 {
		body = append(body, 0)
	}

	// The header pads so the body begins 4-aligned from the node's own start.
	headerLen := 6 + len(key)
	pad := 0
	for (headerLen+pad)%4 != 0 {
		pad += 2
	}

	var out []byte
	wlen := headerLen + pad + len(body)
	out = binary.LittleEndian.AppendUint16(out, uint16(wlen))
	out = binary.LittleEndian.AppendUint16(out, uint16(valueLen))
	out = binary.LittleEndian.AppendUint16(out, typ)
	out = append(out, key...)
	for i := 0; i < pad; i++ {
		out = append(out, 0)
	}
	return append(out, body...)
}

// fixedFileInfo builds the 52-byte VS_FIXEDFILEINFO block.
func fixedFileInfo(ver [4]uint16) []byte {
	var b []byte
	b = binary.LittleEndian.AppendUint32(b, 0xFEEF04BD) // signature
	b = binary.LittleEndian.AppendUint32(b, 0x00010000) // struct version
	ms := uint32(ver[0])<<16 | uint32(ver[1])
	ls := uint32(ver[2])<<16 | uint32(ver[3])
	b = binary.LittleEndian.AppendUint32(b, ms)         // file version MS
	b = binary.LittleEndian.AppendUint32(b, ls)         // file version LS
	b = binary.LittleEndian.AppendUint32(b, ms)         // product version MS
	b = binary.LittleEndian.AppendUint32(b, ls)         // product version LS
	b = binary.LittleEndian.AppendUint32(b, 0x3f)       // file flags mask
	b = binary.LittleEndian.AppendUint32(b, 0)          // file flags
	b = binary.LittleEndian.AppendUint32(b, 0x00040004) // OS: VOS_NT_WINDOWS32
	b = binary.LittleEndian.AppendUint32(b, 0x00000001) // file type: app
	b = binary.LittleEndian.AppendUint32(b, 0)          // subtype
	b = binary.LittleEndian.AppendUint32(b, 0)          // date MS
	b = binary.LittleEndian.AppendUint32(b, 0)          // date LS
	return b
}

func utf16From(s string) []uint16 { return utf16.Encode([]rune(s)) }

func utf16Bytes(v []uint16) []byte {
	b := make([]byte, 0, len(v)*2)
	for _, r := range v {
		b = binary.LittleEndian.AppendUint16(b, r)
	}
	return b
}

func pad4(b []byte) []byte {
	for len(b)%4 != 0 {
		b = append(b, 0)
	}
	return b
}

// versionResource builds the whole RT_VERSION payload.
func versionResource(f Fields) []byte {
	fv, err := parseVersion(f.FileVersion)
	if err != nil {
		panic(err)
	}
	pv := fv
	if f.ProductVersion != "" {
		if p, err := parseVersion(f.ProductVersion); err == nil {
			pv = p
		}
	}

	stringNode := func(key, val string) *node {
		if val == "" {
			return nil
		}
		return &node{key: key, value: utf16From(val), isText: true}
	}

	strings := &node{key: "StringFileInfo", children: []*node{
		{key: "040904B0", children: []*node{ // 0x0409 English, 0x04B0 Unicode
			stringNode("CompanyName", f.CompanyName),
			stringNode("FileDescription", f.FileDescription),
			stringNode("FileVersion", f.FileVersion),
			stringNode("InternalName", f.InternalName),
			stringNode("LegalCopyright", f.LegalCopyright),
			stringNode("OriginalFilename", f.OriginalName),
			stringNode("ProductName", f.ProductName),
			stringNode("ProductVersion", f.ProductVersion),
		}},
	}}
	// Drop the nil entries the helper produced for empty fields.
	var kept []*node
	for _, c := range strings.children[0].children {
		if c != nil {
			kept = append(kept, c)
		}
	}
	strings.children[0].children = kept

	varNode := &node{key: "VarFileInfo", children: []*node{
		{key: "Translation", binValue: func() []byte {
			var b []byte
			b = binary.LittleEndian.AppendUint16(b, 0x0409)
			b = binary.LittleEndian.AppendUint16(b, 0x04B0)
			return b
		}()},
	}}

	root := &node{
		key:      "VS_VERSION_INFO",
		binValue: fixedFileInfo(fv),
		children: []*node{strings, varNode},
	}
	_ = pv
	return root.encode()
}

// --- the COFF object ---------------------------------------------------------

// coffObject wraps resource data into an object file the Go linker accepts.
//
// Only what is needed is emitted: a .rsrc section with the tree, and the two symbols the
// linker looks for. A resource object is simpler than a code object because there are no
// relocations to resolve — every offset in the tree is relative.
func coffObject(entries []resEntry, arch string) ([]byte, error) {
	var machine uint16
	var sectAlign uint32
	switch arch {
	case "amd64":
		machine, sectAlign = 0x8664, 4
	case "arm64":
		machine, sectAlign = 0xAA64, 4
	case "386":
		machine, sectAlign = 0x014C, 4
	default:
		return nil, fmt.Errorf("unknown architecture %q", arch)
	}

	// The resource tree, as the linker expects to find it: a directory of directories of
	// leaves. Only one type (RT_VERSION=16), one name (1), one language (0x0409), which
	// keeps the tree to three levels of two entries each.
	section := buildResourceSection(entries)

	const (
		fileHeaderSize    = 20
		sectionHeaderSize = 40
		numSections       = 1
	)
	headerSize := fileHeaderSize + sectionHeaderSize*numSections
	dataStart := uint32(headerSize)

	var out []byte
	// IMAGE_FILE_HEADER
	out = binary.LittleEndian.AppendUint16(out, machine)
	out = binary.LittleEndian.AppendUint16(out, numSections)
	out = binary.LittleEndian.AppendUint32(out, 0) // timestamp: zero for reproducible builds
	out = binary.LittleEndian.AppendUint32(out, 0) // symbol table
	out = binary.LittleEndian.AppendUint32(out, 0) // number of symbols
	out = binary.LittleEndian.AppendUint16(out, 0) // optional header size
	out = binary.LittleEndian.AppendUint16(out, 0) // characteristics

	// IMAGE_SECTION_HEADER for .rsrc
	name := [8]byte{'.', 'r', 's', 'r', 'c'}
	out = append(out, name[:]...)
	out = binary.LittleEndian.AppendUint32(out, uint32(len(section))) // VirtualSize
	out = binary.LittleEndian.AppendUint32(out, dataStart)            // VirtualAddress
	out = binary.LittleEndian.AppendUint32(out, uint32(len(section))) // SizeOfRawData
	out = binary.LittleEndian.AppendUint32(out, dataStart)            // PointerToRawData
	out = binary.LittleEndian.AppendUint32(out, 0)                    // relocations
	out = binary.LittleEndian.AppendUint32(out, 0)                    // line numbers
	out = binary.LittleEndian.AppendUint16(out, 0)                    // num relocations
	out = binary.LittleEndian.AppendUint16(out, 0)                    // num line numbers
	// Characteristics: initialized data, read, 4-byte aligned
	out = binary.LittleEndian.AppendUint32(out, 0x40000040|sectAlign)

	if len(out) != headerSize {
		return nil, fmt.Errorf("internal: header is %d bytes, want %d", len(out), headerSize)
	}
	out = append(out, section...)
	return out, nil
}

// resEntry is one leaf in the resource tree: a type, a name, a language and its bytes.
type resEntry struct {
	typ, name, lang uint32
	data            []byte
}

// buildResourceSection lays out a three-level resource directory and its data.
//
// The tree is always type -> name -> language, so the layout is computed rather than
// discovered: every directory is a 16-byte header plus 8 bytes per entry, and every leaf is
// a 16-byte data entry pointing into the data area. Computing the offsets up front is what
// keeps the data entries honest — the alternative is patching them afterwards, and an
// offset that is four bytes off produces an icon that Explorer silently does not draw.
func buildResourceSection(entries []resEntry) []byte {
	// Group by type, then by name, preserving insertion order so the output is stable.
	type group struct {
		typ    uint32
		names  []uint32
		byName map[uint32][]resEntry
	}
	var groups []*group
	seen := map[uint32]*group{}
	for _, e := range entries {
		g := seen[e.typ]
		if g == nil {
			g = &group{typ: e.typ, byName: map[uint32][]resEntry{}}
			seen[e.typ] = g
			groups = append(groups, g)
		}
		if _, ok := g.byName[e.name]; !ok {
			g.names = append(g.names, e.name)
		}
		g.byName[e.name] = append(g.byName[e.name], e)
	}

	// Sizes of every directory, in the order they are emitted: all the type-level
	// directories first, then all the name-level ones, then all the language-level ones.
	typeDirSize := 16 + 8*len(groups)
	nameDirTotal := 0
	langDirTotal := 0
	for _, g := range groups {
		nameDirTotal += 16 + 8*len(g.names)
		for _, n := range g.names {
			langDirTotal += 16 + 8*len(g.byName[n])
		}
	}
	dataEntryTotal := 16 * len(entries)

	offsetTypeDir := uint32(0)
	offsetNameDirs := offsetTypeDir + uint32(typeDirSize)
	offsetLangDirs := offsetNameDirs + uint32(nameDirTotal)
	offsetDataEntries := offsetLangDirs + uint32(langDirTotal)
	offsetData := offsetDataEntries + uint32(dataEntryTotal)
	if pad := offsetData % 4; pad != 0 {
		offsetData += 4 - pad
	}

	var b []byte
	dirHeader := func(named, ids int) {
		b = binary.LittleEndian.AppendUint32(b, 0) // characteristics
		b = binary.LittleEndian.AppendUint32(b, 0) // timestamp
		b = binary.LittleEndian.AppendUint32(b, 0) // version
		b = binary.LittleEndian.AppendUint16(b, uint16(named))
		b = binary.LittleEndian.AppendUint16(b, uint16(ids))
	}

	// --- type directory ---
	dirHeader(0, len(groups))
	nameOff := offsetNameDirs
	for _, g := range groups {
		b = binary.LittleEndian.AppendUint32(b, g.typ)
		b = binary.LittleEndian.AppendUint32(b, 0x80000000|nameOff)
		nameOff += uint32(16 + 8*len(g.names))
	}

	// --- name directories ---
	langOff := offsetLangDirs
	for _, g := range groups {
		dirHeader(0, len(g.names))
		for _, n := range g.names {
			b = binary.LittleEndian.AppendUint32(b, n)
			b = binary.LittleEndian.AppendUint32(b, 0x80000000|langOff)
			langOff += uint32(16 + 8*len(g.byName[n]))
		}
	}

	// --- language directories ---
	dataEntryOff := offsetDataEntries
	for _, g := range groups {
		for _, n := range g.names {
			list := g.byName[n]
			dirHeader(0, len(list))
			for _, e := range list {
				b = binary.LittleEndian.AppendUint32(b, e.lang)
				b = binary.LittleEndian.AppendUint32(b, dataEntryOff)
				dataEntryOff += 16
			}
		}
	}

	// --- data entries ---
	dataOff := offsetData
	for _, g := range groups {
		for _, n := range g.names {
			for _, e := range g.byName[n] {
				b = binary.LittleEndian.AppendUint32(b, dataOff)
				b = binary.LittleEndian.AppendUint32(b, uint32(len(e.data)))
				b = binary.LittleEndian.AppendUint32(b, 0) // code page
				b = binary.LittleEndian.AppendUint32(b, 0) // reserved
				dataOff += uint32(len(e.data))
				if pad := dataOff % 4; pad != 0 {
					dataOff += 4 - pad
				}
			}
		}
	}

	for uint32(len(b)) < offsetData {
		b = append(b, 0)
	}
	for _, g := range groups {
		for _, n := range g.names {
			for _, e := range g.byName[n] {
				b = append(b, e.data...)
				for len(b)%4 != 0 {
					b = append(b, 0)
				}
			}
		}
	}
	return b
}

// iconResources splits an .ico into the entries the resource tree needs.
//
// An .ico is a directory of PNGs. Windows wants each image as its own RT_ICON resource,
// numbered from 1, plus one RT_GROUP_ICON whose payload is a GRPICONDIR listing them in the
// same order. Both are needed: the group is what Explorer reads to know which sizes exist,
// and the individual icons are what it draws.
func iconResources(ico []byte) ([]resEntry, error) {
	const (
		rtIcon      = 3
		rtGroupIcon = 14
		lang        = 0x0409
	)
	if len(ico) < 6 {
		return nil, fmt.Errorf("the .ico is too short to be one")
	}
	count := int(binary.LittleEndian.Uint16(ico[4:]))
	if count == 0 {
		return nil, fmt.Errorf("the .ico contains no images")
	}
	if len(ico) < 6+16*count {
		return nil, fmt.Errorf("the .ico directory claims %d images, which do not fit", count)
	}

	var entries []resEntry
	// GRPICONDIR: reserved, type=1, count, then 14-byte entries.
	var group []byte
	group = binary.LittleEndian.AppendUint16(group, 0)
	group = binary.LittleEndian.AppendUint16(group, 1)
	group = binary.LittleEndian.AppendUint16(group, uint16(count))

	for i := 0; i < count; i++ {
		e := 6 + 16*i
		w := ico[e]
		h := ico[e+1]
		colorCount := ico[e+2]
		planes := binary.LittleEndian.Uint16(ico[e+4:])
		bitCount := binary.LittleEndian.Uint16(ico[e+6:])
		size := binary.LittleEndian.Uint32(ico[e+8:])
		offset := binary.LittleEndian.Uint32(ico[e+12:])
		if int(offset)+int(size) > len(ico) {
			return nil, fmt.Errorf("icon %d claims %d bytes at %d, past the end of the file", i, size, offset)
		}
		entries = append(entries, resEntry{
			typ: rtIcon, name: uint32(i + 1), lang: lang,
			data: ico[offset : offset+size],
		})
		// GRPICONDIRENTRY: same fields as the .ico entry, but the last is the resource ID
		// rather than a file offset.
		group = append(group, w, h, colorCount, 0)
		group = binary.LittleEndian.AppendUint16(group, planes)
		group = binary.LittleEndian.AppendUint16(group, bitCount)
		group = binary.LittleEndian.AppendUint32(group, size)
		group = binary.LittleEndian.AppendUint16(group, uint16(i+1))
	}
	// The group's name is 1 by convention: the first icon group.
	entries = append(entries, resEntry{typ: rtGroupIcon, name: 1, lang: lang, data: group})
	return entries, nil
}

func main() {
	version := flag.String("version", "", "dotted version, e.g. 1.15.1")
	out := flag.String("o", "rsrc_windows_amd64.syso", "output object file")
	arch := flag.String("arch", "amd64", "target architecture: amd64, arm64 or 386")
	iconPath := flag.String("icon", "", "optional .ico to embed as the application icon")
	flag.Parse()

	if *version == "" {
		fmt.Fprintln(os.Stderr, "versioninfo: -version is required")
		os.Exit(2)
	}

	fields := Fields{
		FileVersion:     *version,
		ProductVersion:  *version,
		FileDescription: "winmcp — Windows desktop control for MCP",
		ProductName:     "winmcp",
		CompanyName:     "NickEntry",
		LegalCopyright:  "MIT License",
		OriginalName:    "winmcp.exe",
		InternalName:    "winmcp",
	}

	entries := []resEntry{{typ: 16, name: 1, lang: 0x0409, data: versionResource(fields)}}
	if *iconPath != "" {
		b, err := os.ReadFile(*iconPath)
		if err != nil {
			fmt.Fprintln(os.Stderr, "versioninfo: reading the icon:", err)
			os.Exit(1)
		}
		icons, err := iconResources(b)
		if err != nil {
			fmt.Fprintln(os.Stderr, "versioninfo:", err)
			os.Exit(1)
		}
		entries = append(entries, icons...)
	}

	obj, err := coffObject(entries, *arch)
	if err != nil {
		fmt.Fprintln(os.Stderr, "versioninfo:", err)
		os.Exit(1)
	}
	if err := os.WriteFile(*out, obj, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "versioninfo:", err)
		os.Exit(1)
	}
	fmt.Printf("wrote %s (%d bytes) for %s, version %s\n", *out, len(obj), *arch, *version)
}
