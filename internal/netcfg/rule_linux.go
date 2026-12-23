//go:build linux

package netcfg

import (
	"encoding/binary"
	"unsafe"

	"golang.org/x/sys/unix"
)

// Rule is an IPv4 policy routing rule "fwmark Mark/Mask lookup Table",
// added over netlink so ip-full is not needed.
type Rule struct {
	Mark, Mask uint32
	Table      uint32
	Priority   uint32
}

// fibRuleHdr is struct fib_rule_hdr (linux/fib_rules.h).
type fibRuleHdr struct {
	Family, DstLen, SrcLen, Tos uint8
	Table, Res1, Res2, Action   uint8
	Flags                       uint32
}

const (
	fraPriority = 6  // FRA_PRIORITY
	fraFwmark   = 10 // FRA_FWMARK
	fraTable    = 15 // FRA_TABLE
	fraFwmask   = 16 // FRA_FWMASK
	frActToTbl  = 1  // FR_ACT_TO_TBL
)

func (b *RouteBatch) AddRule(r Rule) error {
	return b.rule(unix.RTM_NEWRULE, unix.NLM_F_CREATE|unix.NLM_F_EXCL, r)
}

// DelRule deletes every copy of the rule; a missing rule is not an error.
func (b *RouteBatch) DelRule(r Rule) error {
	for i := 0; i < 16; i++ {
		if err := b.rule(unix.RTM_DELRULE, 0, r); err != nil {
			if err == unix.ENOENT || err == unix.ESRCH {
				return nil
			}
			return err
		}
	}
	return nil
}

func (b *RouteBatch) rule(typ uint16, flags uint16, r Rule) error {
	if err := b.check(); err != nil {
		return err
	}
	h := fibRuleHdr{Family: unix.AF_INET, Table: unix.RT_TABLE_UNSPEC, Action: frActToTbl}
	u32 := func(v uint32) []byte {
		x := make([]byte, 4)
		binary.NativeEndian.PutUint32(x, v)
		return x
	}
	var attrs []byte
	attrs = appendAttr(attrs, fraTable, u32(r.Table))
	attrs = appendAttr(attrs, fraFwmark, u32(r.Mark))
	attrs = appendAttr(attrs, fraFwmask, u32(r.Mask))
	if r.Priority > 0 {
		attrs = appendAttr(attrs, fraPriority, u32(r.Priority))
	}
	body := (*[unsafe.Sizeof(fibRuleHdr{})]byte)(unsafe.Pointer(&h))[:]
	return b.send(typ, flags, body, attrs)
}
