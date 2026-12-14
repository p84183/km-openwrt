// opkgfeed builds what an opkg (OpenWrt 24.10 and older) package feed needs,
// without the OpenWrt SDK:
//
//	opkgfeed keygen -out DIR               new usign key pair (DIR/km-openwrt.usign.key and .pub)
//	opkgfeed pubkey -key SECRET -out FILE  public key of a usign secret key; prints its fingerprint
//	opkgfeed index DIR                     DIR/Packages and DIR/Packages.gz from DIR/*.ipk
//	opkgfeed sign -key SECRET FILE         FILE.sig (usign signature, what opkg checks on Packages)
//
// The key and signature files use usign's format, so `usign -V` and opkg on
// the router accept them. The secret key is not password protected (usign
// cannot sign with one either); keep it out of the repository.
package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	cmd, args := os.Args[1], os.Args[2:]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	var err error
	switch cmd {
	case "keygen":
		out := fs.String("out", ".", "output directory")
		fs.Parse(args)
		err = keygen(*out)
	case "pubkey":
		key := fs.String("key", "", "usign secret key")
		out := fs.String("out", "", "output public key file")
		fs.Parse(args)
		if *key == "" || *out == "" {
			usage()
		}
		err = pubkey(*key, *out)
	case "index":
		fs.Parse(args)
		if fs.NArg() != 1 {
			usage()
		}
		err = index(fs.Arg(0))
	case "sign":
		key := fs.String("key", "", "usign secret key")
		fs.Parse(args)
		if *key == "" || fs.NArg() != 1 {
			usage()
		}
		err = sign(*key, fs.Arg(0))
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "opkgfeed:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: opkgfeed keygen -out DIR | pubkey -key SECRET -out FILE | index DIR | sign -key SECRET FILE")
	os.Exit(2)
}

// usign structures (usign main.c), all packed, kdfrounds big endian.
type secKey struct {
	PkAlg       [2]byte // "Ed"
	KdfAlg      [2]byte // "BK"
	KdfRounds   uint32  // 0: not encrypted
	Salt        [16]byte
	Checksum    [8]byte // sha512(SecKey)[:8]
	Fingerprint [8]byte
	SecKey      [64]byte // 32 byte seed + 32 byte public key
}

type pubKey struct {
	PkAlg       [2]byte
	Fingerprint [8]byte
	PubKey      [32]byte
}

type signature struct {
	PkAlg       [2]byte
	Fingerprint [8]byte
	Sig         [64]byte
}

func encode(v any) string {
	var b bytes.Buffer
	binary.Write(&b, binary.BigEndian, v)
	return base64.StdEncoding.EncodeToString(b.Bytes())
}

func writeKeyFile(name, comment string, v any, perm os.FileMode) error {
	return os.WriteFile(name, []byte("untrusted comment: "+comment+"\n"+encode(v)+"\n"), perm)
}

func readSecKey(name string) (*secKey, error) {
	b, err := os.ReadFile(name)
	if err != nil {
		return nil, err
	}
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(lines[len(lines)-1]))
	if err != nil {
		return nil, fmt.Errorf("%s: %v", name, err)
	}
	var k secKey
	if err := binary.Read(bytes.NewReader(raw), binary.BigEndian, &k); err != nil || string(k.PkAlg[:]) != "Ed" {
		return nil, fmt.Errorf("%s: not a usign secret key", name)
	}
	if k.KdfRounds != 0 {
		return nil, fmt.Errorf("%s: password protected keys are not supported", name)
	}
	if sum := sha512.Sum512(k.SecKey[:]); !bytes.Equal(sum[:8], k.Checksum[:]) {
		return nil, fmt.Errorf("%s: checksum mismatch", name)
	}
	return &k, nil
}

func (k *secKey) public() *pubKey {
	p := &pubKey{PkAlg: [2]byte{'E', 'd'}, Fingerprint: k.Fingerprint}
	copy(p.PubKey[:], ed25519.NewKeyFromSeed(k.SecKey[:32]).Public().(ed25519.PublicKey))
	return p
}

func fingerprint(fp [8]byte) string { return hex.EncodeToString(fp[:]) }

func keygen(dir string) error {
	keyFile := filepath.Join(dir, "km-openwrt.usign.key")
	if _, err := os.Stat(keyFile); err == nil {
		return fmt.Errorf("%s already exists; not overwriting", keyFile)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	k := secKey{PkAlg: [2]byte{'E', 'd'}, KdfAlg: [2]byte{'B', 'K'}}
	rand.Read(k.Fingerprint[:])
	rand.Read(k.Salt[:])
	priv := ed25519.NewKeyFromSeed(randomSeed())
	copy(k.SecKey[:], priv)
	sum := sha512.Sum512(k.SecKey[:])
	copy(k.Checksum[:], sum[:8])
	fp := fingerprint(k.Fingerprint)
	if err := writeKeyFile(keyFile, "private key "+fp, &k, 0o600); err != nil {
		return err
	}
	pubFile := filepath.Join(dir, "km-openwrt.usign.pub")
	if err := writeKeyFile(pubFile, "public key "+fp, k.public(), 0o644); err != nil {
		return err
	}
	fmt.Printf("private key: %s\npublic key:  %s\nfingerprint: %s\n", keyFile, pubFile, fp)
	return nil
}

func randomSeed() []byte {
	b := make([]byte, ed25519.SeedSize)
	rand.Read(b)
	return b
}

func pubkey(keyFile, out string) error {
	k, err := readSecKey(keyFile)
	if err != nil {
		return err
	}
	fp := fingerprint(k.Fingerprint)
	if err := writeKeyFile(out, "public key "+fp, k.public(), 0o644); err != nil {
		return err
	}
	fmt.Println(fp)
	return nil
}

func sign(keyFile, file string) error {
	k, err := readSecKey(keyFile)
	if err != nil {
		return err
	}
	msg, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	s := signature{PkAlg: [2]byte{'E', 'd'}, Fingerprint: k.Fingerprint}
	copy(s.Sig[:], ed25519.Sign(ed25519.NewKeyFromSeed(k.SecKey[:32]), msg))
	return writeKeyFile(file+".sig", "signed by key "+fingerprint(k.Fingerprint), &s, 0o644)
}

// index writes Packages (the same fields ipkg-make-index.sh produces) and
// Packages.gz for every .ipk in dir.
func index(dir string) error {
	ipks, err := filepath.Glob(filepath.Join(dir, "*.ipk"))
	if err != nil {
		return err
	}
	if len(ipks) == 0 {
		return fmt.Errorf("no .ipk in %s", dir)
	}
	sort.Strings(ipks)
	var out bytes.Buffer
	for _, p := range ipks {
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		ctl, err := controlFile(data)
		if err != nil {
			return fmt.Errorf("%s: %v", p, err)
		}
		sum := sha256.Sum256(data)
		out.WriteString(strings.TrimRight(ctl, "\n") + "\n")
		fmt.Fprintf(&out, "Filename: %s\nSize: %d\nSHA256sum: %s\n\n", filepath.Base(p), len(data), hex.EncodeToString(sum[:]))
	}
	if err := os.WriteFile(filepath.Join(dir, "Packages"), out.Bytes(), 0o644); err != nil {
		return err
	}
	var gz bytes.Buffer
	w, _ := gzip.NewWriterLevel(&gz, gzip.BestCompression)
	w.Write(out.Bytes())
	w.Close()
	return os.WriteFile(filepath.Join(dir, "Packages.gz"), gz.Bytes(), 0o644)
}

// controlFile returns ./control from an .ipk (gzip tar holding control.tar.gz).
func controlFile(ipk []byte) (string, error) {
	inner, err := member(ipk, "control.tar.gz")
	if err != nil {
		return "", err
	}
	b, err := member(inner, "control")
	return string(b), err
}

func member(tgz []byte, name string) ([]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(tgz))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("%s not found", name)
		}
		if err != nil {
			return nil, err
		}
		if strings.TrimPrefix(h.Name, "./") == name {
			return io.ReadAll(tr)
		}
	}
}
