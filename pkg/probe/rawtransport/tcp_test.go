package rawtransport

import (
	"context"
	"errors"
	"net"
	"testing"
	"time"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	"github.com/internetworklab/cloudping/pkg/probe"
	"github.com/internetworklab/cloudping/pkg/tcping"
)

type fakeTCPSender struct {
	packets     chan *tcping.PacketInfo
	receipt     *tcping.TCPSYNSentReceipt
	resetCalls  int
	resetPacket *tcping.PacketInfo
	closed      int
	sendCalls   int
}

func newFakeTCPSender() *fakeTCPSender {
	return &fakeTCPSender{packets: make(chan *tcping.PacketInfo, 4)}
}

func (s *fakeTCPSender) Prepare(request *tcping.TCPSYNRequest) (*tcping.TCPSYNSentReceipt, error) {
	s.receipt = tcping.NewTCPSYNSentReceipt(request)
	s.receipt.SrcIP = net.ParseIP("192.0.2.1")
	s.receipt.SrcPort = 12345
	return s.receipt, nil
}

func (s *fakeTCPSender) SendPrepared(_ context.Context, receipt *tcping.TCPSYNSentReceipt) (time.Time, error) {
	s.sendCalls++
	receipt.SentAt = time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	return receipt.SentAt, nil
}

type blockingRateLimiter struct {
	input  chan interface{}
	output chan interface{}
}

func (l *blockingRateLimiter) GetIO(context.Context) (chan<- interface{}, <-chan interface{}) {
	return l.input, l.output
}

func TestTCPDriverDoesNotSendAfterRateLimitTimeout(t *testing.T) {
	sender := newFakeTCPSender()
	limiter := &blockingRateLimiter{input: make(chan interface{}, 1), output: make(chan interface{})}
	driver := NewTCP(context.Background(), sender, 443, limiter)
	prepared, err := driver.Prepare(probe.Request{Protocol: probe.ProtocolTCPSYN, Seq: 1, TTL: 64, Dst: net.IPAddr{IP: net.ParseIP("198.51.100.2")}, DstPort: 443})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := driver.Send(ctx, prepared); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("send error = %v", err)
	}
	if sender.sendCalls != 0 {
		t.Fatal("SYN was sent after its admission deadline")
	}
	prepared.Release()
	if err := driver.Close(); err != nil {
		t.Fatal(err)
	}
}

func (s *fakeTCPSender) Reset(_ context.Context, _ *tcping.TCPSYNSentReceipt, pkt *tcping.PacketInfo) error {
	s.resetCalls++
	s.resetPacket = pkt
	return nil
}

func (s *fakeTCPSender) GetPackets() <-chan *tcping.PacketInfo { return s.packets }

func (s *fakeTCPSender) Close() error {
	s.closed++
	close(s.packets)
	return nil
}

func serializeSYNACK(t *testing.T, ack uint32) []byte {
	t.Helper()
	tcp := &layers.TCP{SrcPort: 443, DstPort: 12345, Seq: 2000, Ack: ack, SYN: true, ACK: true, DataOffset: 5}
	buffer := gopacket.NewSerializeBuffer()
	if err := gopacket.SerializeLayers(buffer, gopacket.SerializeOptions{FixLengths: true}, tcp); err != nil {
		t.Fatal(err)
	}
	return buffer.Bytes()
}

func TestTCPDriverCorrelatesAndResetsMatchingSYNACK(t *testing.T) {
	sender := newFakeTCPSender()
	driver := NewTCP(context.Background(), sender, 443, nil)
	remoteIP := net.ParseIP("198.51.100.2")
	prepared, err := driver.Prepare(probe.Request{Protocol: probe.ProtocolTCPSYN, Seq: 1, TTL: 64, Dst: net.IPAddr{IP: remoteIP}, DstPort: 443})
	if err != nil {
		t.Fatal(err)
	}
	pkt := &tcping.PacketInfo{
		SrcIP: remoteIP, DstIP: sender.receipt.SrcIP,
		Payload: serializeSYNACK(t, sender.receipt.Request.Seq+1),
	}
	sender.packets <- pkt
	select {
	case response := <-driver.Responses():
		if response.Key != prepared.Key || !response.LastHop {
			t.Fatalf("unexpected response: %+v", response)
		}
		if err := response.OnMatched(prepared.State); err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("SYN-ACK was not correlated")
	}
	if sender.resetCalls != 1 || sender.resetPacket == nil {
		t.Fatalf("RST calls = %d", sender.resetCalls)
	}
	if sender.resetPacket.TCP == nil || !sender.resetPacket.TCP.SYN || !sender.resetPacket.TCP.ACK {
		t.Fatal("reset was triggered by the wrong packet")
	}
	if err := driver.Close(); err != nil {
		t.Fatal(err)
	}
	if sender.closed != 1 {
		t.Fatalf("sender close calls = %d", sender.closed)
	}
}
