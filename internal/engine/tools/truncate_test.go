package tools_test

import (
	"strings"
	"testing"

	"github.com/TongTong313/merakcode/internal/engine/tools"
)

func TestTruncateHeadLineLimit(t *testing.T) {
	options := tools.TruncateOptions{MaxLines: 2}
	checkTruncation(t, tools.TruncateHead("", options), "", "", 0, 0)
	checkTruncation(t, tools.TruncateHead("a\nb\n", options), "a\nb\n", "a\nb\n", 2, 2)
	text := "a\n\nb\nc\nd\n"
	checkTruncation(t, tools.TruncateHead(text, options), text, "a\n", 5, 2)
}

func checkTruncation(t *testing.T, got tools.TruncateResult, original, content string, totalLines, shownLines int) {
	t.Helper()
	want := tools.TruncateResult{
		Content: content, Truncated: content != original,
		TotalLines: totalLines, ShownLines: shownLines,
		TotalBytes: len(original), ShownBytes: len(content),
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
		{"abc\ndef\ng", 6, "abc", 3, 1},
		{"abc\ndef\ng", 7, "abc\ndef", 3, 2},
		{"abc\n", 3, "abc", 1, 1},
		{"你好世界", 5, "你", 1, 1},
		{"你好世界", 2, "", 1, 0},
	} {
		got := tools.TruncateHead(sample.text, tools.TruncateOptions{MaxBytes: sample.maxBytes})
		checkTruncation(t, got, sample.text, sample.want, sample.total, sample.shown)
	}
}

func TestTruncateTailLineLimit(t *testing.T) {
	text := "0\n1\n2\n3\n4\n5\n6\n7\n8\n9\n"
	checkTruncation(t, tools.TruncateTail(text, tools.TruncateOptions{MaxLines: 3}), text, "7\n8\n9", 10, 3)
	options := tools.TruncateOptions{MaxLines: 2}
	checkTruncation(t, tools.TruncateTail("\na\nb", options), "\na\nb", "a\nb", 3, 2)
	checkTruncation(t, tools.TruncateTail("a\nb\n\n", options), "a\nb\n\n", "b\n", 3, 2)
	checkTruncation(t, tools.TruncateTail("a\nb\n", options), "a\nb\n", "a\nb\n", 2, 2)
	checkTruncation(t, tools.TruncateTail("", options), "", "", 0, 0)
}

func TestTruncateDefaultLimits(t *testing.T) {
	manyLines := strings.Repeat("x\n", 2000)
	longLine := strings.Repeat("x", 50*1024)
	for _, options := range []tools.TruncateOptions{{}, {MaxLines: -1, MaxBytes: -1}} {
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
		{"g\nabc\ndef", 6, "def", 3, 1},
		{"g\nabc\ndef", 7, "abc\ndef", 3, 2},
		{"line1\n你好世界", 5, "界", 2, 1},
		{"line1\n你好世界", 2, "", 2, 0},
	} {
		got := tools.TruncateTail(sample.text, tools.TruncateOptions{MaxBytes: sample.maxBytes})
		checkTruncation(t, got, sample.text, sample.want, sample.total, sample.shown)
	}
}

func TestTruncateLineRuneLimit(t *testing.T) {
	for _, sample := range []struct {
		line  string
		limit int
		want  string
	}{
		{"hello世界", 10, "hello世界"},
		{"hello世界", 7, "hello世界"},
		{"hello世界", 6, "hello世"},
		{strings.Repeat("界", 2000) + "x", 0, strings.Repeat("界", 2000)},
		{strings.Repeat("界", 2000) + "x", -1, strings.Repeat("界", 2000)},
	} {
		got, truncated := tools.TruncateLine(sample.line, sample.limit)
		if got != sample.want || truncated != (got != sample.line) {
			t.Fatalf("limit %d: got (%q, %t), want %q", sample.limit, got, truncated, sample.want)
		}
	}
}
