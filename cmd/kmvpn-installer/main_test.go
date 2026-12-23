package main

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/crypto/ssh"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const settingsDoc = `{"format":"kmvpn-settings","version":1,"secrets_included":true,"settings":{"vpn":{"enabled":true,"account":"12345","password":"pw"},"update":{"token":"feed-tok"}}}`

func TestLoadConfig(t *testing.T) {
	c, err := loadConfig(writeConfig(t, `{"router":"192.168.1.1","settings":`+settingsDoc+`}`))
	if err != nil {
		t.Fatal(err)
	}
	if c.SSHPort != 22 || c.FeedToken != "feed-tok" {
		t.Fatalf("defaults/token fallback: %+v", c)
	}
	for name, body := range map[string]string{
		"unknown field": `{"router":"192.168.1.1","bogus":1,"settings":` + settingsDoc + `}`,
		"no router":     `{"settings":` + settingsDoc + `}`,
		"bad port":      `{"router":"192.168.1.1","ssh_port":70000,"feed_token":"t","settings":` + settingsDoc + `}`,
		"no settings":   `{"router":"192.168.1.1","feed_token":"t"}`,
		"no token":      `{"router":"192.168.1.1","settings":{"format":"kmvpn-settings","version":1,"secrets_included":false,"settings":{}}}`,
	} {
		if _, err := loadConfig(writeConfig(t, body)); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

func TestFeedArch(t *testing.T) {
	for distrib, want := range map[string]string{
		"mipsel_24kc": "mipsel", "mips_24kc": "mips", "aarch64_cortex-a53": "aarch64",
		"x86_64": "x86_64", "i386_pentium4": "i386", "arm_cortex-a7_neon-vfpv4": "armv7",
		"arm_arm926ej-s": "armv5",
	} {
		if got, err := feedArch(distrib); err != nil || got != want {
			t.Errorf("%s: %q %v, want %q", distrib, got, err, want)
		}
	}
	for _, distrib := range []string{"arm_fa526", "riscv64", ""} {
		if _, err := feedArch(distrib); err == nil {
			t.Errorf("%s: accepted", distrib)
		}
	}
}

func TestSameVersion(t *testing.T) {
	for _, pair := range [][2]string{
		{"0.3.8", "0.3.8"}, {"0.3.8-5-gabc123", "0.3.8_p5-r0"}, {"0.3.8-5-gabc123", "0.3.8-5"},
	} {
		if !sameVersion(pair[0], pair[1]) {
			t.Errorf("%q vs %q: not same", pair[0], pair[1])
		}
	}
	for _, pair := range [][2]string{
		{"0.3.8", "0.3.9"}, {"", "0.3.8"}, {"dev", "0.3.8"}, {"0.3.8", "0.3.8-1-gabc123"},
	} {
		if sameVersion(pair[0], pair[1]) {
			t.Errorf("%q vs %q: same", pair[0], pair[1])
		}
	}
}

func TestHostKeys(t *testing.T) {
	_, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := ssh.NewSignerFromKey(priv)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "known-hosts")
	cb := (&hostKeys{path}).callback("192.168.1.1:22")
	if err := cb("", nil, signer.PublicKey()); err != nil {
		t.Fatalf("first sight: %v", err)
	}
	if err := cb("", nil, signer.PublicKey()); err != nil {
		t.Fatalf("second sight: %v", err)
	}
	_, priv2, _ := ed25519.GenerateKey(rand.Reader)
	signer2, _ := ssh.NewSignerFromKey(priv2)
	if err := cb("", nil, signer2.PublicKey()); err == nil {
		t.Fatal("changed host key accepted")
	}
}

// fakeRemote answers the fixed commands the installer sends.
type fakeRemote struct {
	runs    []string
	uploads map[string][]byte
	status  string
}

func (f *fakeRemote) run(cmd string, stdin []byte) (string, error) {
	f.runs = append(f.runs, cmd)
	switch {
	case strings.Contains(cmd, "mktemp"):
		return "/tmp/kmvpn-installer.AbC123\n", nil
	case cmd == "sh -s":
		return "distrib=aarch64_cortex-a53\npm=apk\nui=0.3.8-r0\ncurrent=0.3.8\n", nil
	case strings.Contains(cmd, "settings import"):
		return `{"ok":true}` + "\n", nil
	case strings.Contains(cmd, "kmvpn status"):
		return f.status, nil
	case strings.Contains(cmd, "rm -rf"):
		return "", nil
	}
	return "", errors.New("unexpected command: " + cmd)
}

func (f *fakeRemote) upload(path string, data []byte, mode os.FileMode) error {
	if f.uploads == nil {
		f.uploads = map[string][]byte{}
	}
	f.uploads[path] = data
	return nil
}

func TestDetectAndApply(t *testing.T) {
	f := &fakeRemote{status: `{"state":"connected","server":"hk1","fw_backend":"nft"}`}
	info, err := detect(f)
	if err != nil {
		t.Fatal(err)
	}
	if info.arch != "aarch64" || info.pm != "apk" || info.current != "0.3.8" {
		t.Fatalf("info: %+v", info)
	}
	c := &config{Settings: []byte(settingsDoc)}
	var out bytes.Buffer
	if err := applySettings(f, c, &out); err != nil {
		t.Fatal(err)
	}
	if got := string(f.uploads["/tmp/kmvpn-installer.AbC123/settings.json"]); got != settingsDoc {
		t.Fatalf("settings uploaded changed: %s", got)
	}
	if err := reportStatus(f, &out); err != nil {
		t.Fatal(err)
	}
	f.status = `{"state":"error","message":"帳號錯誤"}`
	if err := reportStatus(f, &out); err == nil {
		t.Fatal("error state accepted")
	}
}
