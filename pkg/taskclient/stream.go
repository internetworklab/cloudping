package taskclient

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"

	"github.com/internetworklab/cloudping/pkg/task"
)

type Transport string

const (
	TransportAuto   Transport = "auto"
	TransportWebRTC Transport = "webrtc"
	TransportNDJSON Transport = "ndjson"
)

type SubscribeReport struct {
	UsedTransports []Transport
	LastStreamSeq  int64
}

type SubscribeProgress struct {
	OnStart func(Transport)
	OnReady func(Transport)
}

func (p SubscribeProgress) start(transport Transport) {
	if p.OnStart != nil {
		p.OnStart(transport)
	}
}

func (p SubscribeProgress) ready(transport Transport) {
	if p.OnReady != nil {
		p.OnReady(transport)
	}
}

type HandlerError struct {
	Err error
}

func (e *HandlerError) Error() string { return "render task event: " + e.Err.Error() }
func (e *HandlerError) Unwrap() error { return e.Err }

type streamConsumer struct {
	taskID string
	next   int64
	handle func(task.StreamMessage) error
}

func newStreamConsumer(taskID string, after int64, handle func(task.StreamMessage) error) *streamConsumer {
	return &streamConsumer{taskID: taskID, next: after + 1, handle: handle}
}

func (c *streamConsumer) accept(message task.StreamMessage) (ack *int64, end bool, err error) {
	if message.TaskID != c.taskID {
		return nil, false, fmt.Errorf("stream task ID %q does not match %q", message.TaskID, c.taskID)
	}
	switch message.MessageType {
	case "stream.ready.v1":
		if message.NextStreamSeq == nil || *message.NextStreamSeq != c.next {
			return nil, false, fmt.Errorf("stream ready next cursor does not match %d", c.next)
		}
		return nil, false, nil
	case "event.v1":
		if message.Event == nil {
			return nil, false, fmt.Errorf("event message has no event")
		}
		sequence := message.Event.StreamSeq
		if sequence < c.next {
			return nil, false, nil
		}
		if sequence > c.next {
			return nil, false, fmt.Errorf("committed stream gap: got seq %d, want %d", sequence, c.next)
		}
		if err := c.handle(message); err != nil {
			return nil, false, &HandlerError{Err: err}
		}
		c.next++
		return &sequence, false, nil
	case "stream.end.v1":
		if message.LatestStreamSeq == nil || *message.LatestStreamSeq != c.next-1 {
			return nil, false, fmt.Errorf("stream end watermark does not match contiguous cursor %d", c.next-1)
		}
		return nil, true, nil
	case "stream.error.v1":
		return nil, false, fmt.Errorf("stream error %s (resume from %d): %s", message.Code, pointerValue(message.ResumeFromStreamSeq), message.Message)
	case "stream.heartbeat.v1", "stream.pong.v1":
		return nil, false, nil
	default:
		return nil, false, fmt.Errorf("unexpected server stream message %q", message.MessageType)
	}
}

func pointerValue(value *int64) int64 {
	if value == nil {
		return 0
	}
	return *value
}

func (c *Client) Subscribe(ctx context.Context, taskID string, transport Transport, handle func(task.StreamMessage) error) (SubscribeReport, error) {
	return c.SubscribeWithProgress(ctx, taskID, transport, handle, SubscribeProgress{})
}

func (c *Client) SubscribeWithProgress(ctx context.Context, taskID string, transport Transport, handle func(task.StreamMessage) error, progress SubscribeProgress) (SubscribeReport, error) {
	if transport != TransportAuto && transport != TransportWebRTC && transport != TransportNDJSON {
		return SubscribeReport{}, fmt.Errorf("transport must be auto, webrtc or ndjson")
	}
	consumer := newStreamConsumer(taskID, 0, handle)
	report := SubscribeReport{UsedTransports: []Transport{}}
	var rtcErr error
	if transport == TransportAuto || transport == TransportWebRTC {
		report.UsedTransports = append(report.UsedTransports, TransportWebRTC)
		progress.start(TransportWebRTC)
		rtcErr = c.subscribeWebRTC(ctx, taskID, consumer, func() { progress.ready(TransportWebRTC) })
		if rtcErr == nil {
			report.LastStreamSeq = consumer.next - 1
			return report, nil
		}
		var handlerErr *HandlerError
		if errors.As(rtcErr, &handlerErr) || ctx.Err() != nil || transport == TransportWebRTC {
			report.LastStreamSeq = consumer.next - 1
			return report, rtcErr
		}
	}
	report.UsedTransports = append(report.UsedTransports, TransportNDJSON)
	progress.start(TransportNDJSON)
	err := c.subscribeNDJSON(ctx, taskID, consumer, func() { progress.ready(TransportNDJSON) })
	report.LastStreamSeq = consumer.next - 1
	if err != nil && rtcErr != nil {
		return report, fmt.Errorf("WebRTC subscription failed: %v; NDJSON fallback failed: %w", rtcErr, err)
	}
	return report, err
}

func (c *Client) subscribeNDJSON(ctx context.Context, taskID string, consumer *streamConsumer, onReady func()) error {
	path := "/v1/tasks/" + taskID + "/events/stream?after_stream_seq=" + strconv.FormatInt(consumer.next-1, 10) + "&follow=true"
	request, err := c.newRequest(ctx, http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	request.Header.Set("Accept", "application/x-ndjson")
	response, err := c.httpClient.Do(request)
	if err != nil {
		return fmt.Errorf("open NDJSON stream: %w", err)
	}
	if response.StatusCode != http.StatusOK {
		return decodeProblem(response)
	}
	if onReady != nil {
		onReady()
	}
	defer response.Body.Close()
	scanner := bufio.NewScanner(response.Body)
	scanner.Buffer(make([]byte, 4096), 2*task.MaxStreamMessageBytes)
	for scanner.Scan() {
		if len(scanner.Bytes()) == 0 {
			continue
		}
		message, err := task.DecodeStreamMessage(scanner.Bytes())
		if err != nil {
			return fmt.Errorf("decode NDJSON stream: %w", err)
		}
		_, end, err := consumer.accept(message)
		if err != nil {
			return err
		}
		if end {
			return nil
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read NDJSON stream: %w", err)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return fmt.Errorf("NDJSON stream closed before stream.end.v1")
}
