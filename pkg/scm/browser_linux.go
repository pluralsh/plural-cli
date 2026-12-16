package scm

import (
	"context"
	"os"
	"time"

	"github.com/cli/browser"
	"github.com/godbus/dbus/v5"
	"golang.org/x/sys/unix"
)

func openGitHubURL(link string) error {
	// A confined terminal can prevent a Snap browser from starting even
	// when xdg-open reports success. Let the desktop open its default browser.
	if link == githubDeviceURL && os.Getenv("DBUS_SESSION_BUS_ADDRESS") != "" {
		if restricted, err := unix.PrctlRetInt(unix.PR_GET_NO_NEW_PRIVS, 0, 0, 0, 0); err == nil && restricted == 1 {
			if err := openDevicePortal(link); err == nil {
				return nil
			}
		}
	}
	return browser.OpenURL(link)
}

func openDevicePortal(link string) error {
	bus, err := dbus.SessionBus()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	portal := bus.Object("org.freedesktop.portal.Desktop", "/org/freedesktop/portal/desktop")
	return portal.CallWithContext(ctx, "org.freedesktop.portal.OpenURI.OpenURI", 0, "", link, map[string]dbus.Variant{}).Err
}
