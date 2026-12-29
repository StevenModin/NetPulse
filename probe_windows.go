package main

import (
	"encoding/binary"
	"fmt"
	"golang.org/x/sys/windows"
	"net/netip"
	"time"
	"unsafe"
)

var (
	helper    = windows.NewLazySystemDLL("iphlpapi.dll")
	create4   = helper.NewProc("IcmpCreateFile")
	create6   = helper.NewProc("Icmp6CreateFile")
	echo4     = helper.NewProc("IcmpSendEcho")
	echo6     = helper.NewProc("Icmp6SendEcho2")
	closeICMP = helper.NewProc("IcmpCloseHandle")
)

func probe(ip string, ms int) Result {
	a := netip.MustParseAddr(ip)
	create := create4
	if a.Is6() {
		create = create6
	}
	h, _, e := create.Call()
	if h == 0 || h == ^uintptr(0) {
		return Result{Err: e}
	}
	defer closeICMP.Call(h)
	var reply [128]byte
	data := [4]byte{'p', 'i', 'n', 'g'}
	var n uintptr
	offset := 4
	if a.Is4() {
		raw := a.As4()
		n, _, e = echo4.Call(h, uintptr(binary.LittleEndian.Uint32(raw[:])), uintptr(unsafe.Pointer(&data)), 4, 0, uintptr(unsafe.Pointer(&reply)), 128, uintptr(ms))
	} else {
		src := windows.RawSockaddrInet6{Family: windows.AF_INET6}
		dst := windows.RawSockaddrInet6{Family: windows.AF_INET6, Addr: a.As16()}
		if a.Zone() != "" {
			return Result{Err: fmt.Errorf("暂不支持带区域的 IPv6 地址")}
		}
		offset = 28
		n, _, e = echo6.Call(h, 0, 0, 0, uintptr(unsafe.Pointer(&src)), uintptr(unsafe.Pointer(&dst)), uintptr(unsafe.Pointer(&data)), 4, 0, uintptr(unsafe.Pointer(&reply)), 128, uintptr(ms))
	}
	if n == 0 {
		if code, ok := e.(windows.Errno); ok && code >= 11002 && code <= 11018 {
			return Result{Reason: e.Error()}
		}
		return Result{Err: e}
	}
	if status := binary.LittleEndian.Uint32(reply[offset:]); status != 0 {
		return Result{Reason: fmt.Sprintf("ICMP %d", status)}
	}
	return Result{RTT: time.Duration(binary.LittleEndian.Uint32(reply[offset+4:])) * time.Millisecond}
}
