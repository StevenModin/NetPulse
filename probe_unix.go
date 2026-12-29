//go:build linux || darwin

package main

import (
	"errors"
	"golang.org/x/net/icmp"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
	"net"
	"os"
	"time"
)

func probe(ip string, ms int) Result {
	dst := net.ParseIP(ip)
	var request, reply icmp.Type = ipv4.ICMPTypeEcho, ipv4.ICMPTypeEchoReply
	network, addr, proto := "udp4", "0.0.0.0", 1
	if dst.To4() == nil {
		network, addr, proto = "udp6", "::", 58
		request, reply = ipv6.ICMPTypeEchoRequest, ipv6.ICMPTypeEchoReply
	}
	c, e := icmp.ListenPacket(network, addr)
	if e != nil {
		return Result{Err: e}
	}
	defer c.Close()
	seq := int(time.Now().UnixNano() & 65535)
	packet, e := (&icmp.Message{Type: request, Body: &icmp.Echo{ID: os.Getpid() & 65535, Seq: seq, Data: []byte("ping")}}).Marshal(nil)
	if e != nil {
		return Result{Err: e}
	}
	start := time.Now()
	if e = c.SetDeadline(start.Add(time.Duration(ms) * time.Millisecond)); e != nil {
		return Result{Err: e}
	}
	if _, e = c.WriteTo(packet, &net.UDPAddr{IP: dst}); e != nil {
		return Result{Err: e}
	}
	var buf [1500]byte
	for {
		n, peer, e := c.ReadFrom(buf[:])
		if errors.Is(e, os.ErrDeadlineExceeded) {
			return Result{Reason: "超时"}
		}
		if e != nil {
			return Result{Err: e}
		}
		msg, e := icmp.ParseMessage(proto, buf[:n])
		if e != nil || msg.Type != reply {
			continue
		}
		from, ok := peer.(*net.UDPAddr)
		if !ok || !dst.Equal(from.IP) {
			continue
		}
		if body, ok := msg.Body.(*icmp.Echo); ok && body.Seq == seq {
			return Result{RTT: time.Since(start)}
		}
	}
}
