package client

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Hardware acceleration (Qualcomm ECM / NSS / SFE, e.g. Linksys MBE70).
//
// Once a connection is set up, ECM moves its packets to the hardware (or
// the shortcut forwarding engine): they no longer pass the Linux firewall
// or routing. A new connection always passes the firewall first, so the
// kill switch still blocks it, and traffic into kmvpn0 (a TUN handled by
// kmvpn itself) is never accelerated. But a LAN connection that went out
// through the WAN and was accelerated keeps going out there when kmvpn
// starts, the tunnel comes up, the mode changes or new networks join the
// mainland list, until it ends. So at each of these moments every
// accelerated connection is "defuncted": its next packets go through the
// normal path again, where the routes and the kill switch decide; the
// connections allowed to go direct are accelerated again (DECISIONS D4h).
//
// accel_off (UCI, default off) stops the acceleration completely while
// kmvpn runs, for those who want no window at all.
var (
	ecmModule = "/sys/module/ecm"
	ecmDebug  = "/sys/kernel/debug/ecm"
)

func ecmPresent() bool {
	_, err := os.Stat(ecmModule)
	return err == nil
}

func writeKnob(path, v string) error {
	return os.WriteFile(path, []byte(v+"\n"), 0o644)
}

// flushAccel defuncts the accelerated connections. Without ECM's debugfs
// knob, the masqueraded (LAN -> WAN) conntrack entries are deleted instead:
// ECM drops a connection whose conntrack entry goes, but those connections
// then have to start over. If both fail the LuCI page says so.
func (c *Client) flushAccel(why string) {
	if !ecmPresent() {
		return
	}
	err := writeKnob(filepath.Join(ecmDebug, "ecm_db", "defunct_all"), "1")
	if err == nil {
		log.Printf("hardware acceleration flushed (%s)", why)
		c.setAccelError("")
		return
	}
	out, cerr := exec.Command("conntrack", "-D", "--src-nat").CombinedOutput()
	if cerr == nil || strings.Contains(string(out), "flow entries have been deleted") {
		log.Printf("hardware acceleration: %v; deleted the masqueraded connections instead (%s)", err, why)
		c.setAccelError("")
		return
	}
	msg := err.Error() + "; conntrack: " + strings.TrimSpace(string(out))
	if cerr != nil && len(out) == 0 {
		msg = err.Error() + "; conntrack: " + cerr.Error()
	}
	log.Printf("hardware acceleration NOT flushed (%s): %s", why, msg)
	c.setAccelError(msg)
}

func (c *Client) setAccelError(msg string) {
	if c.status == nil {
		return
	}
	c.status.update(func(s *Status) { s.AccelError = msg })
}

func accelStoppedMarker(cfg *Config) string { return filepath.Join(cfg.StateDir, "accel-stopped") }

// setAccel (takeOver): stops the acceleration if accel_off is set, gives it
// back if an earlier kmvpn stopped it and the option is now off, and
// flushes it either way (connections from before kmvpn started).
func (c *Client) setAccel() {
	if !ecmPresent() {
		return
	}
	if c.cfg.AccelOff {
		var err error
		for _, f := range []string{"front_end_ipv4_stop", "front_end_ipv6_stop"} {
			if e := writeKnob(filepath.Join(ecmDebug, f), "1"); e != nil && err == nil {
				err = e
			}
		}
		_ = os.WriteFile(accelStoppedMarker(c.cfg), nil, 0o644) // also after a partial stop
		if err != nil {
			log.Printf("hardware acceleration NOT stopped: %v", err)
			c.status.update(func(s *Status) { s.AccelOff, s.AccelError = false, "stop: "+err.Error() })
		} else {
			log.Printf("hardware acceleration stopped while kmvpn runs (accel_off)")
			c.status.update(func(s *Status) { s.AccelOff = true })
		}
	} else {
		restoreAccel(c.cfg)
	}
	c.flushAccel("kmvpn started")
}

// restoreAccel turns the acceleration back on if kmvpn stopped it.
func restoreAccel(cfg *Config) {
	m := accelStoppedMarker(cfg)
	if _, err := os.Stat(m); err != nil {
		return
	}
	for _, f := range []string{"front_end_ipv4_stop", "front_end_ipv6_stop"} {
		if err := writeKnob(filepath.Join(ecmDebug, f), "0"); err != nil {
			log.Printf("hardware acceleration: %s not reset: %v", f, err)
		}
	}
	_ = os.Remove(m)
	log.Printf("hardware acceleration back on")
}
