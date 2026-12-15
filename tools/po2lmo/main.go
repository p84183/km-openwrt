// po2lmo converts a gettext .po file into LuCI's .lmo translation catalog,
// like po2lmo from luci-base (modules/luci-base/src/po2lmo.c), so the LuCI
// package can be built without the OpenWrt SDK.
//
// Usage: po2lmo input.po output.lmo
//
// Format: the translated strings (each padded to 4 bytes), then an index of
// {key hash, plural count, offset, length} entries sorted by key hash, then
// the index offset; all integers big-endian. The key hash is sfh_hash of
// the msgid (msgctxt "\1" msgid for context, msgid "\2" n for plurals).
package main

import (
	"bufio"
	"encoding/binary"
	"fmt"
	"os"
	"sort"
	"strconv"
	"strings"
)

type entry struct{ key, val, offset, length uint32 }

type msg struct {
	pluralNum      int
	ctxt, id, idPl *string
	val            [10]*string
	cur            **string
}

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "Usage: po2lmo input.po output.lmo")
		os.Exit(1)
	}
	b, err := convert(os.Args[1])
	if err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
	if b == nil { // nothing translated: no file, like po2lmo
		os.Remove(os.Args[2])
		return
	}
	if err := os.WriteFile(os.Args[2], b, 0o644); err != nil {
		fmt.Fprintln(os.Stderr, "Error:", err)
		os.Exit(1)
	}
}

func convert(path string) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()

	var out []byte
	var index []entry
	pad := func(s string) {
		out = append(out, s...)
		for len(out)%4 != 0 {
			out = append(out, 0)
		}
	}
	m := &msg{pluralNum: -1}
	flush := func() {
		printMsg(m, &out, &index, pad)
		*m = msg{pluralNum: -1}
	}

	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	set := func(p **string) { *p = nil; m.cur = p }
	for {
		eof := !sc.Scan()
		line := ""
		if !eof {
			line = sc.Text()
		}
		switch {
		case strings.HasPrefix(line, `msgctxt "`):
			if m.id != nil || m.val[0] != nil {
				flush()
			}
			set(&m.ctxt)
		case eof || strings.HasPrefix(line, `msgid "`):
			if m.id != nil || m.val[0] != nil {
				flush()
			}
			set(&m.id)
		case strings.HasPrefix(line, `msgid_plural "`):
			set(&m.idPl)
		case strings.HasPrefix(line, `msgstr "`) || strings.HasPrefix(line, "msgstr["):
			m.pluralNum = 0
			if line[6] == '[' {
				n, _ := strconv.Atoi(strings.SplitN(line[7:], "]", 2)[0])
				m.pluralNum = n
			}
			if m.pluralNum >= 10 {
				return nil, fmt.Errorf("too many plural forms")
			}
			set(&m.val[m.pluralNum])
		}
		if eof {
			break
		}
		if m.cur != nil {
			if s, ok := extract(line); ok && s != "" {
				if *m.cur == nil {
					*m.cur = new(string)
				}
				**m.cur += s
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if len(out) == 0 {
		return nil, nil
	}
	sort.SliceStable(index, func(i, j int) bool { return index[i].key < index[j].key })
	offset := uint32(len(out))
	for _, e := range index {
		for _, v := range []uint32{e.key, e.val, e.offset, e.length} {
			out = binary.BigEndian.AppendUint32(out, v)
		}
	}
	return binary.BigEndian.AppendUint32(out, offset), nil
}

// extract returns the quoted string of a .po line; like po2lmo, only \"
// and \\ lose their backslash, other escapes (\n ...) stay as written.
func extract(line string) (string, bool) {
	if strings.HasPrefix(line, "#") {
		return "", false
	}
	i := strings.IndexByte(line, '"')
	if i < 0 {
		return "", false
	}
	var b strings.Builder
	esc := false
	for _, c := range []byte(line[i+1:]) {
		switch {
		case esc:
			if c != '"' && c != '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
			esc = false
		case c == '\\':
			esc = true
		case c == '"':
			return b.String(), true
		default:
			b.WriteByte(c)
		}
	}
	return b.String(), true
}

func printMsg(m *msg, out *[]byte, index *[]entry, pad func(string)) {
	if m.id != nil && m.val[0] != nil {
		for i := 0; i <= m.pluralNum; i++ {
			if m.val[i] == nil {
				continue
			}
			var key string
			switch {
			case m.ctxt != nil && m.idPl != nil:
				key = fmt.Sprintf("%s\x01%s\x02%d", *m.ctxt, *m.id, i)
			case m.ctxt != nil:
				key = *m.ctxt + "\x01" + *m.id
			case m.idPl != nil:
				key = fmt.Sprintf("%s\x02%d", *m.id, i)
			default:
				key = *m.id
			}
			v := *m.val[i]
			k := sfhHash([]byte(key))
			if k == sfhHash([]byte(v)) { // untranslated
				continue
			}
			*index = append(*index, entry{k, uint32(m.pluralNum + 1), uint32(len(*out)), uint32(len(v))})
			pad(v)
		}
		return
	}
	if m.val[0] != nil { // header: keep Plural-Forms
		for _, field := range strings.Split(*m.val[0], `\n`) {
			if len(field) >= 14 && strings.EqualFold(field[:14], "Plural-Forms: ") {
				*index = append(*index, entry{0, 0, uint32(len(*out)), uint32(len(field) - 14)})
				pad(field[14:])
				break
			}
		}
	}
}

// sfhHash is Paul Hsieh's SuperFastHash as in luci-base lmo.c, seeded with
// the length; the trailing bytes are read as signed char.
func sfhHash(data []byte) uint32 {
	n := len(data)
	if n == 0 {
		return 0
	}
	hash := uint32(n)
	get16 := func(d []byte) uint32 { return uint32(d[0]) | uint32(d[1])<<8 }
	rem := n & 3
	for i := n >> 2; i > 0; i-- {
		hash += get16(data)
		tmp := get16(data[2:])<<11 ^ hash
		hash = hash<<16 ^ tmp
		data = data[4:]
		hash += hash >> 11
	}
	switch rem {
	case 3:
		hash += get16(data)
		hash ^= hash << 16
		hash ^= uint32(int32(int8(data[2]))) << 18
		hash += hash >> 11
	case 2:
		hash += get16(data)
		hash ^= hash << 11
		hash += hash >> 17
	case 1:
		hash += uint32(int32(int8(data[0])))
		hash ^= hash << 10
		hash += hash >> 1
	}
	hash ^= hash << 3
	hash += hash >> 5
	hash ^= hash << 4
	hash += hash >> 17
	hash ^= hash << 25
	hash += hash >> 6
	return hash
}
