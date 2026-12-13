package tools

import (
	"strings"
	"unicode/utf8"
)

// DefaultMaxLines and DefaultMaxBytes cap tool output. DefaultMaxLineRunes caps a single line.
const (
	DefaultMaxLines     = 2000
	DefaultMaxBytes     = 50 * 1024
	DefaultMaxLineRunes = 2000
)

// TruncateOptions limits tool output by line count and byte size.
// Each non-positive limit uses its default.
type TruncateOptions struct {
	MaxLines int
	MaxBytes int
}

// TruncateResult reports the original and retained sizes alongside the output.
// A final newline terminates the last logical line, including an empty one.
type TruncateResult struct {
	Content    string
	Truncated  bool
	TotalLines int
	ShownLines int
	TotalBytes int
	ShownBytes int
}

// TruncateHead keeps the first complete lines within both limits. If the first
// line alone exceeds the byte limit, it keeps the prefix ending at a UTF-8 boundary.
func TruncateHead(text string, options TruncateOptions) TruncateResult {
	options = options.withDefaults()
	result := fullOutput(text)
	if result.TotalLines <= options.MaxLines && result.TotalBytes <= options.MaxBytes {
		return result
	}

	body := strings.TrimSuffix(text, "\n")
	end, shownLines := 0, 0
	for start := 0; shownLines < min(options.MaxLines, result.TotalLines); start = end + 1 {
		line, _, _ := strings.Cut(body[start:], "\n")
		lineEnd := start + len(line)
		if lineEnd > options.MaxBytes {
			break
		}
		end = lineEnd
		shownLines++
	}
	if shownLines == 0 {
		// Move the byte cutoff back to the start of the incomplete rune.
		end = options.MaxBytes
		for end > 0 && !utf8.RuneStart(body[end]) {
			end--
		}
		if end > 0 {
			shownLines = 1
		}
	}
	return result.retain(body[:end], shownLines)
}

// TruncateTail keeps the last complete lines within both limits. If the last
// line alone exceeds the byte limit, it keeps the suffix starting at a UTF-8 boundary.
func TruncateTail(text string, options TruncateOptions) TruncateResult {
	options = options.withDefaults()
	result := fullOutput(text)
	if result.TotalLines <= options.MaxLines && result.TotalBytes <= options.MaxBytes {
		return result
	}

	body := strings.TrimSuffix(text, "\n")
	start, shownLines := len(body), 0
	for end := len(body); shownLines < min(options.MaxLines, result.TotalLines); end = start - 1 {
		lineStart := strings.LastIndexByte(body[:end], '\n') + 1
		if len(body)-lineStart > options.MaxBytes {
			break
		}
		start = lineStart
		shownLines++
	}
	if shownLines == 0 {
		// Skip the partial rune at the beginning of the byte window.
		start = len(body) - options.MaxBytes
		for start < len(body) && !utf8.RuneStart(body[start]) {
			start++
		}
		if start < len(body) {
			shownLines = 1
		}
	}
	return result.retain(body[start:], shownLines)
}

// TruncateLine keeps at most maxRunes Unicode code points from a single line.
// A non-positive limit uses DefaultMaxLineRunes.
func TruncateLine(line string, maxRunes int) (string, bool) {
	if maxRunes <= 0 {
		maxRunes = DefaultMaxLineRunes
	}
	count := 0
	for byteIndex := range line {
		if count == maxRunes {
			return strings.Clone(line[:byteIndex]), true
		}
		count++
	}
	return line, false
}

// withDefaults fills each unspecified limit independently.
func (o TruncateOptions) withDefaults() TruncateOptions {
	if o.MaxLines <= 0 {
		o.MaxLines = DefaultMaxLines
	}
	if o.MaxBytes <= 0 {
		o.MaxBytes = DefaultMaxBytes
	}
	return o
}

// fullOutput counts logical lines while preserving the original text verbatim.
func fullOutput(text string) TruncateResult {
	lines := 0
	if text != "" {
		lines = strings.Count(strings.TrimSuffix(text, "\n"), "\n") + 1
	}
	return TruncateResult{
		Content:    text,
		TotalLines: lines,
		ShownLines: lines,
		TotalBytes: len(text),
		ShownBytes: len(text),
	}
}

// retain copies the retained text so the result cannot keep a large source string alive.
func (r TruncateResult) retain(content string, shownLines int) TruncateResult {
	r.Content = strings.Clone(content)
	r.Truncated = true
	r.ShownLines = shownLines
	r.ShownBytes = len(content)
	return r
}
