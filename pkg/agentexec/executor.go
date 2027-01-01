// Package agentexec executes persistent Tasks through the existing hub-agent probe protocol.
package agentexec

import (
	"context"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/internetworklab/cloudping/pkg/handler"
	"github.com/internetworklab/cloudping/pkg/nodereg"
	"github.com/internetworklab/cloudping/pkg/pinger"
	"github.com/internetworklab/cloudping/pkg/task"
)

type Executor struct {
	Store                   task.Store
	ConnRegistry            *nodereg.ConnRegistry
	Resolver                *net.Resolver
	AgentResolver           *string
	OutOfRespondRangePolicy handler.OutOfRespondRangePolicy
	MinPktInterval          *time.Duration
	MaxPktTimeout           *time.Duration
	PktCountClamp           *int
	Now                     func() time.Time
}

func (e *Executor) now() time.Time {
	if e.Now != nil {
		return e.Now().UTC()
	}
	return time.Now().UTC()
}

func validation(field, message string) error {
	return &task.ValidationError{Field: field, Message: message}
}

// NormalizeSpec applies hub policy before the immutable Task plan is built.
func (e *Executor) NormalizeSpec(ctx context.Context, kind task.Kind, spec task.Spec) (task.Spec, error) {
	if err := ctx.Err(); err != nil {
		return task.Spec{}, err
	}
	if kind != task.KindPing && kind != task.KindTraceroute && kind != task.KindDNS {
		return spec, nil
	}
	if kind != task.KindDNS {
		if spec.L4PacketType == "" {
			spec.L4PacketType = "icmp"
		}
		if kind == task.KindTraceroute && spec.L4PacketType == "tcp" {
			return task.Spec{}, validation("spec.l4_packet_type", "agent executor does not support TCP traceroute")
		}
		if spec.L4PacketType != "icmp" && spec.L4PacketType != "udp" && spec.L4PacketType != "tcp" {
			return task.Spec{}, validation("spec.l4_packet_type", "agent executor supports icmp, udp or tcp")
		}
	}
	if spec.PreferV4 && spec.PreferV6 {
		return task.Spec{}, validation("spec", "prefer_v4 and prefer_v6 are mutually exclusive")
	}
	if spec.Count == 0 {
		spec.Count = 1
	}
	if spec.IntervalMS == 0 {
		spec.IntervalMS = 1000
	}
	if spec.PacketTimeoutMS == 0 {
		spec.PacketTimeoutMS = 3000
	}
	if kind == task.KindTraceroute {
		if spec.FirstTTL == 0 {
			spec.FirstTTL = 1
		}
		if spec.MaxHops == 0 {
			spec.MaxHops = 30
		}
		if spec.MaxHops > 64 {
			return task.Spec{}, validation("spec.max_hops", "existing agent AutoTTL protocol supports at most 64 hops")
		}
	}
	if e.MinPktInterval != nil {
		minimum := int(e.MinPktInterval.Milliseconds())
		if minimum > 0 && spec.IntervalMS < minimum {
			spec.IntervalMS = minimum
		}
	}
	if e.MaxPktTimeout != nil {
		maximum := int(e.MaxPktTimeout.Milliseconds())
		if maximum > 0 && spec.PacketTimeoutMS > maximum {
			spec.PacketTimeoutMS = maximum
		}
	}
	if e.PktCountClamp != nil {
		if *e.PktCountClamp < 1 {
			return task.Spec{}, validation("spec.count", "hub packet count clamp must be positive")
		}
		if spec.Count > *e.PktCountClamp {
			spec.Count = *e.PktCountClamp
		}
	}
	checked, err := task.NewTask("normalization-check", task.Owner{OwnerID: "subject:normalization", Subject: "normalization"}, kind, spec, nil, time.Now())
	if err != nil {
		return task.Spec{}, err
	}
	return checked.Spec, nil
}

func (e *Executor) remotePinger(ctx context.Context, created task.Task, cell task.Cell, totalPkts int, ttl pinger.TTLGenerator) (pinger.Pinger, bool, error) {
	source, target, err := planEndpoints(created, cell)
	if err != nil {
		return nil, false, err
	}
	capabilities := []string{nodereg.AttributeKeyPingCapability}
	if created.Plan.Effective.L4PacketType == "tcp" {
		capabilities = append(capabilities, nodereg.AttributeKeySupportTCP)
	}
	registration := handler.GetConnWithCapabilitiesForSubject(e.ConnRegistry, source.NodeName, created.Owner.Subject, capabilities...)
	if registration == nil {
		return nil, false, e.appendCellError(ctx, created, cell, cellError(
			"agent_unavailable", "the source agent is unavailable or lacks the required ping protocol capability", "hub", "platform", "confirmed", "scheduling", "unknown"))
	}
	resolver := e.Resolver
	if resolver == nil {
		resolver = net.DefaultResolver
	}
	policyTarget := target.Input
	if created.Plan.Effective.L4PacketType == "tcp" {
		host, _, splitErr := net.SplitHostPort(target.Input)
		if splitErr != nil {
			return nil, false, fmt.Errorf("invalid planned TCP target %q: %w", target.Input, splitErr)
		}
		policyTarget = host
	}
	if !handler.CheckRemotePingerPolicy(ctx, registration, policyTarget, resolver, e.OutOfRespondRangePolicy) {
		return nil, false, e.appendCellError(ctx, created, cell, cellError(
			"target_policy_denied", "the target is outside the source agent response range", "hub", "requester", "confirmed", "validation", "no"))
	}
	var count *int
	if totalPkts > 0 {
		count = &totalPkts
	}
	request := pinger.SimplePingRequest{
		From: []string{source.NodeName}, Targets: []string{target.Input}, TotalPkts: count,
		IntvMilliseconds: created.Plan.Effective.IntervalMS, PktTimeoutMilliseconds: created.Plan.Effective.PacketTimeoutMS,
		TTL: ttl, Resolver: e.AgentResolver,
	}
	protocol := pinger.L4PacketTypeOption(created.Plan.Effective.L4PacketType)
	request.L4PacketType = &protocol
	if created.Spec.PreferV4 {
		value := true
		request.PreferV4 = &value
	}
	if created.Spec.PreferV6 {
		value := true
		request.PreferV6 = &value
	}
	remote, usable := handler.NewRemotePinger(registration, request)
	if !usable {
		return nil, false, e.appendCellError(ctx, created, cell, cellError(
			"agent_transport_unavailable", "the source agent has no connected WebRTC backhaul", "hub", "platform", "confirmed", "scheduling", "unknown"))
	}
	return remote, true, nil
}

func (e *Executor) executeCell(ctx context.Context, created task.Task, cell task.Cell) error {
	switch created.Kind {
	case task.KindPing:
		return e.executePingCell(ctx, created, cell)
	case task.KindTraceroute:
		return e.executeTracerouteCell(ctx, created, cell)
	case task.KindDNS:
		return e.executeDNSCell(ctx, created, cell)
	default:
		return fmt.Errorf("agent executor does not support task kind %q", created.Kind)
	}
}

func (e *Executor) Execute(ctx context.Context, created task.Task) error {
	if e == nil || e.Store == nil {
		return fmt.Errorf("agent executor store is required")
	}
	if _, err := task.TransitionTask(ctx, e.Store, created.TaskID, task.StatusRunning, nil); err != nil {
		return err
	}
	workerCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	var workers sync.WaitGroup
	errors := make(chan error, len(created.Plan.Cells))
	for _, cell := range created.Plan.Cells {
		workers.Add(1)
		go func(cell task.Cell) {
			defer workers.Done()
			if err := e.executeCell(workerCtx, created, cell); err != nil {
				errors <- fmt.Errorf("execute cell %s: %w", cell.CellKey, err)
				cancel()
			}
		}(cell)
	}
	workers.Wait()
	close(errors)
	if err := <-errors; err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := task.TransitionTask(ctx, e.Store, created.TaskID, task.StatusCompleted, nil)
	return err
}

func waitBetweenRounds(ctx context.Context, interval time.Duration) error {
	timer := time.NewTimer(interval)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}
