package client

import (
	"errors"
	"strings"

	"github.com/p84183/km-openwrt/internal/api"
)

// ErrModeChanged: the line picked from the fresh list needs another mode
// than the one this run was set up with (routes, DNS, kill switch). The
// caller loads the config again and starts over.
var ErrModeChanged = errors.New("line changed, starting over with the right mode")

// pickLine returns the line kmvpn uses: the configured one, else the line of
// the configured server, else the first line.
func (c *Config) pickLine(lines []api.Line) *api.Line {
	if c.LineID != 0 {
		for i := range lines {
			if lines[i].LineID == c.LineID {
				return &lines[i]
			}
		}
		return nil
	}
	if c.ServerID != 0 {
		for i := range lines {
			for _, s := range lines[i].Servers {
				if s.LineServerID == c.ServerID {
					return &lines[i]
				}
			}
		}
	}
	if len(lines) == 0 {
		return nil
	}
	return &lines[0]
}

// modeFor is the app's rule (BaseFragment.startVpnConnectService): smart
// mode only splits on a mainland line, on any other line everything goes
// through the VPN. An unknown line keeps the chosen mode.
func modeFor(mode string, l *api.Line) string {
	if mode == "smart" && l != nil && !strings.EqualFold(l.LineImage, "CN") {
		return "global"
	}
	return mode
}

// resolveMode sets Mode to the one that takes effect on the chosen line.
func (c *Config) resolveMode() {
	c.ChosenMode = c.Mode
	if c.Mode != "smart" {
		return
	}
	lines, err := SavedLines(c)
	if err != nil {
		return // no list at all: keep the setting (no log here: "kmvpn rules" prints to stdout)
	}
	c.Mode = modeFor(c.Mode, c.pickLine(lines))
}
