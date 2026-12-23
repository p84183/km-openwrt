//go:build !linux

package netcfg

import (
	"errors"
	"net"
	"os"
	"syscall"
	"time"
)

var errUnsupported = errors.New("netcfg: only supported on linux")

// ErrBatchTimeout mirrors the linux batch deadline (netcfg_linux.go).
var ErrBatchTimeout = errors.New("netcfg route batch timed out")

type Tun struct {
	*os.File
	Name string
}

func OpenTun(name string) (*Tun, error)                               { return nil, errUnsupported }
func ConfigureLink(name string, ip net.IP, prefix int, mtu int) error { return errUnsupported }
func DefaultRoute(exclude string) (Route, error)                      { return Route{}, errUnsupported }
func NewRouteBatch() (*RouteBatch, error)                             { return nil, errUnsupported }
func (b *RouteBatch) Close() error                                    { return nil }
func (b *RouteBatch) Limit(time.Time)                                 {}
func (b *RouteBatch) Add(r Route) error                               { return errUnsupported }
func (b *RouteBatch) Del(r Route) error                               { return errUnsupported }

func (b *RouteBatch) AddRule(r Rule) error { return errUnsupported }
func (b *RouteBatch) DelRule(r Rule) error { return errUnsupported }

type RouteBatch struct{}

type Rule struct {
	Mark, Mask uint32
	Table      uint32
	Priority   uint32
}

type Route struct {
	Dst     *net.IPNet
	Gateway net.IP
	Dev     string
	Metric  int
	Table   uint32
}

func (r Route) String() string { return r.Dst.String() + " dev " + r.Dev }

func BindDevice(dev string) func(network, address string, c syscall.RawConn) error { return nil }

func BindWAN(exclude string) func(network, address string, c syscall.RawConn) error { return nil }
