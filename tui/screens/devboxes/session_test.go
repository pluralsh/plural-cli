//go:build !windows

package devboxes

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/AlecAivazis/survey/v2"
	"golang.org/x/term"
)

func TestPromptHelper(t *testing.T) {
	if os.Getenv("DEVBOX_PROMPT_TEST") != "1" {
		return
	}
	fmt.Println("Checking device")
	var project string
	if err := survey.AskOne(&survey.Select{Message: "Project?", Options: []string{"first", "second"}}, &project); err != nil {
		t.Fatal(err)
	}
	fmt.Printf("Chosen %s\n", project)
	fmt.Print("Password? ")
	pwd, err := term.ReadPassword(int(os.Stdin.Fd()))
	if err != nil || string(pwd) != "secret" {
		t.Fatal("missing password")
	}
	fmt.Fprintln(os.Stderr, "\nrunner failed")
	os.Exit(3)
}

func TestInteractiveRun(t *testing.T) {
	m := deviceModel(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPromptHelper$")
	cmd.Env = append(os.Environ(), "DEVBOX_PROMPT_TEST=1")
	m.mode, m.follow, m.cancel = running, true, cancel
	next := startSession(cmd, ctx, 72)
	selected, submitted, answered := false, false, false
	for next != nil {
		m, next = m.Update(next())
		if strings.Contains(m.output, "secret") {
			t.Fatal("password was echoed")
		}
		switch {
		case !selected && strings.Contains(m.output, "second"):
			selected = true
			m = press(m, tea.KeyDown)
		case selected && !submitted && strings.Contains(m.output, "> second"):
			submitted = true
			m = press(m, tea.KeyEnter)
		case !answered && strings.Contains(m.output, "Password?"):
			answered = true
			m, _ = m.Update(tea.PasteMsg{Content: "secret"})
			m = press(m, tea.KeyEnter)
		}
	}
	if !answered || m.mode != result || m.err == nil || !strings.Contains(m.output, "Chosen second") || !strings.Contains(m.View(80, 24), "runner failed") {
		t.Fatal(m.View(80, 24))
	}
}

func TestLiveScrollAndCancel(t *testing.T) {
	m := deviceModel(t, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 8*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestPromptHelper$")
	cmd.Env = append(os.Environ(), "DEVBOX_PROMPT_TEST=1")
	m.mode, m.follow, m.cancel = running, true, cancel
	m, next := m.Update(startSession(cmd, ctx, 72)())
	if !m.Busy() {
		t.Fatal(m.err)
	}
	m, _ = m.Update(progress(strings.Repeat("before\n", 45) + "latest"))
	if !strings.Contains(m.View(80, 24), "latest") {
		t.Fatal("missing live tail")
	}
	m = press(m, tea.KeyPgUp)
	m, _ = m.Update(progress(m.output + "\nnewest"))
	if strings.Contains(m.View(80, 24), "newest") {
		t.Fatal("scroll jumped")
	}
	m = press(m, tea.KeyEnd)
	if !strings.Contains(m.View(80, 24), "newest") {
		t.Fatal("did not resume following")
	}
	m, _ = m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	for next != nil {
		m, next = m.Update(next())
	}
	if m.Busy() || ctx.Err() != context.Canceled || !strings.Contains(m.View(80, 24), "context canceled") {
		t.Fatal(m.View(80, 24))
	}
}
