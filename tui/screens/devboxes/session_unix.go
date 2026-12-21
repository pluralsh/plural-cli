//go:build !windows

package devboxes

import (
	"bufio"
	"context"
	"os"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/creack/pty"
	"github.com/hinshun/vt10x"
)

// A private controlling terminal keeps sudo and survey interactive without
// releasing Bubble Tea's screen. The virtual terminal answers cursor queries
// and applies redraws before any text reaches the panel.
type session struct {
	ctx      context.Context
	cmd      *exec.Cmd
	tty      *os.File
	reader   *bufio.Reader
	terminal vt10x.Terminal
}

func startSession(cmd *exec.Cmd, ctx context.Context, width int) tea.Cmd {
	return func() tea.Msg {
		const rows = 500 // bounded scrollback, like Up
		cols := min(max(width, 40), 512)
		tty, err := pty.StartWithSize(cmd, &pty.Winsize{Rows: rows, Cols: uint16(cols)})
		if err != nil {
			return finished{err: err}
		}
		return &session{ctx: ctx, cmd: cmd, tty: tty, reader: bufio.NewReader(tty),
			terminal: vt10x.New(vt10x.WithSize(cols, rows), vt10x.WithWriter(tty))}
	}
}

// One outstanding read at a time preserves the final output before Wait.
func (s *session) read() tea.Msg {
	err := s.terminal.Parse(s.reader)
	lines := strings.Split(strings.TrimRight(s.terminal.String(), " \n"), "\n")
	for i := range lines {
		lines[i] = strings.TrimRight(lines[i], " ")
	}
	output := strings.Join(lines, "\n")
	if err == nil {
		return progress(output)
	}
	// A closed PTY returns EOF on macOS and EIO on Linux.
	_ = s.tty.Close()
	err = s.cmd.Wait()
	if s.ctx.Err() != nil {
		err = s.ctx.Err()
	}
	return finished{output, err}
}

func (s *session) input(text string) {
	if len(text) > 0 && len(text) <= 4096 {
		_, _ = s.tty.WriteString(text)
	}
}
