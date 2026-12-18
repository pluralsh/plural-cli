package page

import (
	"fmt"

	tea "charm.land/bubbletea/v2"
)

// Window returns a slice range that keeps the selected item visible.
// Count and size are measured in whole items, even for multi-line rows.
func Window(cursor, count, size int) (start, end int) {
	size = min(count, max(1, size))
	start = min(max(0, cursor-size/2), count-size)
	return start, start + size
}

// Scroll moves within a list without wrapping past an endpoint.
func Scroll(cursor, count, delta int) int {
	return max(0, min(cursor+delta, count-1))
}

func WheelDelta(msg tea.MouseWheelMsg) int {
	switch msg.Button {
	case tea.MouseWheelUp:
		return -1
	case tea.MouseWheelDown:
		return 1
	default:
		return 0
	}
}

// Pager stores the cursor preceding each page, with nil for the first page.
type Pager struct {
	cursors []string
}

func (p Pager) After() *string {
	if len(p.cursors) == 0 {
		return nil
	}
	after := p.cursors[len(p.cursors)-1]
	return &after
}

func (p *Pager) Move(key string, hasNext bool, end string) bool {
	switch key {
	case "n", "pgdown":
		if !hasNext || end == "" {
			return false
		}
		p.cursors = append(p.cursors, end)
	case "p", "pgup":
		if len(p.cursors) == 0 {
			return false
		}
		p.cursors = p.cursors[:len(p.cursors)-1]
	default:
		return false
	}
	return true
}

func (p Pager) Footer(hasNext bool) string {
	if len(p.cursors) == 0 && !hasNext {
		return ""
	}
	label := fmt.Sprintf("Page %d", len(p.cursors)+1)
	if len(p.cursors) > 0 {
		label += "  ·  p previous"
	}
	if hasNext {
		label += "  ·  n next"
	}
	return label
}
