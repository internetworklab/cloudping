package cli

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/internetworklab/cloudping/pkg/task"
)

type routeRecord struct {
	sourceID string
	cellKey  string
	sample   int64
	hop      int
	event    task.TaskEvent
	payload  task.ProbePayload
}

func routeRecordFromEvent(event task.TaskEvent) (routeRecord, error) {
	payload, err := decodeProbePayload(event, "probe.traceroute.hop.v1")
	if err != nil {
		return routeRecord{}, err
	}
	if event.Source == nil || event.Cell == nil || event.Outcome == nil || event.Cell.CellKey == "" || event.Cell.SampleSeq < 1 || payload.Hop < 1 {
		return routeRecord{}, fmt.Errorf("route event is missing source, cell, outcome or valid hop")
	}
	if len(payload.Replies) > 0 {
		if len(payload.RTTNS) != len(payload.Replies) {
			return routeRecord{}, fmt.Errorf("route event reply/RTT cardinality mismatch: %d replies, %d RTTs", len(payload.Replies), len(payload.RTTNS))
		}
		for index, reply := range payload.Replies {
			if strings.TrimSpace(reply.Peer) == "" || payload.RTTNS[index] <= 0 {
				return routeRecord{}, fmt.Errorf("route event reply %d is missing a peer or positive RTT", index)
			}
		}
	} else if event.Outcome.Status == "ok" {
		return routeRecord{}, fmt.Errorf("successful route event is missing RTT or reply")
	}
	return routeRecord{
		sourceID: event.Source.SourceID, cellKey: event.Cell.CellKey, sample: event.Cell.SampleSeq,
		hop: payload.Hop, event: event, payload: payload,
	}, nil
}

type routeOperationKey struct {
	cellKey string
	sample  int64
}

type routeOperation struct {
	replied  bool
	timedOut bool
	lastSeq  int64
}

type routePeer struct {
	address   string
	rdns      string
	asn       string
	isp       string
	location  string
	city      string
	country   string
	countryCC string
	lastSeq   int64
	received  int
	lastRTT   float64
	minRTT    float64
	maxRTT    float64
	totalRTT  float64
}

type routeHop struct {
	operations map[routeOperationKey]*routeOperation
	peers      map[string]*routePeer
}

type routeIssue struct {
	sample int64
	hop    int
	text   string
}

type routeSource struct {
	hops   map[int]*routeHop
	issues []routeIssue
}

type routeModel struct {
	sources map[string]*routeSource
}

func newRouteModel(created task.Task) *routeModel {
	model := &routeModel{sources: make(map[string]*routeSource, len(created.Plan.Sources))}
	for _, source := range created.Plan.Sources {
		model.sources[source.SourceID] = &routeSource{hops: make(map[int]*routeHop)}
	}
	return model
}

func (m *routeModel) Add(record routeRecord) error {
	source := m.sources[record.sourceID]
	if source == nil {
		return fmt.Errorf("route event refers to unknown source %q", record.sourceID)
	}
	status := record.event.Outcome.Status
	if status != "ok" && status != "timeout" {
		message := status
		if record.event.Error != nil && record.event.Error.Message != "" {
			message = record.event.Error.Message
		}
		source.issues = append(source.issues, routeIssue{sample: record.sample, hop: record.hop, text: message})
	}
	if len(record.payload.Replies) == 0 && status != "timeout" {
		return nil
	}
	hop := source.hops[record.hop]
	if hop == nil {
		hop = &routeHop{operations: make(map[routeOperationKey]*routeOperation), peers: make(map[string]*routePeer)}
		source.hops[record.hop] = hop
	}
	key := routeOperationKey{cellKey: record.cellKey, sample: record.sample}
	operation := hop.operations[key]
	if operation == nil {
		operation = &routeOperation{}
		hop.operations[key] = operation
	}
	operation.lastSeq = record.event.StreamSeq
	if status == "timeout" {
		operation.timedOut = true
	}
	if len(record.payload.Replies) > 0 {
		operation.replied = true
	}
	for index, reply := range record.payload.Replies {
		peer := hop.peers[reply.Peer]
		if peer == nil {
			peer = &routePeer{address: reply.Peer}
			hop.peers[reply.Peer] = peer
		}
		peer.lastSeq = record.event.StreamSeq
		mergeRoutePeerMetadata(peer, reply)
		rttMS := float64(record.payload.RTTNS[index]) / 1e6
		peer.received++
		peer.lastRTT = rttMS
		if peer.received == 1 || rttMS < peer.minRTT {
			peer.minRTT = rttMS
		}
		if peer.received == 1 || rttMS > peer.maxRTT {
			peer.maxRTT = rttMS
		}
		peer.totalRTT += rttMS
	}
	return nil
}

func mergeRoutePeerMetadata(peer *routePeer, reply task.ProbeReply) {
	merge := func(destination *string, value string) {
		if strings.TrimSpace(value) != "" {
			*destination = strings.TrimSpace(value)
		}
	}
	merge(&peer.rdns, reply.RDNS)
	merge(&peer.asn, reply.ASN)
	merge(&peer.isp, reply.ISP)
	merge(&peer.location, reply.Location)
	merge(&peer.city, reply.City)
	merge(&peer.country, reply.Country)
	merge(&peer.countryCC, reply.CountryCode)
}

type routeHopStats struct {
	received    int
	transmitted int
}

func (h *routeHop) stats() routeHopStats {
	stats := routeHopStats{transmitted: len(h.operations)}
	for _, operation := range h.operations {
		if operation.replied {
			stats.received++
		}
	}
	return stats
}

func (h *routeHop) latestTimeout() bool {
	var latestKey routeOperationKey
	var latest *routeOperation
	for key, operation := range h.operations {
		if latest == nil || key.sample > latestKey.sample || (key.sample == latestKey.sample && operation.lastSeq > latest.lastSeq) {
			latestKey = key
			latest = operation
		}
	}
	if latest == nil || latest.replied || !latest.timedOut {
		return false
	}
	return true
}

func (h *routeHop) orderedPeers() []*routePeer {
	peers := make([]*routePeer, 0, len(h.peers))
	for _, peer := range h.peers {
		peers = append(peers, peer)
	}
	sort.Slice(peers, func(i, j int) bool {
		if peers[i].lastSeq != peers[j].lastSeq {
			return peers[i].lastSeq > peers[j].lastSeq
		}
		return peers[i].address < peers[j].address
	})
	return peers
}

func formatRouteRTT(value float64) string {
	return strconv.FormatFloat(value, 'f', 1, 64)
}

func routeRTTCell(peer *routePeer) string {
	if peer.received == 0 {
		return "-"
	}
	average := peer.totalRTT / float64(peer.received)
	return fmt.Sprintf("%sms %s/%s/%sms",
		formatRouteRTT(peer.lastRTT), formatRouteRTT(peer.minRTT), formatRouteRTT(average), formatRouteRTT(peer.maxRTT))
}

func routeNetworkCell(peer *routePeer) string {
	return strings.TrimSpace(peer.asn + " " + peer.isp)
}

func routeLocationCell(peer *routePeer) string {
	country := peer.countryCC
	if country == "" {
		country = peer.country
	}
	if peer.city != "" || country != "" {
		if peer.city == "" {
			return country
		}
		if country == "" {
			return peer.city
		}
		return peer.city + "," + country
	}
	return peer.location
}

func routePeerName(peer *routePeer) string {
	name := peer.rdns
	if name == "" {
		name = peer.address
	}
	return name
}

func routeStatsCell(stats routeHopStats) string {
	loss := 0.0
	if stats.transmitted > 0 {
		loss = float64(stats.transmitted-stats.received) * 100 / float64(stats.transmitted)
	}
	return fmt.Sprintf("%d/%d/%.0f%%", stats.received, stats.transmitted, loss)
}

func routeTable(source *routeSource) textTable {
	table := textTable{Columns: []textTableColumn{
		{MinWidth: 1},
		{MinWidth: 8},
		{MinWidth: 16},
		{MinWidth: 12},
	}}
	table.Rows = append(table.Rows,
		textTableRow{Cells: []string{"Hop", "Peer", "RTTs (Last Min/Avg/Max)", "Stats (Rx/Tx/Loss)"}},
		textTableRow{Cells: []string{"", "(IP address)", "ASN Network", "City,Country"}},
		textTableRow{},
	)
	hops := make([]int, 0, len(source.hops))
	for number := range source.hops {
		hops = append(hops, number)
	}
	sort.Ints(hops)
	for _, number := range hops {
		hop := source.hops[number]
		stats := hop.stats()
		rowsBefore := len(table.Rows)
		firstRow := true
		appendPeerRows := func(primary, secondary, rtts, network, location string) {
			hopCell, statsCell := "", ""
			if firstRow {
				hopCell = strconv.Itoa(number) + "."
				statsCell = routeStatsCell(stats)
				firstRow = false
			}
			table.Rows = append(table.Rows,
				textTableRow{Cells: []string{hopCell, primary, rtts, statsCell}},
				textTableRow{Cells: []string{"", secondary, network, location}},
			)
		}
		if hop.latestTimeout() {
			appendPeerRows("[TIMEOUT]", "(*)", "-", "", "")
		}
		for _, peer := range hop.orderedPeers() {
			appendPeerRows(routePeerName(peer), "("+peer.address+")", routeRTTCell(peer), routeNetworkCell(peer), routeLocationCell(peer))
		}
		if len(table.Rows) > rowsBefore {
			table.Rows = append(table.Rows, textTableRow{})
		}
	}
	return table
}
