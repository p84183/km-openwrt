package client

import (
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

// Firewall backends (DECISIONS D4h).
//
// The guard (kill switch, LAN DNS redirect, IPv6 block) and the NTP bypass
// are loaded with nftables where the kernel can run them. Some vendor
// kernels can't: the Linksys MBE70 (OpenWrt 19.07, kernel 5.4) has nft
// 0.9.2 but no nftables sets (CONFIG_NF_TABLES_SET) and no nft nat chain
// (nft_chain_nat), so every one of these rules fails there, while iptables
// with ipset works. kmvpn checks once at start which one to use, for the
// whole run and all features (mixing both would double the ways to fail).
type firewall interface {
	name() string
	// guardApply installs o, replacing what was there; with nothing
	// enabled in o it removes the guard.
	guardApply(o guardOptions) error
	guardRemove()
	ntpApply(wanDev, tunDev string) error
	ntpRemove()
}

const (
	fwAuto     = "auto"
	fwNft      = "nft"
	fwIptables = "iptables"
)

// nftProbe uses what the guard and the NTP bypass need from the kernel
// beyond plain filter rules: an anonymous set and a nat chain. "nft -c"
// only checks it (in the kernel too), nothing is left behind.
const nftProbe = `table ip kmvpn_probe {
	chain f {
		type filter hook forward priority 0; policy accept;
		iifname != { "lo" } ip daddr != { 10.0.0.0/8, 192.168.0.0/16 } return
	}
	chain n {
		type nat hook postrouting priority 100; policy accept;
	}
}
`

var lookPath = exec.LookPath

// chooseFirewall picks the backend; want is the UCI option fw_backend
// ("auto", "nft" or "iptables"). why says how it was chosen (logged).
func chooseFirewall(want string) (fw firewall, why string) {
	switch want {
	case fwNft:
		return nftFirewall{}, "fw_backend nft"
	case fwIptables:
		return newIptFirewall(), "fw_backend iptables"
	}
	if _, err := lookPath("nft"); err != nil {
		why = "nft not installed"
	} else if err := nftRun(nftProbe, "-c"); err != nil {
		why = "nftables probe failed (" + err.Error() + ")"
	} else {
		return nftFirewall{}, "nftables probe ok"
	}
	if _, err := lookPath("iptables-restore"); err != nil {
		return nftFirewall{}, why + ", iptables-restore not installed either"
	}
	return newIptFirewall(), why
}

// otherFirewall is the backend not chosen: its leftovers (an older kmvpn,
// a crashed run, a changed fw_backend) are removed after the chosen one is
// armed. Nil when its tools are not installed.
func otherFirewall(fw firewall) firewall {
	if fw.name() == fwNft {
		if _, err := lookPath("iptables-save"); err != nil {
			return nil
		}
		return newIptFirewall()
	}
	if _, err := lookPath("nft"); err != nil {
		return nil
	}
	return nftFirewall{}
}

// firewall is the backend in use; nftables until takeOver has chosen.
func (c *Client) firewall() firewall {
	if c.fw == nil {
		return nftFirewall{}
	}
	return c.fw
}

// chooseFirewall picks the backend for this run and records it for
// "kmvpn fw-restore" (the fw3 include).
func (c *Client) chooseFirewall() {
	fw, why := chooseFirewall(c.cfg.FWBackend)
	c.fw = fw
	log.Printf("firewall: %s (%s)", fw.name(), why)
	_ = os.MkdirAll(c.cfg.StateDir, 0o755)
	_ = os.WriteFile(c.fwBackendFile(), []byte(fw.name()+"\n"), 0o644)
	c.status.update(func(s *Status) { s.FWBackend = fw.name() })
}

func (c *Client) fwBackendFile() string { return filepath.Join(c.cfg.StateDir, "fw-backend") }

// removeOtherFirewall removes the other backend's rules once the chosen one
// is in place: both at once only block more, never less.
func (c *Client) removeOtherFirewall() {
	if o := otherFirewall(c.firewall()); o != nil {
		o.guardRemove()
		o.ntpRemove()
	}
}

// ---- nftables ---------------------------------------------------------------

type nftFirewall struct{}

func (nftFirewall) name() string { return fwNft }

func (f nftFirewall) guardApply(o guardOptions) error {
	if !o.any() {
		f.guardRemove()
		return nil
	}
	return nft(guardRuleset(o))
}

func (nftFirewall) guardRemove() {
	_ = nft(fmt.Sprintf("table ip %[1]s\ndelete table ip %[1]s\ntable ip6 %[2]s\ndelete table ip6 %[2]s\n", guardNftTable, guard6NftTable))
}

func (nftFirewall) ntpApply(wanDev, tunDev string) error { return nft(ntpRuleset(wanDev, tunDev)) }

func (nftFirewall) ntpRemove() {
	_ = nft(fmt.Sprintf("table ip %[1]s\ndelete table ip %[1]s\n", ntpNftTable))
}

// nft loads an nftables script in one transaction.
func nft(script string) error { return nftRun(script) }

// nftRun runs nft on script with extra flags ("-c": check only).
//
// The script goes through a temporary file, not stdin: "nft -f -" opens
// /dev/stdin, which OpenWrt 19.07 does not have (nft 0.9.2 then fails with
// "Could not open file "/dev/stdin"" and no rule is loaded, DECISIONS D4g).
// /tmp is RAM on OpenWrt.
func nftRun(script string, flags ...string) error {
	f, err := os.CreateTemp("", "kmvpn-*.nft")
	if err != nil {
		return fmt.Errorf("nft: %v", err)
	}
	defer os.Remove(f.Name())
	_, err = f.WriteString(script)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("nft: %v", err)
	}
	args := append(append([]string{}, flags...), "-f", f.Name())
	if out, err := exec.Command("nft", args...).CombinedOutput(); err != nil {
		return fmt.Errorf("nft: %v %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ---- fw3 include ------------------------------------------------------------

// SignalFirewallRestore is "kmvpn fw-restore", run by the fw3 include
// (/usr/share/kmvpn/firewall.include) after fw3 has rebuilt the firewall:
// it asks the running kmvpn (SIGUSR1) to put its iptables rules back. Does
// nothing unless a kmvpn using the iptables backend is running.
func SignalFirewallRestore(cfg *Config) error {
	c := &Client{cfg: cfg}
	b, err := os.ReadFile(c.fwBackendFile())
	if err != nil || strings.TrimSpace(string(b)) != fwIptables {
		return nil
	}
	b, err = os.ReadFile(c.ownerFile())
	if err != nil {
		return nil
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 1 {
		return nil
	}
	// a stale pid file must not signal another program (the default
	// action of SIGUSR1 is to terminate)
	comm, err := os.ReadFile(fmt.Sprintf("/proc/%d/comm", pid))
	if err != nil || strings.TrimSpace(string(comm)) != "kmvpn" {
		return nil
	}
	return syscall.Kill(pid, syscall.SIGUSR1)
}
