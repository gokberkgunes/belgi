package term

import (
	"strings"
	"testing"
)

func TestDecode(t *testing.T) {
	for _, tt := range []struct {
		in      string
		expired bool
		want    Event
		used    int
	}{
		{in: "\x1b", expired: true, want: key("esc"), used: 1},
		{in: "\x1ba", want: key("esc"), used: 1},
		{in: "\x1bc", want: key("esc"), used: 1},
		{in: "\x1b["},
		{in: "\x1b[", expired: true, want: key("esc"), used: 1},
		{in: "\x1bO", expired: true, want: key("esc"), used: 1},
		{in: "\x1b[Bj", want: key("down"), used: 3},
		{in: "\x1bOA", want: key("up"), used: 3},
		{in: "\x1b[Z", want: key("shift-tab"), used: 3},
		{in: "\x1b[3~", want: key("delete"), used: 4},
		{in: "\x1b[200~", want: Event{Kind: pasteStart}, used: 6},
		{in: "\x1b[I", want: Event{Kind: EventFocusIn}, used: 3},
		{in: "\x1b[?62;4;22c", want: Event{Kind: EventDeviceAttributes, Text: "62;4;22"}, used: 11},
		{in: "\x1b[6;20;10t", want: Event{Kind: EventCellSize, Text: "20;10"}, used: 10},
		{in: "ü"[:1]},
		{in: "ü", want: key("ü"), used: 2},
		{in: "\x03", want: key("ctrl-c"), used: 1},
		// A valid U+FFFD is a key like any other character.
		{in: "\xef\xbf\xbd", want: key("\ufffd"), used: 3},
		// Malformed bytes are not keys: one event for the whole run.
		{in: "\xffa", want: Event{Kind: EventInvalid}, used: 1},
		{in: "\xff\xfe\x80a", want: Event{Kind: EventInvalid}, used: 3},
		{in: "\xc3a", want: Event{Kind: EventInvalid}, used: 1},
		// NUL and C1 controls are not text and no key: invalid input, so a
		// prompt knows something typed was dropped.
		{in: "\x00a", want: Event{Kind: EventInvalid}, used: 1},
		{in: "\u0085a", want: Event{Kind: EventInvalid}, used: 2},
		{in: "\u009b", want: Event{Kind: EventInvalid}, used: 2},
		{in: "\u00a0", want: key("\u00a0"), used: 2},
		// A split character waits for the rest, then counts as malformed.
		{in: "\xc3"},
		{in: "\xc3", expired: true, want: Event{Kind: EventInvalid}, used: 1},
	} {
		event, used := decode([]byte(tt.in), tt.expired)
		if event != tt.want || used != tt.used {
			t.Errorf("decode(%q, %v) = (%+v, %d), want (%+v, %d)", tt.in, tt.expired, event, used, tt.want, tt.used)
		}
	}
}

func TestReadPasteAcrossReads(t *testing.T) {
	tm := Term{pasting: true, input: []byte("commands qx\n\x1b[20")}
	if event := tm.readPaste(); event.Kind != 0 || string(tm.input) != "\x1b[20" {
		t.Fatalf("partial paste yielded %+v with %q buffered", event, tm.input)
	}
	tm.input = append(tm.input, []byte("1~j")...)
	want := Event{Kind: EventPaste, Text: "commands qx\n"}
	if event := tm.readPaste(); event != want || tm.pasting || string(tm.input) != "j" {
		t.Fatalf("finished paste yielded %+v with %q buffered", event, tm.input)
	}
}

func TestLargePaste(t *testing.T) {
	text := strings.Repeat("a", 70<<10)
	tm := Term{pasting: true, input: []byte(text + "\x1b[201~j")}
	event := tm.readPaste()
	if event.Kind != EventPaste || event.Text != text[:64<<10] || !event.Lossy || string(tm.input) != "j" {
		t.Fatalf("oversized paste yielded kind %v, length %d, lossy %v, suffix %q", event.Kind, len(event.Text), event.Lossy, tm.input)
	}
}

// A paste keeps a valid U+FFFD and marks one with malformed bytes as lossy.
func TestPasteEncoding(t *testing.T) {
	for _, c := range []struct {
		in, want string
		lossy    bool
	}{
		{"x\ufffdy", "x\ufffdy", false},
		{"x\xffy", "xy", true},
		{"\xc3", "", true}, // cut off at the closer
		{"ok", "ok", false},
	} {
		tm := Term{pasting: true, input: []byte(c.in + "\x1b[201~")}
		event := tm.readPaste()
		if event.Kind != EventPaste || event.Text != c.want || event.Lossy != c.lossy {
			t.Errorf("paste %q = %+v, want text %q, lossy %v", c.in, event, c.want, c.lossy)
		}
	}
}
