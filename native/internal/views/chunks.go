package views

import (
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/egoist/mygo/transfer"
	"github.com/egoist/mygo/ui"
	"github.com/egoist/mygo/ui/markdown"
	"github.com/egoist/mygo/ui/markdown/parser"
)

const (
	// chunkThresholdBytes is the minimum byte size of a completed assistant
	// Markdown message before it is split into multiple virtual list rows
	// (docs/research/m0-long-markdown.md §5.2: ~4 KB).
	chunkThresholdBytes = 4 * 1024

	// chunkMaxBytes is the target upper bound per chunk row (2–4 KB sweet spot
	// from m0-long-markdown.md §4.2). A single top-level block larger than this
	// stays intact as its own chunk so fenced code blocks and tables are never
	// split down the middle.
	chunkMaxBytes = 3 * 1024

	// maxChunkCacheEntries bounds the in-memory slice-header cache.
	maxChunkCacheEntries = 256
)

// MarkdownChunk is one top-level-block slice of a long Markdown reply.
// Text is a sub-slice of the full source string (zero copy of bytes).
type MarkdownChunk struct {
	Index     int
	StartByte int
	EndByte   int
	StartRune int
	EndRune   int
	Text      string
}

// TimelineRow is one virtual row rendered by the timeline ui.List.
// Short messages and non-text blocks map 1:1 to a single TimelineRow; long
// completed assistant Markdown blocks expand into multiple TimelineRows with
// stable keys "<blockID>#c<chunkIdx>".
type TimelineRow struct {
	Key           string
	Block         Block
	SourceBlockID string
	FullSource    string
	ChunkIndex    int
	ChunkCount    int
	StartByte     int
	EndByte       int
	StartRune     int
	EndRune       int
}

// Equal reports whether two timeline rows represent the same renderable item.
func (r TimelineRow) Equal(o TimelineRow) bool {
	return r.Key == o.Key &&
		r.Block.Equal(o.Block) &&
		r.SourceBlockID == o.SourceBlockID &&
		r.ChunkIndex == o.ChunkIndex &&
		r.ChunkCount == o.ChunkCount &&
		r.StartByte == o.StartByte &&
		r.EndByte == o.EndByte
}

// SplitMarkdownChunks splits src along CommonMark/GFM top-level block
// boundaries using MyGo's markdown parser so each chunk is at most maxBytes
// (unless a single top-level block exceeds maxBytes). Cut points never land
// inside fenced code blocks, tables, lists or blockquotes.
func SplitMarkdownChunks(src string, maxBytes int) []MarkdownChunk {
	if src == "" {
		return nil
	}
	if maxBytes <= 0 {
		maxBytes = chunkMaxBytes
	}
	doc := parser.Parse(src)
	var raw [][2]int
	start, end := -1, -1
	for i := range doc.Children(0) {
		b := doc.Block(i)
		if b.Start < 0 || b.End <= b.Start || b.End > len(src) {
			continue
		}
		if start >= 0 && b.End-start > maxBytes {
			raw = append(raw, [2]int{start, end})
			start = -1
		}
		if start < 0 {
			start = b.Start
		}
		end = b.End
	}
	if start >= 0 && end > start {
		raw = append(raw, [2]int{start, end})
	}
	if len(raw) == 0 {
		return []MarkdownChunk{{
			Index:     0,
			StartByte: 0,
			EndByte:   len(src),
			StartRune: 0,
			EndRune:   utf8.RuneCountInString(src),
			Text:      src,
		}}
	}
	chunks := make([]MarkdownChunk, len(raw))
	prevByte := 0
	prevRune := 0
	for idx, span := range raw {
		sByte, eByte := span[0], span[1]
		if sByte > prevByte {
			prevRune += utf8.RuneCountInString(src[prevByte:sByte])
		}
		startRune := prevRune
		chunkRunes := utf8.RuneCountInString(src[sByte:eByte])
		endRune := startRune + chunkRunes
		prevByte = eByte
		prevRune = endRune
		chunks[idx] = MarkdownChunk{
			Index:     idx,
			StartByte: sByte,
			EndByte:   eByte,
			StartRune: startRune,
			EndRune:   endRune,
			Text:      src[sByte:eByte],
		}
	}
	return chunks
}

// chunkCache caches parsed chunk slice headers keyed by (blockID, body length,
// body) so switching sessions or toggling panels avoids re-parsing unchanged
// long messages (m0-long-markdown.md §5.4 & §5.6).
type chunkCacheEntry struct {
	body   string
	chunks []MarkdownChunk
}

var chunkCache = struct {
	mu      sync.Mutex
	entries map[string]chunkCacheEntry
}{
	entries: map[string]chunkCacheEntry{},
}

func cachedChunks(blockID, body string) []MarkdownChunk {
	chunkCache.mu.Lock()
	if entry, ok := chunkCache.entries[blockID]; ok && entry.body == body {
		chunkCache.mu.Unlock()
		return entry.chunks
	}
	chunkCache.mu.Unlock()

	chunks := SplitMarkdownChunks(body, chunkMaxBytes)

	chunkCache.mu.Lock()
	if len(chunkCache.entries) >= maxChunkCacheEntries {
		clear(chunkCache.entries)
	}
	chunkCache.entries[blockID] = chunkCacheEntry{body: body, chunks: chunks}
	chunkCache.mu.Unlock()
	return chunks
}

// ExpandTimelineRows turns session blocks into virtual list rows:
//   - streaming blocks (StatusStreaming or matching liveBlockID) stay 1 row;
//   - user messages, short messages (<= chunkThresholdBytes) and non-text
//     blocks stay 1 row with key = block.ID;
//   - long completed assistant Markdown messages (> chunkThresholdBytes) split
//     into 2–4 KB chunk rows with stable keys "<block.ID>#c<chunkIdx>".
func ExpandTimelineRows(blocks []Block, liveBlockID string) []TimelineRow {
	if len(blocks) == 0 {
		return nil
	}
	rows := make([]TimelineRow, 0, len(blocks))
	for _, b := range blocks {
		isStreaming := b.Status == StatusStreaming || (liveBlockID != "" && b.ID == liveBlockID)
		if b.Kind != KindText || b.User || isStreaming || len(b.Body) <= chunkThresholdBytes {
			rows = append(rows, TimelineRow{
				Key:           b.ID,
				Block:         b,
				SourceBlockID: b.ID,
				FullSource:    b.Body,
				ChunkIndex:    0,
				ChunkCount:    1,
				StartByte:     0,
				EndByte:       len(b.Body),
				StartRune:     0,
				EndRune:       utf8.RuneCountInString(b.Body),
			})
			continue
		}
		chunks := cachedChunks(b.ID, b.Body)
		if len(chunks) <= 1 {
			rows = append(rows, TimelineRow{
				Key:           b.ID,
				Block:         b,
				SourceBlockID: b.ID,
				FullSource:    b.Body,
				ChunkIndex:    0,
				ChunkCount:    1,
				StartByte:     0,
				EndByte:       len(b.Body),
				StartRune:     0,
				EndRune:       utf8.RuneCountInString(b.Body),
			})
			continue
		}
		for _, ch := range chunks {
			chunkBlock := b
			chunkBlock.ID = b.ID + "#c" + itoa(ch.Index)
			chunkBlock.Body = ch.Text
			rows = append(rows, TimelineRow{
				Key:           chunkBlock.ID,
				Block:         chunkBlock,
				SourceBlockID: b.ID,
				FullSource:    b.Body,
				ChunkIndex:    ch.Index,
				ChunkCount:    len(chunks),
				StartByte:     ch.StartByte,
				EndByte:       ch.EndByte,
				StartRune:     ch.StartRune,
				EndRune:       ch.EndRune,
			})
		}
	}
	return rows
}

func timelineRowsEqual(a, b []TimelineRow) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !a[i].Equal(b[i]) {
			return false
		}
	}
	return true
}

// ExtractSourceByRunes extracts [startRune, endRune) from fullSource using rune
// offsets (clamped safely to the source length). Used for source-backed
// cross-chunk copy so recycled intermediate rows are never lost.
func ExtractSourceByRunes(fullSource string, startRune, endRune int) string {
	if startRune < 0 {
		startRune = 0
	}
	if endRune <= startRune {
		return ""
	}
	startByte := runeIndexToByte(fullSource, startRune)
	endByte := runeIndexToByte(fullSource, endRune)
	if startByte >= len(fullSource) || endByte <= startByte {
		return ""
	}
	return fullSource[startByte:endByte]
}

// CopyTimelineSelection builds clipboard data for a selection across timeline
// rows. When the selection starts in one chunk and ends in a later chunk of
// the same long message, it resolves the start and end rune offsets against
// the original FullSource so any recycled intermediate chunks are preserved in
// full (m0-long-markdown.md §5.5). Otherwise it delegates to markdown.CopyData.
func CopyTimelineSelection(rows []TimelineRow, parts []ui.SelectedText) transfer.Data {
	if len(parts) == 0 {
		return transfer.TextData("")
	}
	if text, ok := recoverCrossChunkSelection(rows, parts); ok {
		return transfer.TextData(text)
	}
	return markdown.CopyData(parts)
}

// recoverCrossChunkSelection checks if parts span multiple chunks of a single
// chunked message and slices the full source text by rune offset so recycled
// intermediate chunks are included intact.
func recoverCrossChunkSelection(rows []TimelineRow, parts []ui.SelectedText) (string, bool) {
	if len(parts) < 2 || len(rows) < 2 {
		return "", false
	}
	first := parts[0]
	last := parts[len(parts)-1]

	firstRowIdx, startRune, okStart := locateSelectedEndpoint(rows, 0, first, true)
	if !okStart || rows[firstRowIdx].ChunkCount <= 1 {
		return "", false
	}
	lastRowIdx, endRune, okEnd := locateSelectedEndpoint(rows, firstRowIdx, last, false)
	if !okEnd {
		return "", false
	}
	if rows[firstRowIdx].SourceBlockID != rows[lastRowIdx].SourceBlockID {
		return "", false
	}
	if rows[lastRowIdx].ChunkIndex <= rows[firstRowIdx].ChunkIndex {
		return "", false
	}
	if endRune <= startRune {
		return "", false
	}
	return ExtractSourceByRunes(rows[firstRowIdx].FullSource, startRune, endRune), true
}

// locateSelectedEndpoint finds which chunk row owns part and computes the
// absolute rune offset in FullSource for either part.Start (pickStart=true) or
// part.End (pickStart=false).
func locateSelectedEndpoint(rows []TimelineRow, fromRow int, part ui.SelectedText, pickStart bool) (rowIdx int, absRune int, ok bool) {
	selected := sliceRunes(part.Text, part.Start, part.End)
	if strings.TrimSpace(selected) == "" && strings.TrimSpace(part.Text) == "" {
		return -1, 0, false
	}

	// Search order: forward for start endpoint, backward for end endpoint so a
	// repeated phrase resolves to the outermost matching chunk.
	indices := make([]int, 0, len(rows)-fromRow)
	if pickStart {
		for i := fromRow; i < len(rows); i++ {
			indices = append(indices, i)
		}
	} else {
		for i := len(rows) - 1; i >= fromRow; i-- {
			indices = append(indices, i)
		}
	}

	// Pass 1: exact paragraph match in chunk source.
	if part.Text != "" {
		for _, i := range indices {
			r := rows[i]
			if r.ChunkCount <= 1 {
				continue
			}
			pos := strings.Index(r.Block.Body, part.Text)
			if pos < 0 {
				continue
			}
			baseRune := r.StartRune + utf8.RuneCountInString(r.Block.Body[:pos])
			if pickStart {
				return i, baseRune + part.Start, true
			}
			return i, baseRune + part.End, true
		}
	}

	// Pass 2: exact match of the selected substring (handles inline markdown
	// markers around the paragraph such as headings or emphasis).
	if selected != "" {
		for _, i := range indices {
			r := rows[i]
			if r.ChunkCount <= 1 {
				continue
			}
			pos := strings.Index(r.Block.Body, selected)
			if !pickStart {
				pos = strings.LastIndex(r.Block.Body, selected)
			}
			if pos < 0 {
				continue
			}
			baseRune := r.StartRune + utf8.RuneCountInString(r.Block.Body[:pos])
			if pickStart {
				return i, baseRune, true
			}
			return i, baseRune + utf8.RuneCountInString(selected), true
		}
	}
	return -1, 0, false
}

func sliceRunes(s string, start, end int) string {
	if start < 0 {
		start = 0
	}
	if end <= start {
		return ""
	}
	sb := runeIndexToByte(s, start)
	eb := runeIndexToByte(s, end)
	if sb >= len(s) || eb <= sb {
		return ""
	}
	return s[sb:eb]
}

func runeIndexToByte(s string, runeIdx int) int {
	if runeIdx <= 0 {
		return 0
	}
	count := 0
	for i := range s {
		if count == runeIdx {
			return i
		}
		count++
	}
	return len(s)
}
