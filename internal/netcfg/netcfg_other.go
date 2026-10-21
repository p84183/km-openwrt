//go:build !linux

package netcfg

import (
	"errors"
	"net"
	"os"
)

var errUnsupported = errors.New("netcfg: only supported on linux")

type Tun struct {
	*os.File
	Name string
}

func OpenTun(name string) (*Tun, error)                               { return nil, errUnsupported }
func ConfigureLink(name string, ip net.IP, prefix int, mtu int) error { return errUnsupported }
func DefaultRoute(exclude string) (Route, error)                      { return Route{}, errUnsupported }
func NewRouteBatch() (*RouteBatch, error)                             { return nil, errUnsupported }
func (b *RouteBatch) Close() error                                    { return nil }
func (b *RouteBatch) Add(r Route) error                               { return errUnsupported }
func (b *RouteBatch) Del(r Route) error                               { return errUnsupported }

type RouteBatch struct{}

type Route struct {
	Dst     *net.IPNet
	Gateway net.IP
	Dev     string
	Metric  int
}

func (r Route) String() string { return r.Dst.String() + " dev " + r.Dev }
