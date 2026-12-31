package tcping

import (
	"context"
	"encoding/binary"
	"fmt"
	"log"
	"net"
	"strconv"
	"sync"
	"time"

	"github.com/google/gopacket"
	"github.com/google/gopacket/layers"
	pkgipinfo "github.com/internetworklab/cloudping/pkg/ipinfo"
	pkgutils "github.com/internetworklab/cloudping/pkg/utils"
	"golang.org/x/net/ipv4"
	"golang.org/x/net/ipv6"
)

type TCPSYNSenderHook func(ctx context.Context, srcIP net.IP, srcPort int, dstIP net.IP, dstPort int, nBytes int)

type TCPSYNSenderConfig struct {
	OnSent TCPSYNSenderHook
}

type PacketInfo struct {
	// for receiving packets, this would be the ip address of the sender (i.e. the one who sent us the packet)
	SrcIP   net.IP
	DstIP   net.IP
	Payload []byte
	TCP     *layers.TCP
	TTL     int

	// defined as IP packet total len, i.e., size of ip header + size of ip payload
	Size int

	// for receiving packets, this would be the size of the tcp header (i.e. the data_offset field value * 4)
	TCPHeaderLen *int

	// for receiving packets, this would be the mss option value announced by the sender
	MSS *int

	// for receiving packets, this would be the rdns of the peer (that is, the SrcIP)
	PeerRDNS          []string
	PeerASN           *string
	PeerISP           *string
	PeerLocation      *string
	PeerExactLocation *pkgipinfo.ExactLocation
	PeerIPInfo        *pkgipinfo.BasicIPInfo
}

func (pktInfo *PacketInfo) String() string {
	from := net.JoinHostPort(pktInfo.SrcIP.String(), strconv.Itoa(int(pktInfo.TCP.SrcPort)))
	to := net.JoinHostPort(pktInfo.DstIP.String(), strconv.Itoa(int(pktInfo.TCP.DstPort)))
	return fmt.Sprintf("%s -> %s", from, to)
}

type FilterRequirements struct {
	SYN     *bool
	ACK     *bool
	SrcPort *int
}

// MatchPacket decodes one TCP packet without introducing a filtering goroutine.
func MatchPacket(pktInfo *PacketInfo, requirements *FilterRequirements) (*PacketInfo, bool) {
	if pktInfo == nil {
		return nil, false
	}
	packet := gopacket.NewPacket(pktInfo.Payload, layers.LayerTypeTCP, gopacket.Default)
	tcpLayer := packet.Layer(layers.LayerTypeTCP)
	if tcpLayer == nil {
		return nil, false
	}
	tcp, ok := tcpLayer.(*layers.TCP)
	if !ok || tcp == nil {
		return nil, false
	}
	if requirements.SYN != nil && tcp.SYN != *requirements.SYN {
		return nil, false
	}
	if requirements.ACK != nil && tcp.ACK != *requirements.ACK {
		return nil, false
	}
	if requirements.SrcPort != nil && int(tcp.SrcPort) != *requirements.SrcPort {
		return nil, false
	}
	newPacket := new(PacketInfo)
	*newPacket = *pktInfo
	newPacket.TCP = tcp
	dataOffset := int(tcp.DataOffset) * 4
	newPacket.TCPHeaderLen = &dataOffset
	for _, opt := range tcp.Options {
		if opt.OptionType == layers.TCPOptionKindMSS && len(opt.OptionData) == 2 {
			mss := int(binary.BigEndian.Uint16(opt.OptionData))
			newPacket.MSS = &mss
		}
	}
	return newPacket, true
}

type TCPSYNSentReceipt struct {
	// it's the packet seq, not tcp seq, the numeric sequence of the packet that was sent
	Seq int

	SrcIP       net.IP
	SrcPort     int
	Request     *TCPSYNRequest
	SentAt      time.Time
	ReceivedAt  time.Time
	ReceivedPkt *PacketInfo
	RTT         time.Duration
	SentTTL     int

	listener    net.Listener
	ipv4Header  *ipv4.Header
	ipv6Control *ipv6.ControlMessage
	frame       []byte
	releaseOnce sync.Once
}

// TrackerEventType is retained as the public result discriminator used by the
// existing Agent enrichment path. It no longer has a separate tracker behind it.
type TrackerEventType string

const (
	TrackerEVTimeout  TrackerEventType = "timeout"
	TrackerEVReceived TrackerEventType = "received"
)

type TrackerEvent struct {
	Type    TrackerEventType
	Details *TCPSYNSentReceipt
}

func NewTCPSYNSentReceipt(request *TCPSYNRequest) *TCPSYNSentReceipt {
	return &TCPSYNSentReceipt{Request: request}
}

// Release frees the source port reserved for this probe.
func (receipt *TCPSYNSentReceipt) Release() {
	receipt.releaseOnce.Do(func() {
		if receipt.listener != nil {
			_ = receipt.listener.Close()
		}
	})
}

func synKey(srcIP net.IP, srcPort int, dstIP net.IP, dstPort int, ack uint32) string {
	source := net.JoinHostPort(srcIP.String(), strconv.Itoa(srcPort))
	destination := net.JoinHostPort(dstIP.String(), strconv.Itoa(dstPort))
	return fmt.Sprintf("%s|%s|%d", source, destination, ack)
}

// SYNRequestKey correlates a request with the expected SYN-ACK acknowledgement.
func SYNRequestKey(receipt *TCPSYNSentReceipt) string {
	if receipt == nil || receipt.Request == nil {
		return ""
	}
	return synKey(receipt.SrcIP, receipt.SrcPort, receipt.Request.DstIP, receipt.Request.DstPort, receipt.Request.Seq+1)
}

// SYNResponseKey accepts only SYN-ACK packets and correlates their ACK number.
func SYNResponseKey(pkt *PacketInfo) (string, bool) {
	if pkt == nil || pkt.TCP == nil || !pkt.TCP.SYN || !pkt.TCP.ACK {
		return "", false
	}
	return synKey(pkt.DstIP, int(pkt.TCP.DstPort), pkt.SrcIP, int(pkt.TCP.SrcPort), pkt.TCP.Ack), true
}

func (receipt *TCPSYNSentReceipt) String() string {
	from := net.JoinHostPort(receipt.SrcIP.String(), strconv.Itoa(receipt.SrcPort))
	to := net.JoinHostPort(receipt.Request.DstIP.String(), strconv.Itoa(receipt.Request.DstPort))
	return fmt.Sprintf("at %s, seq %d, %s -> %s", receipt.SentAt.Format(time.RFC3339Nano), receipt.Seq, from, to)
}

const defaultTTL int = 64

type TCPSYNRequest struct {
	DstIP   net.IP
	DstPort int
	Timeout time.Duration
	TTL     *int
	Seq     uint32
	Ack     uint32
	Window  uint16
}

// getSrcIP determines the source address the kernel would pick for packets
// sent to dstIP. It does so by "connecting" a UDP socket to dstIP: no packet
// is actually sent, the kernel only performs a route lookup and binds the
// socket to the source address of the selected route.
func getSrcIP(dstIP net.IP) (net.IP, error) {
	network := "udp4"
	if dstIP.To4() == nil {
		network = "udp6"
	}

	// the destination port is arbitrary, UDP connect() sends nothing
	conn, err := net.DialUDP(network, nil, &net.UDPAddr{IP: dstIP, Port: 53})
	if err != nil {
		return nil, fmt.Errorf("failed to determine route to %s: %w", dstIP.String(), err)
	}
	defer conn.Close()

	srcAddr, ok := conn.LocalAddr().(*net.UDPAddr)
	if !ok {
		return nil, fmt.Errorf("unexpected local address type %T for route to %s", conn.LocalAddr(), dstIP.String())
	}
	if srcAddr.IP == nil || srcAddr.IP.IsUnspecified() {
		return nil, fmt.Errorf("no route found for %s", dstIP.String())
	}

	return srcAddr.IP, nil
}

func buildTCPHdr6(srcIP net.IP, srcPort int, dstIP net.IP, dstPort int, ttl int, syn bool, rst bool, seq uint32, ack uint32) (*ipv6.ControlMessage, []byte, error) {
	ipProto := layers.IPProtocolTCP

	hdrLayer := &layers.IPv6{
		SrcIP:      srcIP,
		DstIP:      dstIP,
		HopLimit:   uint8(ttl),
		NextHeader: ipProto,
	}

	tcpLayer := &layers.TCP{
		SrcPort:    layers.TCPPort(srcPort),
		DstPort:    layers.TCPPort(dstPort),
		Seq:        seq,
		Ack:        ack,
		SYN:        syn,
		RST:        rst,
		DataOffset: uint8(tcpHdrLenNWords),
	}

	tcpLayer.SetNetworkLayerForChecksum(hdrLayer)
	buf := gopacket.NewSerializeBuffer()
	opts := gopacket.SerializeOptions{
		ComputeChecksums: true,
	}
	if err := gopacket.SerializeLayers(buf, opts, tcpLayer); err != nil {
		return nil, nil, fmt.Errorf("failed to serialize tcp layer: %v", err)
	}
	wb := buf.Bytes()
	wcm := &ipv6.ControlMessage{}
	wcm.Src = srcIP
	return wcm, wb, nil
}

func buildTCPHdr(srcIP net.IP, srcPort int, dstIP net.IP, dstPort int, ttl int, syn bool, rst bool, seq uint32, ack uint32, window uint16) (*ipv4.Header, []byte, error) {
	ipProto := layers.IPProtocolTCP
	var flags layers.IPv4Flag
	flags = flags | layers.IPv4DontFragment

	hdrLayer := &layers.IPv4{
		SrcIP:    srcIP,
		DstIP:    dstIP,
		TTL:      uint8(ttl),
		Protocol: ipProto,
		Flags:    flags,
	}

	tcpLayer := &layers.TCP{
		SrcPort:    layers.TCPPort(srcPort),
		DstPort:    layers.TCPPort(dstPort),
		Seq:        seq,
		Ack:        ack,
		Window:     window,
		SYN:        syn,
		RST:        rst,
		DataOffset: uint8(tcpHdrLenNWords),
	}

	tcpLayer.SetNetworkLayerForChecksum(hdrLayer)
	buf := gopacket.NewSerializeBuffer()
	opts := gopacket.SerializeOptions{
		ComputeChecksums: true,
	}
	if err := gopacket.SerializeLayers(buf, opts, tcpLayer); err != nil {
		return nil, nil, fmt.Errorf("failed to serialize tcp layer: %v", err)
	}
	wb := buf.Bytes()
	hdr := &ipv4.Header{
		Version:  ipv4.Version,
		Len:      ipv4.HeaderLen,
		TotalLen: ipv4.HeaderLen + len(wb),
		TTL:      ttl,
		Protocol: int(ipProto),
		Dst:      dstIP,
		Flags:    ipv4.HeaderFlags(flags),
	}
	return hdr, wb, nil
}

// length of tcp header, in unit of words (4 bytes)
// so, 5 words means 5 word * 4 bytes/word = 20 bytes
const tcpHdrLenNWords int = 5

type Sender interface {
	Prepare(*TCPSYNRequest) (*TCPSYNSentReceipt, error)
	SendPrepared(context.Context, *TCPSYNSentReceipt) (time.Time, error)
	Reset(context.Context, *TCPSYNSentReceipt, *PacketInfo) error
	GetPackets() <-chan *PacketInfo
	Close() error
}

type TCPSYNSender struct {
	RawConn   *ipv4.RawConn
	listener  net.PacketConn
	OnSent    TCPSYNSenderHook
	done      chan struct{}
	closeOnce sync.Once
}

func (sender *TCPSYNSender) Prepare(request *TCPSYNRequest) (*TCPSYNSentReceipt, error) {
	if request == nil {
		return nil, fmt.Errorf("tcp syn request is required")
	}
	receipt := NewTCPSYNSentReceipt(request)
	srcIP, err := getSrcIP(request.DstIP)
	if err != nil {
		return nil, fmt.Errorf("failed to determine src IP for %s: %w", request.DstIP.String(), err)
	}
	tcpListener, err := net.Listen("tcp", "0.0.0.0:0")
	if err != nil {
		return nil, fmt.Errorf("reserve tcp source port: %w", err)
	}
	receipt.listener = tcpListener
	receipt.SrcIP = srcIP
	receipt.SrcPort = tcpListener.Addr().(*net.TCPAddr).Port
	receipt.SentTTL = defaultTTL
	if request.TTL != nil {
		receipt.SentTTL = *request.TTL
	}
	receipt.ipv4Header, receipt.frame, err = buildTCPHdr(srcIP, receipt.SrcPort, request.DstIP, request.DstPort, receipt.SentTTL, true, false, request.Seq, request.Ack, request.Window)
	if err != nil {
		receipt.Release()
		return nil, fmt.Errorf("failed to build tcp syn: %w", err)
	}
	return receipt, nil
}

func (sender *TCPSYNSender) SendPrepared(ctx context.Context, receipt *TCPSYNSentReceipt) (time.Time, error) {
	if receipt == nil || receipt.ipv4Header == nil {
		return time.Time{}, fmt.Errorf("invalid prepared tcp syn")
	}
	if err := sender.RawConn.WriteTo(receipt.ipv4Header, receipt.frame, nil); err != nil {
		return time.Time{}, fmt.Errorf("failed to write syn to raw connection: %w", err)
	}
	receipt.SentAt = time.Now()
	if sender.OnSent != nil {
		sender.OnSent(ctx, receipt.SrcIP, receipt.SrcPort, receipt.Request.DstIP, receipt.Request.DstPort, len(receipt.frame)+ipv4.HeaderLen)
	}
	return receipt.SentAt, nil
}

func (sender *TCPSYNSender) Reset(ctx context.Context, receipt *TCPSYNSentReceipt, pkt *PacketInfo) error {
	if receipt == nil || pkt == nil || pkt.TCP == nil {
		return fmt.Errorf("invalid tcp syn response")
	}
	hdr, frame, err := buildTCPHdr(pkt.DstIP, int(pkt.TCP.DstPort), pkt.SrcIP, int(pkt.TCP.SrcPort), receipt.SentTTL, false, true, 0, 0, receipt.Request.Window)
	if err != nil {
		return fmt.Errorf("failed to build tcp rst: %w", err)
	}
	if err := sender.RawConn.WriteTo(hdr, frame, nil); err != nil {
		return fmt.Errorf("failed to write rst to raw connection: %w", err)
	}
	if sender.OnSent != nil {
		sender.OnSent(ctx, pkt.DstIP, int(pkt.TCP.DstPort), pkt.SrcIP, int(pkt.TCP.SrcPort), len(frame)+ipv4.HeaderLen)
	}
	return nil
}
func (sender *TCPSYNSender) GetPackets() <-chan *PacketInfo {
	rawConn := sender.RawConn
	rbCh := make(chan *PacketInfo)
	rb := make([]byte, pkgutils.GetMaximumMTU())

	go func() {
		defer close(rbCh)

		for {
			hdr, payload, _, err := rawConn.ReadFrom(rb)
			if err != nil {
				log.Printf("failed to read from raw connection: %v", err)
				return
			}
			if hdr.Version != ipv4.Version {
				continue
			}
			if hdr.Protocol != int(layers.IPProtocolTCP) {
				continue
			}
			pktInfo := new(PacketInfo)
			pktInfo.SrcIP = hdr.Src
			pktInfo.DstIP = hdr.Dst
			pktInfo.Payload = make([]byte, hdr.TotalLen)
			copy(pktInfo.Payload, payload)
			pktInfo.TTL = int(hdr.TTL)
			pktInfo.Size = hdr.TotalLen
			select {
			case rbCh <- pktInfo:
			case <-sender.done:
				return
			}
		}

	}()
	return rbCh
}

func (sender *TCPSYNSender) Close() error {
	var err error
	sender.closeOnce.Do(func() {
		if sender.done != nil {
			close(sender.done)
		}
		err = sender.listener.Close()
	})
	return err
}

type TCPSYNSender6 struct {
	RawConn   *ipv6.PacketConn
	listener  net.PacketConn
	OnSent    TCPSYNSenderHook
	done      chan struct{}
	closeOnce sync.Once
}

func (sender *TCPSYNSender6) Prepare(request *TCPSYNRequest) (*TCPSYNSentReceipt, error) {
	if request == nil {
		return nil, fmt.Errorf("tcp syn request is required")
	}
	receipt := NewTCPSYNSentReceipt(request)
	srcIP, err := getSrcIP(request.DstIP)
	if err != nil {
		return nil, fmt.Errorf("failed to determine src IP for %s: %w", request.DstIP.String(), err)
	}
	tcpListener, err := net.Listen("tcp", "[::]:0")
	if err != nil {
		return nil, fmt.Errorf("reserve tcp source port: %w", err)
	}
	receipt.listener = tcpListener
	receipt.SrcIP = srcIP
	receipt.SrcPort = tcpListener.Addr().(*net.TCPAddr).Port
	receipt.SentTTL = defaultTTL
	if request.TTL != nil {
		receipt.SentTTL = *request.TTL
	}
	receipt.ipv6Control, receipt.frame, err = buildTCPHdr6(srcIP, receipt.SrcPort, request.DstIP, request.DstPort, receipt.SentTTL, true, false, request.Seq, request.Ack)
	if err != nil {
		receipt.Release()
		return nil, fmt.Errorf("failed to build tcp syn: %w", err)
	}
	return receipt, nil
}

func (sender *TCPSYNSender6) SendPrepared(ctx context.Context, receipt *TCPSYNSentReceipt) (time.Time, error) {
	if receipt == nil || receipt.ipv6Control == nil {
		return time.Time{}, fmt.Errorf("invalid prepared tcp syn")
	}
	if _, err := sender.RawConn.WriteTo(receipt.frame, receipt.ipv6Control, &net.IPAddr{IP: receipt.Request.DstIP}); err != nil {
		return time.Time{}, fmt.Errorf("failed to write syn to raw connection: %w", err)
	}
	receipt.SentAt = time.Now()
	if sender.OnSent != nil {
		sender.OnSent(ctx, receipt.SrcIP, receipt.SrcPort, receipt.Request.DstIP, receipt.Request.DstPort, len(receipt.frame)+ipv6.HeaderLen)
	}
	return receipt.SentAt, nil
}

func (sender *TCPSYNSender6) Reset(ctx context.Context, receipt *TCPSYNSentReceipt, pkt *PacketInfo) error {
	if receipt == nil || pkt == nil || pkt.TCP == nil {
		return fmt.Errorf("invalid tcp syn response")
	}
	control, frame, err := buildTCPHdr6(pkt.DstIP, int(pkt.TCP.DstPort), pkt.SrcIP, int(pkt.TCP.SrcPort), receipt.SentTTL, false, true, 0, 0)
	if err != nil {
		return fmt.Errorf("failed to build tcp rst: %w", err)
	}
	if _, err := sender.RawConn.WriteTo(frame, control, &net.IPAddr{IP: pkt.SrcIP}); err != nil {
		return fmt.Errorf("failed to write rst to raw connection: %w", err)
	}
	if sender.OnSent != nil {
		sender.OnSent(ctx, pkt.DstIP, int(pkt.TCP.DstPort), pkt.SrcIP, int(pkt.TCP.SrcPort), len(frame)+ipv6.HeaderLen)
	}
	return nil
}
func (sender *TCPSYNSender6) GetPackets() <-chan *PacketInfo {
	rawConn := sender.RawConn
	rbCh := make(chan *PacketInfo)
	rb := make([]byte, pkgutils.GetMaximumMTU())

	go func() {
		defer close(rbCh)

		if err := rawConn.SetControlMessage(ipv6.FlagHopLimit|ipv6.FlagSrc|ipv6.FlagDst, true); err != nil {
			log.Printf("failed to set control message: %v", err)
			return
		}

		for {
			n, cm, src, err := rawConn.ReadFrom(rb)
			if err != nil {
				log.Printf("failed to read from raw connection: %v", err)
				return
			}

			if cm == nil || cm.Dst == nil {
				continue
			}
			srcIP, ok := src.(*net.IPAddr)
			if !ok {
				log.Printf("failed to cast src to *net.IPAddr")
				continue
			}

			pktInfo := new(PacketInfo)
			pktInfo.SrcIP = srcIP.IP
			pktInfo.DstIP = cm.Dst

			pktInfo.Payload = make([]byte, n)
			copy(pktInfo.Payload, rb[:n])
			pktInfo.TTL = int(cm.HopLimit)
			pktInfo.Size = n + ipv6.HeaderLen
			select {
			case rbCh <- pktInfo:
			case <-sender.done:
				return
			}
		}

	}()
	return rbCh
}

func (sender *TCPSYNSender6) Close() error {
	var err error
	sender.closeOnce.Do(func() {
		if sender.done != nil {
			close(sender.done)
		}
		err = sender.listener.Close()
	})
	return err
}

func NewTCPSYNSender6(ctx context.Context, config *TCPSYNSenderConfig) (*TCPSYNSender6, error) {
	listenConfig := net.ListenConfig{}

	ipProtoTCP := fmt.Sprintf("%d", int(layers.IPProtocolTCP))
	ln, err := listenConfig.ListenPacket(ctx, "ip6:"+ipProtoTCP, "::")
	if err != nil {
		return nil, fmt.Errorf("failed to create raw tcp/ip socket: %v", err)
	}

	log.Printf("listening on %s", ln.LocalAddr().String())

	rawConn := ipv6.NewPacketConn(ln)
	if rawConn == nil {
		_ = ln.Close()
		return nil, fmt.Errorf("failed to create raw connection")
	}

	sender := &TCPSYNSender6{
		RawConn:  rawConn,
		listener: ln,
		done:     make(chan struct{}),
	}
	if config != nil && config.OnSent != nil {
		sender.OnSent = config.OnSent
	}

	return sender, nil
}

func NewTCPSYNSender(ctx context.Context, config *TCPSYNSenderConfig) (*TCPSYNSender, error) {
	listenConfig := net.ListenConfig{}

	ipProtoTCP := fmt.Sprintf("%d", int(layers.IPProtocolTCP))
	ln, err := listenConfig.ListenPacket(ctx, "ip4:"+ipProtoTCP, "0.0.0.0")
	if err != nil {
		return nil, fmt.Errorf("failed to create raw tcp/ip socket: %v", err)
	}

	log.Printf("listening on %s", ln.LocalAddr().String())

	rawConn, err := ipv4.NewRawConn(ln)
	if err != nil {
		_ = ln.Close()
		return nil, fmt.Errorf("failed to create raw connection: %v", err)
	}

	sender := &TCPSYNSender{
		RawConn:  rawConn,
		listener: ln,
		done:     make(chan struct{}),
	}
	if config != nil && config.OnSent != nil {
		sender.OnSent = config.OnSent
	}

	return sender, nil
}
