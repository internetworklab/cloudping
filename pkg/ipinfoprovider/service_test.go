package ipinfoprovider

import (
	"context"
	"encoding/binary"
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/internetworklab/cloudping/pkg/ipinfo"
)

type staticAdapter struct {
	info *ipinfo.BasicIPInfo
	err  error
}

func (adapter staticAdapter) GetName() string { return "static" }
func (adapter staticAdapter) GetIPInfo(context.Context, string) (*ipinfo.BasicIPInfo, error) {
	return adapter.info, adapter.err
}

func startPTRServer(t *testing.T) (*net.Resolver, func()) {
	t.Helper()
	packetConn, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		buffer := make([]byte, 4096)
		for {
			n, peer, err := packetConn.ReadFrom(buffer)
			if err != nil {
				return
			}
			request := buffer[:n]
			if len(request) < 18 {
				continue
			}
			offset := 12
			for offset < len(request) {
				length := int(request[offset])
				offset++
				if length == 0 {
					break
				}
				if length&0xc0 != 0 || offset+length > len(request) {
					offset = len(request)
					break
				}
				offset += length
			}
			if offset+4 > len(request) || binary.BigEndian.Uint16(request[offset:offset+2]) != 12 {
				continue
			}
			questionEnd := offset + 4
			response := []byte{request[0], request[1], 0x84, request[3] & 0x01, 0, 1, 0, 1, 0, 0, 0, 0}
			response = append(response, request[12:questionEnd]...)
			response = append(response, 0xc0, 0x0c, 0, 12, 0, 1, 0, 0, 0, 60)
			rdata := []byte{4, 'h', 'o', 's', 't', 7, 'e', 'x', 'a', 'm', 'p', 'l', 'e', 0}
			response = binary.BigEndian.AppendUint16(response, uint16(len(rdata)))
			response = append(response, rdata...)
			_, _ = packetConn.WriteTo(response, peer)
		}
	}()
	resolver := &net.Resolver{PreferGo: true, Dial: func(ctx context.Context, _, _ string) (net.Conn, error) {
		var dialer net.Dialer
		return dialer.DialContext(ctx, "udp", packetConn.LocalAddr().String())
	}}
	return resolver, func() {
		_ = packetConn.Close()
		<-done
	}
}

func TestServiceCombinesAdapterAndRDNSWithoutMutatingCachedInfo(t *testing.T) {
	resolver, closeDNS := startPTRServer(t)
	defer closeDNS()
	city := "Vienna"
	shared := &ipinfo.BasicIPInfo{ISP: "shared", City: &city}
	service := &Service{Adapter: staticAdapter{info: shared}, Resolver: resolver}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	result, err := service.Lookup(ctx, "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if result == shared || result.ISP != "shared" || len(result.RDNS) != 1 || result.RDNS[0] != "host.example." {
		t.Fatalf("combined result = %+v", result)
	}
	if len(shared.RDNS) != 0 {
		t.Fatal("service mutated the adapter's shared cached value")
	}
	*result.City = "changed"
	if city != "Vienna" {
		t.Fatal("optional fields still alias the adapter value")
	}
}

func TestServiceAdapterErrorIsProviderFailure(t *testing.T) {
	service := &Service{Adapter: staticAdapter{err: fmt.Errorf("upstream failed")}}
	if _, err := service.Lookup(context.Background(), "192.0.2.1"); err == nil {
		t.Fatal("adapter error was converted into not-found")
	}
}

func TestServiceWithoutResolverPreservesAdapterRDNS(t *testing.T) {
	shared := &ipinfo.BasicIPInfo{RDNS: []string{"provider-supplied.example"}}
	service := &Service{Adapter: staticAdapter{info: shared}}
	result, err := service.Lookup(context.Background(), "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if result == shared {
		t.Fatal("service returned the adapter's shared value instead of a clone")
	}
	if len(result.RDNS) != 1 || result.RDNS[0] != "provider-supplied.example" {
		t.Fatalf("adapter RDNS was lost without a resolver: %+v", result)
	}
	if len(shared.RDNS) != 1 || shared.RDNS[0] != "provider-supplied.example" {
		t.Fatalf("service mutated adapter RDNS: %+v", shared)
	}
}
