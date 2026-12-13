package term

import (
	"strconv"
	"strings"
)

// Select SGR encoding (1006) before enabling any-event tracking (1003).
// Stop tracking before reverting to the terminal's default encoding.
// Stop, Suspend and Run turn reporting off while another program has
// the terminal and restore the saved setting on return.
const (
	mouseOn  = "\x1b[?1006h\x1b[?1003h"
	mouseOff = "\x1b[?1003l\x1b[?1006l"
)

// Mouse enables or disables mouse reports. The default is off.
// The setting survives Stop, Suspend and Run. Reporting is off while
// another program has the terminal. Changes made during a handoff take
// effect when the session resumes.
func (t *Term) Mouse(on bool) error {
	t.mouseEnabled = on
	if t.old == nil {
		return nil
	}
	if on {
		return t.write(mouseOn)
	}
	return t.write(mouseOff)
}

const (
	mouseButtonMask = 3
	mouseShift      = 4
	mouseAlt        = 8
	mouseCtrl       = 16
	mouseMotion     = 32
	mouseWheel      = 64
)

// mouseEvent decodes the part after CSI < in an SGR mouse report.
// The three fields are the button code, one-based column and one-based row.
func mouseEvent(report string) Event {
	if len(report) == 0 {
		return Event{}
	}
	final := report[len(report)-1]
	if final != 'M' && final != 'm' {
		return Event{}
	}

	fields := strings.Split(report[:len(report)-1], ";")
	if len(fields) != 3 {
		return Event{}
	}

	// Only the low seven bits encode supported buttons and modifiers.
	b, err := strconv.ParseUint(fields[0], 10, 7)
	if err != nil {
		return Event{}
	}
	x, y := mouseCoordinate(fields[1]), mouseCoordinate(fields[2])
	if x == 0 || y == 0 {
		return Event{}
	}

	name := mouseAction(b, final == 'm')
	if name == "" {
		return Event{}
	}
	if b&mouseShift != 0 {
		name = "shift-" + name
	}
	if b&mouseAlt != 0 {
		name = "alt-" + name
	}
	if b&mouseCtrl != 0 {
		name = "ctrl-" + name
	}
	return Event{Kind: EventMouse, Text: name, X: x - 1, Y: y - 1}
}

// mouseCoordinate returns a positive one-based coordinate or zero for
// an invalid field. Reserve the sign bit so the value fits in an int.
func mouseCoordinate(field string) int {
	n, err := strconv.ParseUint(field, 10, strconv.IntSize-1)
	if err != nil {
		return 0
	}
	return int(n)
}

// mouseAction returns an empty name for an invalid combination of flags.
func mouseAction(code uint64, release bool) string {
	button := code & mouseButtonMask
	flags := code & (mouseMotion | mouseWheel)
	if release && flags != 0 {
		return ""
	}

	switch flags {
	case 0:
		// Button 3 means no button, so it cannot be pressed or released.
		if release {
			return [...]string{"release-left", "release-middle", "release-right", ""}[button]
		}
		return [...]string{"left", "middle", "right", ""}[button]
	case mouseMotion:
		return [...]string{"drag-left", "drag-middle", "drag-right", "move"}[button]
	case mouseWheel:
		return [...]string{"wheel-up", "wheel-down", "wheel-left", "wheel-right"}[button]
	default:
		return "" // motion and wheel cannot both be set
	}
}
