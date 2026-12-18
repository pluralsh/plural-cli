package devboxes

import (
	"strings"

	tea "charm.land/bubbletea/v2"
)

type progress string

func (m Model) updateRun(msg tea.Msg) (Model, tea.Cmd) {
	switch v := msg.(type) {
	case *session:
		m.session = v
		return m, v.read
	case progress:
		m.output = string(v)
		if m.follow {
			m.scroll(len(m.output))
		}
		return m, m.session.read
	case tea.KeyPressMsg:
		switch v.Keystroke() {
		case "ctrl+c":
			m.cancelling = true
			m.cancel()
		case "pgup":
			m.follow = false
			m.scroll(-max(1, m.height-8))
		case "pgdown":
			m.scroll(max(1, m.height-8))
		case "end":
			m.follow = true
			m.scroll(len(m.output))
		default:
			if m.session != nil && !m.cancelling {
				m.follow = true
				m.session.input(promptKey(v))
			}
		}
	case tea.PasteMsg:
		if m.session != nil && !m.cancelling && !strings.ContainsAny(v.Content, "\r\n\x1b") {
			m.session.input(v.Content)
		}
	}
	return m, nil
}

func promptKey(k tea.KeyPressMsg) string {
	switch k.Code {
	case tea.KeyEnter:
		return "\r"
	case tea.KeyBackspace:
		return "\x7f"
	case tea.KeyEsc:
		return "\x1b"
	case tea.KeyTab:
		return "\t"
	case tea.KeyUp:
		return "\x1b[A"
	case tea.KeyDown:
		return "\x1b[B"
	case tea.KeyRight:
		return "\x1b[C"
	case tea.KeyLeft:
		return "\x1b[D"
	}
	return k.Text
}
