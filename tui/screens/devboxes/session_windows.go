package devboxes

import (
	"bufio"
	"context"
	"os/exec"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

// Windows has no Unix PTY. Use the form's project and review confirmation,
// and keep both output streams in the same live panel.
type session struct {
	ctx     context.Context
	cmd     *exec.Cmd
	scanner *bufio.Scanner
	lines   []string
}

func startSession(cmd *exec.Cmd, ctx context.Context, _ int) tea.Cmd {
	return func() tea.Msg {
		out, err := cmd.StdoutPipe()
		if err != nil {
			return finished{err: err}
		}
		cmd.Stderr = cmd.Stdout
		if err = cmd.Start(); err != nil {
			return finished{err: err}
		}
		scanner := bufio.NewScanner(out)
		scanner.Buffer(nil, 1024*1024)
		return &session{ctx: ctx, cmd: cmd, scanner: scanner}
	}
}

func (s *session) input(string) {}

func (s *session) read() tea.Msg {
	if s.scanner.Scan() {
		s.lines = append(s.lines, ansi.Strip(s.scanner.Text()))
		if len(s.lines) > 500 {
			s.lines = s.lines[1:]
		}
		return progress(strings.Join(s.lines, "\n"))
	}
	if s.scanner.Err() != nil {
		_ = s.cmd.Process.Kill()
	}
	err := s.cmd.Wait()
	if s.scanner.Err() != nil {
		err = s.scanner.Err()
	}
	if s.ctx.Err() != nil {
		err = s.ctx.Err()
	}
	return finished{strings.Join(s.lines, "\n"), err}
}
