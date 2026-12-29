// Command winicon turns a PNG-backed ICO into a Windows COFF resource object.
// Run it before go build; the Go linker then stores the icon in the executable.
package main

import (
	"encoding/binary"
	"fmt"
	"os"
)

func main() {
	if len(os.Args) != 3 {
		fail("usage: winicon icon.ico output.syso")
	}
	ico, err := os.ReadFile(os.Args[1])
	if err != nil {
		fail("read ICO: %v", err)
	}
	if len(ico) < 6 || binary.LittleEndian.Uint32(ico) != 0x10000 {
		fail("invalid ICO header")
	}
	count := int(binary.LittleEndian.Uint16(ico[4:]))
	if count == 0 || count > 0xfffe || len(ico) < 6+16*count {
		fail("invalid ICO directory")
	}
	// One RT_ICON per size and one RT_GROUP_ICON referencing all sizes.
	group := make([]byte, 6+14*count)
	copy(group, ico[:6])
	resources := make([][]byte, count+1)
	for i := range count {
		entry := ico[6+i*16:][:16]
		length := int(binary.LittleEndian.Uint32(entry[8:]))
		offset := int(binary.LittleEndian.Uint32(entry[12:]))
		if offset < 6+16*count || length < 8 || offset+length > len(ico) || string(ico[offset:offset+8]) != "\x89PNG\r\n\x1a\n" {
			fail("invalid PNG-backed icon entry %d", i)
		}
		resources[i] = ico[offset : offset+length]
		target := group[6+i*14:]
		copy(target, entry[:12])
		binary.LittleEndian.PutUint16(target[12:], uint16(i+1))
	}
	resources[count] = group

	// Resource tree: type -> numeric ID -> neutral language -> data entry.
	const icons = 32
	groups := icons + 16 + 8*count
	languages := groups + 24
	entries := languages + 24*len(resources)
	section := make([]byte, entries+16*len(resources))
	directory := func(off, n int) {
		binary.LittleEndian.PutUint16(section[off+14:], uint16(n))
	}
	child := func(off, id, dir int) {
		binary.LittleEndian.PutUint32(section[off:], uint32(id))
		binary.LittleEndian.PutUint32(section[off+4:], 0x80000000|uint32(dir))
	}
	directory(0, 2)
	child(16, 3, icons)
	child(24, 14, groups)
	directory(icons, count)
	directory(groups, 1)
	child(groups+16, 1, languages+24*count)
	for i, data := range resources {
		lang := languages + 24*i
		if i < count {
			child(icons+16+8*i, i+1, lang)
		}
		directory(lang, 1)
		entry := entries + 16*i
		binary.LittleEndian.PutUint32(section[lang+20:], uint32(entry))
		binary.LittleEndian.PutUint32(section[entry:], uint32(len(section)))
		binary.LittleEndian.PutUint32(section[entry+4:], uint32(len(data)))
		section = append(section, data...)
		for len(section)%4 != 0 {
			section = append(section, 0)
		}
	}

	const headerSize, sectionHeaderSize = 20, 40
	rawOffset := headerSize + sectionHeaderSize
	relocOffset := rawOffset + len(section)
	symbolOffset := relocOffset + len(resources)*10
	out := make([]byte, symbolOffset+2*18+4)
	binary.LittleEndian.PutUint16(out[0:2], 0x8664) // IMAGE_FILE_MACHINE_AMD64
	binary.LittleEndian.PutUint16(out[2:4], 1)
	binary.LittleEndian.PutUint32(out[8:12], uint32(symbolOffset))
	binary.LittleEndian.PutUint32(out[12:16], 2)
	copy(out[headerSize:headerSize+8], []byte(".rsrc"))
	binary.LittleEndian.PutUint32(out[headerSize+16:headerSize+20], uint32(len(section)))
	binary.LittleEndian.PutUint32(out[headerSize+20:headerSize+24], uint32(rawOffset))
	binary.LittleEndian.PutUint32(out[headerSize+24:headerSize+28], uint32(relocOffset))
	binary.LittleEndian.PutUint16(out[headerSize+32:headerSize+34], uint16(len(resources)))
	binary.LittleEndian.PutUint32(out[headerSize+36:headerSize+40], 0x40000040) // initialized, readable data
	copy(out[rawOffset:], section)
	for i := range resources {
		field := uint32(entries + 16*i)
		p := relocOffset + i*10
		binary.LittleEndian.PutUint32(out[p:p+4], field)
		binary.LittleEndian.PutUint32(out[p+4:p+8], 0)  // .rsrc section symbol
		binary.LittleEndian.PutUint16(out[p+8:p+10], 3) // IMAGE_REL_AMD64_ADDR32NB
	}
	name := out[symbolOffset : symbolOffset+18]
	copy(name[:8], []byte(".rsrc"))
	binary.LittleEndian.PutUint16(name[12:14], 1)
	name[16], name[17] = 3, 1 // static section symbol with one auxiliary record
	aux := out[symbolOffset+18 : symbolOffset+36]
	binary.LittleEndian.PutUint32(aux[:4], uint32(len(section)))
	binary.LittleEndian.PutUint16(aux[4:6], uint16(len(resources)))
	binary.LittleEndian.PutUint32(out[len(out)-4:], 4) // empty COFF string table
	if err := os.WriteFile(os.Args[2], out, 0o644); err != nil {
		fail("write COFF object: %v", err)
	}
}

func fail(format string, args ...any) {
	fmt.Fprintf(os.Stderr, format+"\n", args...)
	os.Exit(1)
}
