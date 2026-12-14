package main

import (
	"bufio"
	"fmt"
	"net"
	"strings"
)

// maxProxyProtocolLine bounds the PROXY protocol v1 header read. The v1 spec
// specifies a maximum line length of 107 bytes (including CRLF); 108 provides
// exact headroom while preventing unbounded memory allocation from a slow peer.
const maxProxyProtocolLine = 108

func readProxyProtocolIP(r *bufio.Reader) (string, error) {
	var buf [maxProxyProtocolLine]byte
	n := 0
	for {
		b, err := r.ReadByte()
		if err != nil {
			return "", err
		}
		buf[n] = b
		n++
		if b == '\n' {
			break
		}
		if n >= maxProxyProtocolLine {
			return "", fmt.Errorf("PROXY protocol header exceeds %d bytes", maxProxyProtocolLine)
		}
	}
	line := string(buf[:n])
	fields := strings.Fields(strings.TrimRight(line, "\r\n"))
	if len(fields) < 2 || fields[0] != "PROXY" {
		return "", fmt.Errorf("expected PROXY protocol header")
	}
	if fields[1] == "UNKNOWN" {
		return "", nil
	}
	if len(fields) < 6 {
		return "", fmt.Errorf("invalid PROXY protocol header")
	}
	ip := fields[2]
	if net.ParseIP(ip) == nil {
		return "", fmt.Errorf("invalid source IP in PROXY header: %q", ip)
	}
	return ip, nil
}
