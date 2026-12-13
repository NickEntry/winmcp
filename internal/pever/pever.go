// Package pever reads the version resource out of a Windows executable.
//
// # Why this is not a shell-out to winmcp -version
//
// An updater has to decide whether to replace a file it has not run. Asking the program
// is only possible when the program is willing to start — and it may not be: the version
// being replaced might be the broken one, the file might be locked, or the exe might be a
// different program entirely. Reading the resource works on a file that cannot run at all.
//
// # What it does not do
//
// It reads only the fields this project writes: the four-part file version and the string
// table. It does not verify signatures, resolve forwards, or handle a resource section
// that is malformed in a way it does not recognise — it reports an error instead, because
// guessing a version is worse than admitting it could not be read.
package pever

import (
	"debug/pe"
	"encoding/binary"
	"fmt"
	"io"
	"strings"
	"unicode/utf16"
)

// Info is what a version resource says.
type Info struct {
	// FileVersion is the dotted form, e.g. "1.15.1.0".
	FileVersion string
	// ProductVersion is usually the same.
	ProductVersion string
	// The display strings, empty when the resource does not carry them.
	FileDescription string
	ProductName     string
	CompanyName     string
	LegalCopyright  string
	OriginalName    string
}

// Read opens path and returns its version resource.
func Read(path string) (Info, error) {
	f, err := pe.Open(path)
	if err != nil {
		return Info{}, fmt.Errorf("%s is not a readable executable: %w", path, err)
	}
	defer f.Close()

	section := f.Section(".rsrc")
	if section == nil {
		return Info{}, fmt.Errorf("%s has no resource section, so it carries no version — it was probably built without one", path)
	}
	data, err := section.Data()
	if err != nil {
		return Info{}, fmt.Errorf("reading the resource section of %s: %w", path, err)
	}
	return parseResource(data)
}

// ReadReader reads the version resource from a stream, for a caller that already has the
// bytes. It buffers the whole thing, which is fine for an executable and not fine for
// anything else.
func ReadReader(r io.ReaderAt, size int64) (Info, error) {
	f, err := pe.NewFile(io.NewSectionReader(r, 0, size))
	if err != nil {
		return Info{}, err
	}
	defer f.Close()
	section := f.Section(".rsrc")
	if section == nil {
		return Info{}, fmt.Errorf("no resource section")
	}
	data, err := section.Data()
	if err != nil {
		return Info{}, err
	}
	return parseResource(data)
}

// parseResource walks the RT_VERSION tree.
//
// The tree is three directories deep — type, name, language — and every leaf points into
// the same blob. Only RT_VERSION (16) is interesting here, and only the first language,
// because this project writes exactly one.
func parseResource(rsrc []byte) (Info, error) {
	blob, err := findVersionBlob(rsrc)
	if err != nil {
		return Info{}, err
	}
	return parseVersionBlob(blob)
}

// findVersionBlob locates the RT_VERSION leaf's bytes.
func findVersionBlob(rsrc []byte) ([]byte, error) {
	const rtVersion = 16
	// Directory: 16-byte header, then entries of (id, offset).
	readDir := func(off int) (entries []dirEntry, err error) {
		if off < 0 || off+16 > len(rsrc) {
			return nil, fmt.Errorf("resource directory at %d is outside the section", off)
		}
		named := int(binary.LittleEndian.Uint16(rsrc[off+12:]))
		ids := int(binary.LittleEndian.Uint16(rsrc[off+14:]))
		n := named + ids
		base := off + 16
		if base+n*8 > len(rsrc) {
			return nil, fmt.Errorf("resource directory at %d claims %d entries, which do not fit", off, n)
		}
		for i := 0; i < n; i++ {
			e := base + i*8
			entries = append(entries, dirEntry{
				id:     binary.LittleEndian.Uint32(rsrc[e:]),
				offset: binary.LittleEndian.Uint32(rsrc[e+4:]),
			})
		}
		return entries, nil
	}

	types, err := readDir(0)
	if err != nil {
		return nil, err
	}
	var typeOff int = -1
	for _, e := range types {
		if e.id == rtVersion && e.offset&0x80000000 != 0 {
			typeOff = int(e.offset &^ 0x80000000)
			break
		}
	}
	if typeOff < 0 {
		return nil, fmt.Errorf("no version resource in the resource section")
	}

	names, err := readDir(typeOff)
	if err != nil {
		return nil, err
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("the version resource has no entries")
	}
	if names[0].offset&0x80000000 == 0 {
		return nil, fmt.Errorf("the version resource entry points at data, not a directory")
	}
	langs, err := readDir(int(names[0].offset &^ 0x80000000))
	if err != nil {
		return nil, err
	}
	if len(langs) == 0 {
		return nil, fmt.Errorf("the version resource has no languages")
	}
	if langs[0].offset&0x80000000 != 0 {
		return nil, fmt.Errorf("the version language entry points at a directory, not data")
	}
	dataOff := int(langs[0].offset &^ 0x80000000)
	if dataOff+16 > len(rsrc) {
		return nil, fmt.Errorf("the version data entry is outside the section")
	}
	// A data entry is (rva, size, codepage, reserved). The rva is relative to the section
	// start, which is what rsrc already is.
	rva := int(binary.LittleEndian.Uint32(rsrc[dataOff:]))
	size := int(binary.LittleEndian.Uint32(rsrc[dataOff+4:]))
	if rva < 0 || size < 0 || rva+size > len(rsrc) {
		return nil, fmt.Errorf("the version data (%d bytes at %d) is outside the section", size, rva)
	}
	return rsrc[rva : rva+size], nil
}

type dirEntry struct {
	id     uint32
	offset uint32
}

// parseVersionBlob reads the VS_VERSIONINFO tree.
func parseVersionBlob(b []byte) (Info, error) {
	var out Info

	// Root node: wLength, wValueLength, wType, szKey, pad, VS_FIXEDFILEINFO, children.
	wlen, _, _, key, valOff, err := readNodeHeader(b, 0)
	if err != nil {
		return out, err
	}
	if key != "VS_VERSION_INFO" {
		return out, fmt.Errorf("the version resource starts with %q, not VS_VERSION_INFO", key)
	}
	if valOff+52 <= len(b) {
		sig := binary.LittleEndian.Uint32(b[valOff:])
		if sig == 0xFEEF04BD {
			ms := binary.LittleEndian.Uint32(b[valOff+8:])
			ls := binary.LittleEndian.Uint32(b[valOff+12:])
			out.FileVersion = fmt.Sprintf("%d.%d.%d.%d", ms>>16, ms&0xffff, ls>>16, ls&0xffff)
			pms := binary.LittleEndian.Uint32(b[valOff+16:])
			pls := binary.LittleEndian.Uint32(b[valOff+20:])
			out.ProductVersion = fmt.Sprintf("%d.%d.%d.%d", pms>>16, pms&0xffff, pls>>16, pls&0xffff)
		}
	}
	if wlen <= 0 || wlen > len(b) {
		wlen = len(b)
	}

	// Children start after the fixed block, aligned to 4.
	childOff := valOff + 52
	for childOff%4 != 0 {
		childOff++
	}
	// Walk the children looking for StringFileInfo, then its table, then the pairs.
	walk(b[:wlen], childOff, func(key, value string) {
		switch key {
		case "FileDescription":
			out.FileDescription = value
		case "ProductName":
			out.ProductName = value
		case "CompanyName":
			out.CompanyName = value
		case "LegalCopyright":
			out.LegalCopyright = value
		case "OriginalFilename":
			out.OriginalName = value
		}
	})
	return out, nil
}

// walk visits every string leaf under off, in document order.
//
// It is deliberately forgiving about depth: the tree is type/name/language/string and
// always will be, but a reader that hard-codes four levels breaks on a resource written by
// a tool that nests differently. Recursing until a node has no children handles both.
func walk(b []byte, off int, visit func(key, value string)) {
	for off+6 <= len(b) {
		wlen, vlen, typ, key, valOff, err := readNodeHeader(b, off)
		if err != nil || wlen <= 0 || off+wlen > len(b) {
			return
		}
		nodeEnd := off + wlen
		if typ == 1 && vlen > 0 && valOff < nodeEnd {
			// A string leaf. vlen is in words.
			end := valOff + (vlen-1)*2 // excluding the terminating NUL
			if end > nodeEnd {
				end = nodeEnd
			}
			if end > valOff {
				visit(key, decodeUTF16(b[valOff:end]))
			}
		}
		// Recurse into whatever follows the value, if anything.
		next := valOff
		if typ == 1 && vlen > 0 {
			next = valOff + vlen*2
		} else if vlen > 0 {
			next = valOff + vlen
		}
		for next%4 != 0 {
			next++
		}
		if next < nodeEnd {
			walk(b[:nodeEnd], next, visit)
		}
		off = nodeEnd
	}
}

// readNodeHeader parses one node's fixed part and returns where its value starts.
func readNodeHeader(b []byte, off int) (wlen, vlen int, typ uint16, key string, valOff int, err error) {
	if off+6 > len(b) {
		return 0, 0, 0, "", 0, fmt.Errorf("node header at %d is outside the buffer", off)
	}
	wlen = int(binary.LittleEndian.Uint16(b[off:]))
	vlen = int(binary.LittleEndian.Uint16(b[off+2:]))
	typ = binary.LittleEndian.Uint16(b[off+4:])
	if wlen < 6 || off+wlen > len(b) {
		return 0, 0, 0, "", 0, fmt.Errorf("node at %d claims length %d, which does not fit", off, wlen)
	}
	// szKey: UTF-16 until a NUL, ending before the node does.
	i := off + 6
	var units []uint16
	for i+1 < off+wlen {
		u := binary.LittleEndian.Uint16(b[i:])
		if u == 0 {
			i += 2
			break
		}
		units = append(units, u)
		i += 2
	}
	key = string(utf16.Decode(units))
	for (i-off)%4 != 0 {
		i++
	}
	return wlen, vlen, typ, key, i, nil
}

func decodeUTF16(b []byte) string {
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, binary.LittleEndian.Uint16(b[i:]))
	}
	return strings.TrimRight(string(utf16.Decode(units)), "\x00")
}

// Compare compares two dotted versions numerically.
//
// It returns -1, 0 or 1. A component count that differs is not an error: "1.15" and
// "1.15.0.0" are the same version, and a release tag might be either.
func Compare(a, b string) int {
	pa, pb := splitVersion(a), splitVersion(b)
	n := len(pa)
	if len(pb) > n {
		n = len(pb)
	}
	for i := 0; i < n; i++ {
		var x, y int
		if i < len(pa) {
			x = pa[i]
		}
		if i < len(pb) {
			y = pb[i]
		}
		if x != y {
			if x < y {
				return -1
			}
			return 1
		}
	}
	return 0
}

func splitVersion(s string) []int {
	// A prerelease suffix is dropped: "1.15.1-rc1" compares as 1.15.1.
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	parts := strings.Split(strings.TrimSpace(s), ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n := 0
		ok := false
		for _, r := range p {
			if r < '0' || r > '9' {
				break
			}
			n = n*10 + int(r-'0')
			ok = true
		}
		if !ok {
			break
		}
		out = append(out, n)
	}
	return out
}
