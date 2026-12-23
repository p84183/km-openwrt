// mkipk builds an OpenWrt .ipk (gzip tar of debian-binary, control.tar.gz
// and data.tar.gz, the same layout ipkg-build produces) without the SDK.
//
//	mkipk -name kmvpn -version 1.0.0 -arch all -out x.ipk \
//	      -depends "libc, kmod-tun" -postinst post.sh SRC:DST ...
//
// SRC may be a file or a directory (copied recursively to DST).
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type entry struct {
	name string // without leading "./"
	mode int64
	dir  bool
	data []byte
}

func main() {
	name := flag.String("name", "", "package name")
	version := flag.String("version", "", "package version")
	arch := flag.String("arch", "all", "Architecture field")
	depends := flag.String("depends", "", "Depends field")
	desc := flag.String("desc", "", "Description")
	section := flag.String("section", "net", "Section field")
	maint := flag.String("maintainer", "km-openwrt", "Maintainer field")
	conffiles := flag.String("conffiles", "", "comma separated conffiles; suffix :600 ships one root-only")
	preinst := flag.String("preinst", "", "preinst script file")
	postinst := flag.String("postinst", "", "postinst script file")
	prerm := flag.String("prerm", "", "prerm script file")
	out := flag.String("out", "", "output .ipk")
	flag.Parse()
	if *name == "" || *version == "" || *out == "" {
		flag.Usage()
		os.Exit(2)
	}

	mtime := time.Unix(sourceDateEpoch(), 0)
	files := map[string]entry{}
	for _, m := range flag.Args() {
		src, dst, ok := strings.Cut(m, ":")
		if !ok {
			fail("bad mapping %q, want SRC:DST", m)
		}
		if err := collect(files, src, strings.TrimPrefix(dst, "/")); err != nil {
			fail("%v", err)
		}
	}

	var size int64
	for _, e := range files {
		size += int64(len(e.data))
	}
	var ctl strings.Builder
	fmt.Fprintf(&ctl, "Package: %s\nVersion: %s\n", *name, *version)
	if *depends != "" {
		fmt.Fprintf(&ctl, "Depends: %s\n", *depends)
	}
	fmt.Fprintf(&ctl, "Source: https://github.com/p84183/km-openwrt\nSection: %s\nArchitecture: %s\nInstalled-Size: %d\nMaintainer: %s\nDescription: %s\n",
		*section, *arch, size, *maint, *desc)

	control := map[string]entry{
		"control": {name: "control", mode: 0o644, data: []byte(ctl.String())},
	}
	if *conffiles != "" {
		var b strings.Builder
		for _, c := range strings.Split(*conffiles, ",") {
			c = strings.TrimSpace(c)
			// a :600 suffix marks a conffile holding a password/token:
			// ship it root-only (git cannot store 0600, so the mode
			// is set at packaging time). Unmarked conffiles keep
			// their mode.
			private := strings.HasSuffix(c, ":600")
			c = strings.TrimSuffix(c, ":600")
			b.WriteString(c + "\n")
			if e, ok := files[strings.TrimPrefix(c, "/")]; ok && private {
				e.mode = 0o600
				files[strings.TrimPrefix(c, "/")] = e
			}
		}
		control["conffiles"] = entry{name: "conffiles", mode: 0o644, data: []byte(b.String())}
	}
	for n, f := range map[string]string{"preinst": *preinst, "postinst": *postinst, "prerm": *prerm} {
		if f == "" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			fail("%v", err)
		}
		control[n] = entry{name: n, mode: 0o755, data: b}
	}

	outer := map[string]entry{
		"debian-binary":  {name: "debian-binary", mode: 0o644, data: []byte("2.0\n")},
		"data.tar.gz":    {name: "data.tar.gz", mode: 0o644, data: tgz(files, mtime)},
		"control.tar.gz": {name: "control.tar.gz", mode: 0o644, data: tgz(control, mtime)},
	}
	if err := os.WriteFile(*out, tgzOrdered(outer, []string{"debian-binary", "data.tar.gz", "control.tar.gz"}, mtime), 0o644); err != nil {
		fail("%v", err)
	}
	fmt.Printf("%s (%d files, %d bytes)\n", *out, len(files), size)
}

func collect(files map[string]entry, src, dst string) error {
	st, err := os.Stat(src)
	if err != nil {
		return err
	}
	addDirs(files, path.Dir(dst))
	if !st.IsDir() {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		files[dst] = entry{name: dst, mode: perm(st.Mode()), data: b}
		return nil
	}
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.Name() == ".DS_Store" {
			return nil
		}
		target := path.Join(dst, filepath.ToSlash(rel))
		if target == "" || target == "." {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if d.IsDir() {
			files[target] = entry{name: target, mode: 0o755, dir: true}
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[target] = entry{name: target, mode: perm(info.Mode()), data: b}
		return nil
	})
}

func addDirs(files map[string]entry, dir string) {
	for dir != "." && dir != "/" && dir != "" {
		if _, ok := files[dir]; !ok {
			files[dir] = entry{name: dir, mode: 0o755, dir: true}
		}
		dir = path.Dir(dir)
	}
}

func perm(m fs.FileMode) int64 {
	if m&0o111 != 0 {
		return 0o755
	}
	if m&0o077 == 0 { // private file, e.g. a config holding a password
		return 0o600
	}
	return 0o644
}

func tgz(files map[string]entry, mtime time.Time) []byte {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	return tgzOrdered(files, names, mtime)
}

func tgzOrdered(files map[string]entry, names []string, mtime time.Time) []byte {
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	tw := tar.NewWriter(gz)
	if _, ok := files["."]; !ok {
		must(tw.WriteHeader(&tar.Header{Name: "./", Mode: 0o755, Typeflag: tar.TypeDir, ModTime: mtime, Uname: "root", Gname: "root", Format: tar.FormatGNU}))
	}
	for _, n := range names {
		e := files[n]
		h := &tar.Header{Name: "./" + e.name, Mode: e.mode, ModTime: mtime, Uname: "root", Gname: "root", Format: tar.FormatGNU}
		if e.dir {
			h.Name += "/"
			h.Typeflag = tar.TypeDir
		} else {
			h.Typeflag = tar.TypeReg
			h.Size = int64(len(e.data))
		}
		must(tw.WriteHeader(h))
		if !e.dir {
			_, err := tw.Write(e.data)
			must(err)
		}
	}
	must(tw.Close())
	must(gz.Close())
	return buf.Bytes()
}

func sourceDateEpoch() int64 {
	var t int64
	if s := os.Getenv("SOURCE_DATE_EPOCH"); s != "" {
		fmt.Sscanf(s, "%d", &t)
	}
	if t == 0 {
		t = time.Now().Unix()
	}
	return t
}

func must(err error) {
	if err != nil {
		fail("%v", err)
	}
}

func fail(format string, a ...any) {
	fmt.Fprintf(os.Stderr, "mkipk: "+format+"\n", a...)
	os.Exit(1)
}
