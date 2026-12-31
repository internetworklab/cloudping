package tcping

import (
	"net"
	"testing"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
)

func TestGetSrcIP_IPv4Loopback(t *testing.T) {
	dstIP := net.ParseIP("127.0.0.1")
	if dstIP == nil {
		t.Fatal("failed to parse 127.0.0.1")
	}

	srcIP, err := getSrcIP(dstIP)
	if err != nil {
		t.Fatalf("getSrcIP(%s) returned error: %v", dstIP, err)
	}
	if !srcIP.Equal(dstIP) {
		t.Fatalf("getSrcIP(%s) = %s, expected %s", dstIP, srcIP, dstIP)
	}
}

func TestGetSrcIP_IPv6Loopback(t *testing.T) {
	dstIP := net.ParseIP("::1")
	if dstIP == nil {
		t.Fatal("failed to parse ::1")
	}

	srcIP, err := getSrcIP(dstIP)
	if err != nil {
		t.Skipf("IPv6 loopback seems unavailable on this host: %v", err)
	}
	if !srcIP.Equal(dstIP) {
		t.Fatalf("getSrcIP(%s) = %s, expected %s", dstIP, srcIP, dstIP)
	}
}

func TestSYNCorrelationRequiresMatchingAcknowledgement(t *testing.T) {
	localIP := net.ParseIP("192.0.2.1")
	remoteIP := net.ParseIP("198.51.100.2")
	receipt := NewTCPSYNSentReceipt(&TCPSYNRequest{DstIP: remoteIP, DstPort: 443, Seq: 1000})
	receipt.SrcIP = localIP
	receipt.SrcPort = 12345
	wantKey := SYNRequestKey(receipt)
	if wantKey == "" {
		t.Fatal("empty request correlation key")
	}

	packet := &PacketInfo{
		SrcIP: remoteIP, DstIP: localIP,
		TCP: &layers.TCP{SrcPort: 443, DstPort: 12345, Seq: 2000, Ack: 1001, SYN: true, ACK: true},
	}
	if gotKey, ok := SYNResponseKey(packet); !ok || gotKey != wantKey {
		t.Fatalf("matching SYN-ACK key = %q, %v; want %q", gotKey, ok, wantKey)
	}
	packet.TCP.Ack = 1002
	if gotKey, ok := SYNResponseKey(packet); !ok || gotKey == wantKey {
		t.Fatal("response with a different flow matched the request")
	}
	packet.TCP.Ack = 1001
	packet.TCP.SYN = false
	packet.TCP.RST = true
	if _, ok := SYNResponseKey(packet); ok {
		t.Fatal("RST was accepted as a successful SYN-ACK")
	}
}

func TestBuildTCPHdr6UsesRequestSequence(t *testing.T) {
	const seq = uint32(123456)
	const ack = uint32(789)
	_, frame, err := buildTCPHdr6(net.ParseIP("2001:db8::1"), 12345, net.ParseIP("2001:db8::2"), 443, 64, true, false, seq, ack)
	if err != nil {
		t.Fatal(err)
	}
	packet := gopacket.NewPacket(frame, layers.LayerTypeTCP, gopacket.Default)
	tcp, ok := packet.Layer(layers.LayerTypeTCP).(*layers.TCP)
	if !ok {
		t.Fatal("serialized packet has no TCP layer")
	}
	if tcp.Seq != seq || tcp.Ack != ack || !tcp.SYN || tcp.RST {
		t.Fatalf("unexpected TCP flags/sequence: seq=%d ack=%d SYN=%v RST=%v", tcp.Seq, tcp.Ack, tcp.SYN, tcp.RST)
	}
	if tcp.Checksum == 0 {
		t.Fatal("TCP checksum was not computed")
	}
}
