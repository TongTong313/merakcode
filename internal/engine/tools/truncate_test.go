package tools_test

import (
	"strings"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/tools"
)

func TestTruncateHeadLineLimit(t *testing.T) {
	options := tools.TruncateOptions{
		MaxLines: 2,
	}
	checkTruncation(t, tools.TruncateHead("", options), "", "", 0, 0)
	checkTruncation(t, tools.TruncateHead("a\nb\n", options), "a\nb\n", "a\nb\n", 2, 2)
	text := "a\n\nb\nc\nd\n"
	checkTruncation(t, tools.TruncateHead(text, options), text, "a\n", 5, 2)
}

func checkTruncation(t *testing.T, got tools.TruncateResult, original, content string, totalLines, shownLines int) {
	t.Helper()
	want := tools.TruncateResult{
		Content:    content,
		Truncated:  content != original,
		TotalLines: totalLines,
		ShownLines: shownLines,
		TotalBytes: len(original),
		ShownBytes: len(content),
	}
	if got != want {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestTruncateHeadByteLimit(t *testing.T) {
	for _, sample := range []struct {
		text     string
		maxBytes int
		want     string
		total    int
		shown    int
	}{
		{
			text:     "abc\ndef\ng",
			maxBytes: 6,
			want:     "abc",
			total:    3,
			shown:    1,
		},
		{
			text:     "abc\ndef\ng",
			maxBytes: 7,
			want:     "abc\ndef",
			total:    3,
			shown:    2,
		},
		{
			text:     "abc\n",
			maxBytes: 3,
			want:     "abc",
			total:    1,
			shown:    1,
		},
		{
			text:     "你好世界",
			maxBytes: 5,
			want:     "你",
			total:    1,
			shown:    1,
		},
		{
			text:     "你好世界",
			maxBytes: 2,
			want:     "",
			total:    1,
			shown:    0,
		},
	} {
		got := tools.TruncateHead(sample.text, tools.TruncateOptions{
			MaxBytes: sample.maxBytes,
		})
		checkTruncation(t, got, sample.text, sample.want, sample.total, sample.shown)
	}
}

func TestTruncateTailLineLimit(t *testing.T) {
	text := "0\n1\n2\n3\n4\n5\n6\n7\n8\n9\n"
	checkTruncation(t, tools.TruncateTail(text, tools.TruncateOptions{
		MaxLines: 3,
	}), text, "7\n8\n9", 10, 3)
	options := tools.TruncateOptions{
		MaxLines: 2,
	}
	checkTruncation(t, tools.TruncateTail("\na\nb", options), "\na\nb", "a\nb", 3, 2)
	checkTruncation(t, tools.TruncateTail("a\nb\n\n", options), "a\nb\n\n", "b\n", 3, 2)
	checkTruncation(t, tools.TruncateTail("a\nb\n", options), "a\nb\n", "a\nb\n", 2, 2)
	checkTruncation(t, tools.TruncateTail("", options), "", "", 0, 0)
}

func TestTruncateDefaultLimits(t *testing.T) {
	manyLines := strings.Repeat("x\n", 2000)
	longLine := strings.Repeat("x", 50*1024)
	for _, options := range []tools.TruncateOptions{
		{},
		{
			MaxLines: -1,
			MaxBytes: -1,
		},
	} {
		text := "first\n" + manyLines
		checkTruncation(t, tools.TruncateTail(text, options), text, strings.TrimSuffix(manyLines, "\n"), 2001, 2000)
		text = "first\n" + longLine
		checkTruncation(t, tools.TruncateTail(text, options), text, longLine, 2, 1)
		text = manyLines + "last"
		checkTruncation(t, tools.TruncateHead(text, options), text, strings.TrimSuffix(manyLines, "\n"), 2001, 2000)
		text = longLine + "\nlast"
		checkTruncation(t, tools.TruncateHead(text, options), text, longLine, 2, 1)
	}
}

func TestTruncateTailByteLimit(t *testing.T) {
	for _, sample := range []struct {
		text     string
		maxBytes int
		want     string
		total    int
		shown    int
	}{
		{
			text:     "g\nabc\ndef",
			maxBytes: 6,
			want:     "def",
			total:    3,
			shown:    1,
		},
		{
			text:     "g\nabc\ndef",
			maxBytes: 7,
			want:     "abc\ndef",
			total:    3,
			shown:    2,
		},
		{
			text:     "line1\n你好世界",
			maxBytes: 5,
			want:     "界",
			total:    2,
			shown:    1,
		},
		{
			text:     "line1\n你好世界",
			maxBytes: 2,
			want:     "",
			total:    2,
			shown:    0,
		},
	} {
		got := tools.TruncateTail(sample.text, tools.TruncateOptions{
			MaxBytes: sample.maxBytes,
		})
		checkTruncation(t, got, sample.text, sample.want, sample.total, sample.shown)
	}
}

func TestTruncateLineRuneLimit(t *testing.T) {
	for _, sample := range []struct {
		line  string
		limit int
		want  string
	}{
		{
			line:  "hello世界",
			limit: 10,
			want:  "hello世界",
		},
		{
			line:  "hello世界",
			limit: 7,
			want:  "hello世界",
		},
		{
			line:  "hello世界",
			limit: 6,
			want:  "hello世",
		},
		{
			line:  strings.Repeat("界", 2000) + "x",
			limit: 0,
			want:  strings.Repeat("界", 2000),
		},
		{
			line:  strings.Repeat("界", 2000) + "x",
			limit: -1,
			want:  strings.Repeat("界", 2000),
		},
	} {
		got, truncated := tools.TruncateLine(sample.line, sample.limit)
		if got != sample.want || truncated != (got != sample.line) {
			t.Fatalf("limit %d: got (%q, %t), want %q", sample.limit, got, truncated, sample.want)
		}
	}
}
