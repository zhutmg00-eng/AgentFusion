package docread

import (
	"bytes"
	"compress/gzip"
	"embed"
	"encoding/binary"
	"io"
	"sync"
	"unicode"
)

// Recovering text from Type0 fonts that ship no ToUnicode CMap.
//
// XeTeX/xdvipdfmx and some Office exports write Identity-H fonts without a
// ToUnicode CMap. The character codes are then CIDs (usually glyph ids), and
// the Unicode information left is either the Adobe character collection the
// font declares (CIDSystemInfo Adobe-GB1 etc. — then codes are collection
// CIDs and Adobe's UCS2 table maps them) or the embedded font program's own
// 'cmap' table. We invert that table (glyph id → code point). When it is missing we
// refuse to guess: decoding raw glyph ids as UTF-16 produced Thai/Hangul/
// Tibetan mojibake that looked "printable" and misled the model.

// loadEmbeddedCMap fills f.glyphMap from the descendant font's embedded
// TrueType/OpenType program. It leaves the map empty when nothing usable is
// embedded (e.g. a bare CFF program).
func (d *pdfDoc) loadEmbeddedCMap(f *pdfFont, fd pdfDict) {
	arr, _ := d.resolve(fd["DescendantFonts"]).([]any)
	if len(arr) == 0 {
		return
	}
	cid := d.dictOf(arr[0])
	if cid == nil {
		return
	}
	desc := d.dictOf(cid["FontDescriptor"])
	if desc == nil {
		return
	}
	var program []byte
	if s, ok := d.resolve(desc["FontFile2"]).(pdfStream); ok {
		program, _ = d.decodeStream(s)
	} else if s, ok := d.resolve(desc["FontFile3"]).(pdfStream); ok && nameOf(s.dict["Subtype"]) == "OpenType" {
		program, _ = d.decodeStream(s)
	}
	if len(program) == 0 {
		return
	}
	gidToRune := sfntGlyphRunes(program)
	if len(gidToRune) == 0 {
		return
	}
	// CID → GID: Identity unless a CIDToGIDMap stream says otherwise.
	var cidToGID []byte
	if s, ok := d.resolve(cid["CIDToGIDMap"]).(pdfStream); ok {
		cidToGID, _ = d.decodeStream(s)
	}
	f.glyphMap = map[uint32]rune{}
	if len(cidToGID) >= 2 {
		for c := 0; c+1 < len(cidToGID); c += 2 {
			g := binary.BigEndian.Uint16(cidToGID[c:])
			if r, ok := gidToRune[g]; ok && g != 0 {
				f.glyphMap[uint32(c/2)] = r
			}
		}
		return
	}
	for g, r := range gidToRune {
		f.glyphMap[uint32(g)] = r
	}
}

// sfntGlyphRunes parses an sfnt (TrueType/OpenType) program and returns the
// inverse of its best Unicode cmap subtable.
func sfntGlyphRunes(b []byte) map[uint16]rune {
	if len(b) < 12 {
		return nil
	}
	n := int(binary.BigEndian.Uint16(b[4:]))
	var cmap []byte
	for i := 0; i < n; i++ {
		rec := 12 + 16*i
		if rec+16 > len(b) {
			return nil
		}
		if string(b[rec:rec+4]) == "cmap" {
			off := int(binary.BigEndian.Uint32(b[rec+8:]))
			ln := int(binary.BigEndian.Uint32(b[rec+12:]))
			if off < 0 || ln < 4 || off+ln > len(b) {
				return nil
			}
			cmap = b[off : off+ln]
		}
	}
	if cmap == nil {
		return nil
	}
	// Prefer full-repertoire Unicode (3,10 / 0,4+), then BMP (3,1 / 0,x).
	best, bestRank := -1, 0
	count := int(binary.BigEndian.Uint16(cmap[2:]))
	for i := 0; i < count; i++ {
		rec := 4 + 8*i
		if rec+8 > len(cmap) {
			break
		}
		pid, eid := binary.BigEndian.Uint16(cmap[rec:]), binary.BigEndian.Uint16(cmap[rec+2:])
		rank := 0
		switch {
		case pid == 3 && eid == 10 || pid == 0 && eid >= 4:
			rank = 3
		case pid == 3 && eid == 1 || pid == 0:
			rank = 2
		}
		if rank > bestRank {
			best, bestRank = int(binary.BigEndian.Uint32(cmap[rec+4:])), rank
		}
	}
	if best < 0 || best+4 > len(cmap) {
		return nil
	}
	sub := cmap[best:]
	out := map[uint16]rune{}
	put := func(r rune, g uint32) {
		if g == 0 || g > 0xffff || !unicode.IsPrint(r) {
			return
		}
		// Several code points may share a glyph; keep the lowest (the
		// unified ideograph rather than a compatibility duplicate).
		if old, ok := out[uint16(g)]; !ok || r < old {
			out[uint16(g)] = r
		}
	}
	switch binary.BigEndian.Uint16(sub) {
	case 4:
		if len(sub) < 14 {
			return nil
		}
		segs := int(binary.BigEndian.Uint16(sub[6:])) / 2
		end, start, delta, rangeOff := 14, 16+2*segs, 16+4*segs, 16+6*segs
		if rangeOff+2*segs > len(sub) {
			return nil
		}
		for s := 0; s < segs; s++ {
			e := binary.BigEndian.Uint16(sub[end+2*s:])
			st := binary.BigEndian.Uint16(sub[start+2*s:])
			dl := binary.BigEndian.Uint16(sub[delta+2*s:])
			ro := int(binary.BigEndian.Uint16(sub[rangeOff+2*s:]))
			if st > e || e == 0xffff && st == 0xffff {
				continue
			}
			for c := uint32(st); c <= uint32(e); c++ {
				var g uint16
				if ro == 0 {
					g = uint16(c) + dl
				} else {
					at := rangeOff + 2*s + ro + 2*int(c-uint32(st))
					if at+2 > len(sub) {
						break
					}
					g = binary.BigEndian.Uint16(sub[at:])
					if g != 0 {
						g += dl
					}
				}
				put(rune(c), uint32(g))
			}
		}
	case 12:
		if len(sub) < 16 {
			return nil
		}
		groups := int(binary.BigEndian.Uint32(sub[12:]))
		for i := 0; i < groups && 16+12*i+12 <= len(sub); i++ {
			rec := sub[16+12*i:]
			st, e, g := binary.BigEndian.Uint32(rec), binary.BigEndian.Uint32(rec[4:]), binary.BigEndian.Uint32(rec[8:])
			if e < st || e-st > 0x10ffff {
				continue
			}
			for c := st; c <= e && c <= 0x10ffff; c++ {
				put(rune(c), g+(c-st))
			}
		}
	case 6:
		if len(sub) < 10 {
			return nil
		}
		first, cnt := binary.BigEndian.Uint16(sub[6:]), int(binary.BigEndian.Uint16(sub[8:]))
		for i := 0; i < cnt && 10+2*i+2 <= len(sub); i++ {
			put(rune(int(first)+i), uint32(binary.BigEndian.Uint16(sub[10+2*i:])))
		}
	}
	return out
}

// plausibleText reports whether s reads like real text in the scripts a
// Chinese/English document uses. It guards the raw UTF-16 fallback for fonts
// without any Unicode information.
func plausibleText(s string) bool {
	total, good := 0, 0
	for _, r := range s {
		if r == ' ' || r == '\t' || r == '\n' {
			continue
		}
		total++
		switch {
		case r >= 0x21 && r <= 0x7e, r >= 0xa0 && r <= 0x24f, r >= 0x370 && r <= 0x3ff, // Latin, Greek
			r >= 0x2000 && r <= 0x206f, r >= 0x2100 && r <= 0x22ff, r >= 0x2460 && r <= 0x25ff, // punctuation, symbols, math
			r >= 0x3000 && r <= 0x303f, r >= 0x3400 && r <= 0x4dbf, r >= 0x4e00 && r <= 0x9fff, // CJK
			r >= 0xff00 && r <= 0xffef:
			good++
		}
	}
	return total > 0 && good*10 >= total*9
}

//go:embed cidmaps/*.gz
var cidMaps embed.FS

var (
	cidMapMu    sync.Mutex
	cidMapCache = map[string]*pdfFont{}
)

// adobeCollection returns the Adobe character collection (GB1, CNS1, Japan1,
// Korea1) a descendant CID font declares, or "".
func (d *pdfDoc) adobeCollection(fd pdfDict) string {
	arr, _ := d.resolve(fd["DescendantFonts"]).([]any)
	if len(arr) == 0 {
		return ""
	}
	cid := d.dictOf(arr[0])
	if cid == nil {
		return ""
	}
	info := d.dictOf(cid["CIDSystemInfo"])
	if info == nil {
		return ""
	}
	str := func(v any) string {
		switch x := d.resolve(v).(type) {
		case []byte:
			return string(x)
		case string:
			return x
		case pdfName:
			return string(x)
		}
		return ""
	}
	if str(info["Registry"]) != "Adobe" {
		return ""
	}
	switch o := str(info["Ordering"]); o {
	case "GB1", "CNS1", "Japan1", "Korea1":
		return o
	}
	return ""
}

// useCollectionMap maps Identity-H/V codes (= CIDs) of an Adobe collection to
// Unicode with Adobe's published <collection>-UCS2 table.
func (f *pdfFont) useCollectionMap(ordering string) bool {
	cidMapMu.Lock()
	defer cidMapMu.Unlock()
	t, ok := cidMapCache[ordering]
	if !ok {
		raw, e := cidMaps.ReadFile("cidmaps/Adobe-" + ordering + "-UCS2.gz")
		if e == nil {
			if zr, e := gzip.NewReader(bytes.NewReader(raw)); e == nil {
				if text, e := io.ReadAll(io.LimitReader(zr, 4<<20)); e == nil {
					t = &pdfFont{cmap: map[uint32]string{}}
					t.parseToUnicode(text)
				}
			}
		}
		cidMapCache[ordering] = t
	}
	if t == nil || !t.hasCMap {
		return false
	}
	// The table is shared and read-only after parsing.
	f.cmap, f.codeLens, f.hasCMap = t.cmap, []int{2}, true
	return true
}
