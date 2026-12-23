package api

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestGenerateDomain(t *testing.T) {
	if k := MonthlyKey(2026, 3, 1); k != "km2026y-03m-01" {
		t.Fatalf("key=%s", k)
	}
	d := GenerateDomain("km2026y-03m-01")
	if !regexp.MustCompile(`^https://\d{3}\.[0-9a-f]{16}\.xyz$`).MatchString(d) {
		t.Fatalf("domain=%s", d)
	}
}

func TestDomainsOrder(t *testing.T) {
	now := time.Date(2026, 10, 21, 0, 0, 0, 0, time.UTC)
	if ds := New("", false, 2, "zh_tw", "1.9").Domains(now); len(ds) != 1 || ds[0] != BaseDomain {
		t.Fatalf("default domains=%v", ds)
	}
	if ds := New("https://example.com/", false, 2, "zh_tw", "1.9").Domains(now); len(ds) != 1 || ds[0] != "https://example.com" {
		t.Fatalf("custom domains=%v", ds)
	}
	ds := New("https://example.com/", true, 2, "zh_tw", "1.9").Domains(now)
	if len(ds) != 4 || ds[0] != "https://example.com" || ds[3] != BaseDomain {
		t.Fatalf("fallback domains=%v", ds)
	}
	if ds := New("", true, 2, "zh_tw", "1.9").Domains(now); len(ds) != 3 || ds[0] != BaseDomain || ds[2] == BaseDomain {
		t.Fatalf("default fallback domains=%v", ds)
	}
}

func TestCheckAvailable(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if r.URL.Path != "/Member/CheckAvailable" || q.Get("Account") != "123" || q.Get("Token") != "tk" || q.Get("Ajax") != "1" || q.Get("LineServerId") != "" {
			w.WriteHeader(400)
			return
		}
		fmt.Fprint(w, `{"Status":1,"Msg":"","Data":{"Code":3,"Value":0,"MemberIP":"1.2.3.4","Timeout":800,"TryTimes":2,"ServerPriority":0,
			"Servers":[{"LineServerId":9,"ServerIP":"5.6.7.8","UdpPort":1000,"TcpPort":1001,"ProtocolPriority":"udp, tcp"}]}}`)
	}))
	defer srv.Close()
	c := New(srv.URL, false, 2, "zh_tw", "1.9")
	c.HTTP = srv.Client()
	a, err := c.CheckAvailable(context.Background(), 123, "tk", 1, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !a.Usable() || a.MemberIP != "1.2.3.4" || len(a.Servers) != 1 {
		t.Fatalf("%+v", a)
	}
	if p := a.Servers[0].Protocols(); len(p) != 2 || p[0] != "udp" || p[1] != "tcp" {
		t.Fatalf("protocols=%v", p)
	}
}

func TestAPIErrorStops(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"Status":0,"Msg":"密碼錯誤","Data":null}`)
	}))
	defer srv.Close()
	c := New(srv.URL, false, 2, "zh_tw", "1.9")
	c.HTTP = srv.Client()
	_, err := c.Login(context.Background(), 1, "x")
	if ae, ok := err.(*APIError); !ok || ae.Msg != "密碼錯誤" {
		t.Fatalf("err=%v", err)
	}
}

func TestRefusesHTTP(t *testing.T) {
	c := New("http://example.com", false, 2, "zh_tw", "1.9")
	if _, err := c.Login(context.Background(), 1, "x"); err == nil {
		t.Fatal("http api_url accepted (password would go in clear text)")
	}
}

// A hostile/broken ProtocolPriority cannot multiply candidates.
func TestProtocolsDeduped(t *testing.T) {
	for in, want := range map[string]string{
		"udp,tcp":             "udp tcp",
		"tcp,udp,tcp,udp,tcp": "tcp udp",
		"udp,udp,udp,udp":     "udp",
		"":                    "",
		"bogus,UDP":           "udp",
	} {
		got := Server{ProtocolPriority: in}.Protocols()
		if strings.Join(got, " ") != want {
			t.Errorf("Protocols(%q) = %v, want %q", in, got, want)
		}
	}
}
