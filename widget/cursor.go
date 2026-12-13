package widget

// Cursor tracks selection and scrolling in a list. Index and Offset are
// zero-based. The zero value starts at the first item.
type Cursor struct {
	Index  int
	Offset int
}

// Move applies lf-style list navigation and reports whether it handled key.
// height is the number of visible rows. Page keys move by half that height.
func (c *Cursor) Move(key string, count, height int) bool {
	switch key {
	case "j", "down":
		c.Index++
	case "k", "up":
		c.Index--
	case "g", "home":
		c.Index = 0
	case "G", "end":
		c.Index = max(count-1, 0)
	case "ctrl-d", "pgdn":
		c.Index += max(height/2, 1)
	case "ctrl-u", "pgup":
		c.Index -= max(height/2, 1)
	default:
		return false
	}
	c.Visible(count, height)
	return true
}

// Visible clamps the cursor after changes to the list or viewport. It
// returns the half-open range of visible item indices.
func (c *Cursor) Visible(count, height int) (start, end int) {
	if count <= 0 {
		*c = Cursor{}
		return 0, 0
	}
	c.Index = min(max(c.Index, 0), count-1)
	rows := min(max(height, 1), count)
	c.Offset = max(c.Offset, c.Index-rows+1)
	c.Offset = min(c.Offset, c.Index, count-rows)
	c.Offset = max(c.Offset, 0)
	return c.Offset, c.Offset + min(max(height, 0), rows)
}
