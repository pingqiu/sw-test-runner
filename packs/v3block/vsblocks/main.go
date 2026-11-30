//go:build ignore

// vsblocks writes one round of a volume's blocks for the many-volumes scenario in a single process, instead of a
// shell pipeline per block. Standard library only; built like v3ctl (main.go copied into the product checkout):
//
//	vsblocks -dev /dev/nvmeXnY LBA=TAG [LBA=TAG ...]
//
// Each LBA=TAG is one 4096-byte block whose content is TAG repeated and cut to 4096 bytes (the content the
// scenario's sha256 expectation names), written at LBA x 4096 and made durable by fsync before the next. For each it
// prints "LBA SHA256" of the bytes written, in argument order. The first failure prints "LBA ERROR <reason>" and
// exits 1; later blocks are not written. Exit 2 on usage. -direct=false opens without O_DIRECT (a regular file, in
// tests).
package main

import (
	"crypto/sha256"
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"strings"
	"unsafe"
)

const blockSize = 4096

// oDirect is Linux's O_DIRECT: 0x4000 on x86, 0x10000 on arm and arm64. The file is built alone (copied as main.go),
// so the value is chosen here rather than by build-tagged files.
func oDirect() int {
	switch runtime.GOARCH {
	case "arm", "arm64":
		return 0x10000
	}
	return 0x4000
}

// aligned returns a block-size buffer aligned to the block size, as O_DIRECT needs.
func aligned() []byte {
	raw := make([]byte, 2*blockSize)
	off := int(uintptr(unsafe.Pointer(&raw[0])) & (blockSize - 1))
	if off != 0 {
		off = blockSize - off
	}
	return raw[off : off+blockSize : off+blockSize]
}

func fill(buf []byte, tag string) {
	for i := range buf {
		buf[i] = tag[i%len(tag)]
	}
}

func main() {
	fs := flag.NewFlagSet("vsblocks", flag.ExitOnError)
	dev := fs.String("dev", "", "the volume's block device")
	direct := fs.Bool("direct", true, "open with O_DIRECT")
	_ = fs.Parse(os.Args[1:])
	type block struct {
		lba uint64
		tag string
	}
	var blocks []block
	for _, a := range fs.Args() {
		l, tag, ok := strings.Cut(a, "=")
		lba, err := strconv.ParseUint(l, 10, 64)
		if !ok || err != nil || tag == "" {
			fmt.Fprintf(os.Stderr, "vsblocks: bad block %q (want LBA=TAG)\n", a)
			os.Exit(2)
		}
		blocks = append(blocks, block{lba, tag})
	}
	if *dev == "" || len(blocks) == 0 {
		fmt.Fprintln(os.Stderr, "usage: vsblocks -dev DEV LBA=TAG [LBA=TAG ...]")
		os.Exit(2)
	}
	flags := os.O_WRONLY
	if *direct {
		flags |= oDirect()
	}
	f, err := os.OpenFile(*dev, flags, 0)
	if err != nil {
		fmt.Printf("%d ERROR open: %v\n", blocks[0].lba, err)
		os.Exit(1)
	}
	defer f.Close()
	buf := aligned()
	for _, b := range blocks {
		fill(buf, b.tag)
		if _, err := f.WriteAt(buf, int64(b.lba)*blockSize); err != nil {
			fmt.Printf("%d ERROR write: %v\n", b.lba, err)
			os.Exit(1)
		}
		if err := f.Sync(); err != nil {
			fmt.Printf("%d ERROR fsync: %v\n", b.lba, err)
			os.Exit(1)
		}
		fmt.Printf("%d %x\n", b.lba, sha256.Sum256(buf))
	}
}
