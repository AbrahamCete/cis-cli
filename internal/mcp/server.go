// Package mcp implements the read-only MCP server (JSON-RPC 2.0 over stdio).
package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/AbrahamCete/cis-cli/internal/cis"
	"github.com/AbrahamCete/cis-cli/internal/safe"
)

const (
	maxFrameBytes               = 2 << 20 // 2 MiB symmetric inbound/outbound frame cap
	maxResponseFrameBytes       = 2 << 20 // 2 MiB per serialized JSON-RPC output line
	maxWriterQueueBytes         = 8 << 20 // 8 MiB cumulative queued outbound byte cap (no empty-queue bypass)
	maxIngressQueueBytes        = 1 << 20 // 1 MiB byte-accounted stdin read-ahead queue (no empty-queue bypass)
	maxIngressEvents            = 256
	ingressEventOverhead        = 64
	maxEncodedRequestIDBytes    = 1024 // Maximum wire-escaped JSON-RPC request id bytes
	reservedErrorEnvelopeBytes  = 256
	maxConcurrentToolCalls      = 4
	maxInflightToolCalls        = 16
	defaultToolTimeout          = 30 * time.Second
	eofDrainTimeout             = 5 * time.Second
	defaultWriteStallTimeout    = 5 * time.Second
	defaultWriteShutdownTimeout = 150 * time.Millisecond
	writerQueueCapacity         = maxInflightToolCalls + 16
	maxErrorMessageRunes        = 512
)

var (
	errFrameTooLarge = errors.New("encoded frame exceeds maxResponseFrame limit")
	errWriteStalled  = errors.New("stdout writer stalled: backpressure timeout")
)

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func errorResponse(id json.RawMessage, code int, msg string) rpcResponse {
	return rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}

type activeIDEntry struct {
	token          uint64
	cancel         context.CancelFunc
	clientCanceled *atomic.Bool
}

type queuedFrame struct {
	payload  []byte
	idKey    string
	token    uint64
	canceled *atomic.Bool
}

type serveOptions struct {
	toolTimeout          time.Duration
	eofDrainTimeout      time.Duration
	writeStallTimeout    time.Duration
	writeShutdownTimeout time.Duration
	maxResponseFrame     int
	maxQueuedBytes       int
	maxIngressBytes      int
}

func defaultServeOptions() serveOptions {
	return serveOptions{
		toolTimeout:          defaultToolTimeout,
		eofDrainTimeout:      eofDrainTimeout,
		writeStallTimeout:    defaultWriteStallTimeout,
		writeShutdownTimeout: defaultWriteShutdownTimeout,
		maxResponseFrame:     maxResponseFrameBytes,
		maxQueuedBytes:       maxWriterQueueBytes,
		maxIngressBytes:      maxIngressQueueBytes,
	}
}

// ServeStdio runs a strictly read-only MCP JSON-RPC 2.0 server over stdin/stdout.
func ServeStdio(ctx context.Context, client *cis.Client, version string, stdin io.Reader, stdout io.Writer) error {
	return serveStdio(ctx, client, version, stdin, stdout, defaultServeOptions())
}

// boundedEscapeBuffer writes UTF-8 JSON bytes while escaping DEL, C1 controls, BiDi
// formatting runes, and U+2028/U+2029, aborting immediately if output exceeds limit.
type boundedEscapeBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedEscapeBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	for len(p) > 0 {
		r, size := utf8.DecodeRune(p)
		if safe.IsFormatting(r) {
			if b.buf.Len()+6 > b.limit {
				return 0, errFrameTooLarge
			}
			fmt.Fprintf(&b.buf, "\\u%04x", r)
		} else {
			if b.buf.Len()+size > b.limit {
				return 0, errFrameTooLarge
			}
			b.buf.Write(p[:size])
		}
		p = p[size:]
	}
	return origLen, nil
}

// encodeResponsePayload serializes resp as one JSON line while enforcing maxFrame
// against the frame content only (excluding the trailing newline), then appends the
// newline terminator so inbound and outbound caps are symmetric.
func encodeResponsePayload(resp rpcResponse, maxFrame int) ([]byte, error) {
	if resp.Error != nil {
		resp.Error.Message = safe.Truncate(resp.Error.Message, maxErrorMessageRunes)
	}
	var raw bytes.Buffer
	enc := json.NewEncoder(&raw)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(resp); err != nil {
		return nil, err
	}
	content := bytes.TrimSuffix(raw.Bytes(), []byte("\n"))
	eb := &boundedEscapeBuffer{limit: maxFrame}
	if _, err := eb.Write(content); err != nil {
		return nil, err
	}
	eb.buf.WriteByte('\n')
	return eb.buf.Bytes(), nil
}

func serveStdio(ctx context.Context, client *cis.Client, version string, stdin io.Reader, stdout io.Writer, opts serveOptions) error {
	if client == nil {
		client = cis.NewClient()
	}
	if version == "" {
		version = "dev"
	}
	if opts.toolTimeout <= 0 {
		opts.toolTimeout = defaultToolTimeout
	}
	if opts.eofDrainTimeout <= 0 {
		opts.eofDrainTimeout = eofDrainTimeout
	}
	if opts.writeStallTimeout <= 0 {
		opts.writeStallTimeout = opts.eofDrainTimeout
	}
	if opts.writeShutdownTimeout <= 0 {
		opts.writeShutdownTimeout = defaultWriteShutdownTimeout
	}
	if opts.maxResponseFrame <= 0 {
		opts.maxResponseFrame = maxResponseFrameBytes
	}
	if opts.maxQueuedBytes <= 0 {
		opts.maxQueuedBytes = maxWriterQueueBytes
	}
	if opts.maxIngressBytes <= 0 {
		opts.maxIngressBytes = maxIngressQueueBytes
	}

	sessionCtx, sessionCancel := context.WithCancel(ctx)
	defer sessionCancel()

	var writeErrMu sync.Mutex
	var fatalWriteErr error
	setWriteErr := func(err error) {
		writeErrMu.Lock()
		if fatalWriteErr == nil {
			fatalWriteErr = err
		}
		writeErrMu.Unlock()
	}
	getWriteErr := func() error {
		writeErrMu.Lock()
		defer writeErrMu.Unlock()
		return fatalWriteErr
	}

	var activeMu sync.Mutex
	activeIDs := map[string]activeIDEntry{}
	activeToolCalls := 0
	var tokenSeq atomic.Uint64

	releaseID := func(idKey string, tok uint64) {
		if idKey == "" {
			return
		}
		activeMu.Lock()
		if cur, exists := activeIDs[idKey]; exists && cur.token == tok {
			delete(activeIDs, idKey)
		}
		activeMu.Unlock()
	}

	budget := newByteQueueBudget(opts.maxQueuedBytes)
	outCh := make(chan queuedFrame, writerQueueCapacity)
	writerStop := make(chan struct{})
	writerStopped := make(chan struct{})

	// Single bounded stdout writer goroutine: releases active ID reservation only
	// after stdout.Write completes (or cancellation skip completes).
	go func() {
		defer close(writerStopped)
		for {
			select {
			case frame, ok := <-outCh:
				if !ok {
					return
				}
				if frame.canceled != nil && frame.canceled.Load() {
					budget.release(len(frame.payload))
					releaseID(frame.idKey, frame.token)
					continue
				}
				_, err := stdout.Write(frame.payload)
				budget.release(len(frame.payload))
				releaseID(frame.idKey, frame.token)
				if err != nil {
					setWriteErr(err)
					sessionCancel()
					return
				}
			case <-writerStop:
				return
			}
		}
	}()

	ingress := newIngressQueue(opts.maxIngressBytes)
	go readFrames(sessionCtx, stdin, ingress)

	marshalBounded := func(resp rpcResponse) ([]byte, error) {
		return encodeResponsePayload(resp, opts.maxResponseFrame)
	}

	encodeFrame := func(resp rpcResponse, isToolCall bool) ([]byte, error) {
		payload, err := marshalBounded(resp)
		if err == nil {
			return payload, nil
		}
		if !errors.Is(err, errFrameTooLarge) {
			return nil, err
		}
		if isToolCall {
			fallback := toolJSONResponse(resp.ID, map[string]any{
				"error": map[string]any{
					"code":    "response_too_large",
					"message": fmt.Sprintf("tool response exceeded %d-byte frame limit", opts.maxResponseFrame),
				},
			}, true)
			if p2, err2 := marshalBounded(fallback); err2 == nil {
				return p2, nil
			}
		}
		errWithID := rpcResponse{
			JSONRPC: "2.0",
			ID:      resp.ID,
			Error:   &rpcError{Code: -32603, Message: fmt.Sprintf("response exceeded %d-byte frame limit", opts.maxResponseFrame)},
		}
		if p3, err3 := marshalBounded(errWithID); err3 == nil {
			return p3, nil
		}
		errNullID := rpcResponse{
			JSONRPC: "2.0",
			ID:      json.RawMessage("null"),
			Error:   &rpcError{Code: -32603, Message: fmt.Sprintf("response exceeded %d-byte frame limit", opts.maxResponseFrame)},
		}
		return marshalBounded(errNullID)
	}

	sendTracked := func(resp rpcResponse, isToolCall bool, idKey string, tok uint64, canceled *atomic.Bool) error {
		if canceled != nil && canceled.Load() {
			releaseID(idKey, tok)
			return nil
		}
		if err := getWriteErr(); err != nil {
			releaseID(idKey, tok)
			return err
		}
		payload, err := encodeFrame(resp, isToolCall)
		if err != nil {
			releaseID(idKey, tok)
			return err
		}

		stallTimer := time.NewTimer(opts.writeStallTimeout)
		defer stallTimer.Stop()

		if err := budget.acquire(sessionCtx, writerStopped, stallTimer.C, len(payload)); err != nil {
			releaseID(idKey, tok)
			if errors.Is(err, errWriteStalled) {
				setWriteErr(err)
				sessionCancel()
				return err
			}
			if werr := getWriteErr(); werr != nil {
				return werr
			}
			return err
		}

		frame := queuedFrame{payload: payload, idKey: idKey, token: tok, canceled: canceled}
		select {
		case outCh <- frame:
			return nil
		case <-writerStopped:
			budget.release(len(payload))
			releaseID(idKey, tok)
			if err := getWriteErr(); err != nil {
				return err
			}
			return io.ErrClosedPipe
		case <-sessionCtx.Done():
			budget.release(len(payload))
			releaseID(idKey, tok)
			if err := getWriteErr(); err != nil {
				return err
			}
			return sessionCtx.Err()
		case <-stallTimer.C:
			budget.release(len(payload))
			releaseID(idKey, tok)
			setWriteErr(errWriteStalled)
			sessionCancel()
			return errWriteStalled
		}
	}

	sendSync := func(resp rpcResponse, idKey string) error {
		if idKey == "" {
			return sendTracked(resp, false, "", 0, nil)
		}
		tok := tokenSeq.Add(1)
		activeMu.Lock()
		if _, dup := activeIDs[idKey]; dup {
			activeMu.Unlock()
			return sendTracked(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"},
			}, false, "", 0, nil)
		}
		activeIDs[idKey] = activeIDEntry{token: tok}
		activeMu.Unlock()
		return sendTracked(resp, false, idKey, tok, nil)
	}

	sem := make(chan struct{}, maxConcurrentToolCalls)
	var wg sync.WaitGroup
	hs := handshakeUninitialized

	waitWorkers := func(deadline time.Time, immediateCancel bool) (allExited bool, drainTimedOut bool) {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		waitGrace := func() bool {
			grace := time.NewTimer(opts.writeShutdownTimeout)
			defer grace.Stop()
			select {
			case <-done:
				return true
			case <-grace.C:
				return false
			}
		}
		if immediateCancel {
			sessionCancel()
			return waitGrace(), false
		}
		rem := time.Until(deadline)
		if rem <= 0 {
			sessionCancel()
			return waitGrace(), true
		}
		timer := time.NewTimer(rem)
		defer timer.Stop()
		select {
		case <-done:
			return true, false
		case <-ctx.Done():
			sessionCancel()
			return waitGrace(), false
		case <-timer.C:
			sessionCancel()
			return waitGrace(), true
		}
	}

	shutdown := func(drain time.Duration) error {
		if getWriteErr() != nil {
			drain = 0
		}
		var (
			deadline      time.Time
			allExited     bool
			drainTimedOut bool
		)
		if drain > 0 {
			deadline = time.Now().Add(drain)
			allExited, drainTimedOut = waitWorkers(deadline, false)
		} else {
			deadline = time.Now().Add(opts.writeShutdownTimeout)
			allExited, drainTimedOut = waitWorkers(deadline, true)
		}

		var eofAbandonErr error
		if drain > 0 && drainTimedOut && ctx.Err() == nil && getWriteErr() == nil {
			eofAbandonErr = errors.New("EOF drain timed out: accepted tool call(s) were not delivered")
		}

		if allExited {
			close(outCh)
		}

		waitBudget := opts.writeShutdownTimeout
		if drain > 0 && sessionCtx.Err() == nil && getWriteErr() == nil {
			rem := time.Until(deadline)
			if rem < 0 {
				rem = 0
			}
			waitBudget = rem
		}

		finishWriter := func() error {
			if err := getWriteErr(); err != nil {
				return err
			}
			if eofAbandonErr != nil {
				return eofAbandonErr
			}
			return nil
		}

		if !allExited {
			close(writerStop)
			select {
			case <-writerStopped:
			case <-time.After(opts.writeShutdownTimeout):
			}
			return finishWriter()
		}

		if waitBudget == 0 {
			select {
			case <-writerStopped:
				return finishWriter()
			default:
				if err := finishWriter(); err != nil {
					return err
				}
				if drain > 0 {
					return errors.New("stdout writer timed out during EOF drain: undelivered output")
				}
				return nil
			}
		}

		timer := time.NewTimer(waitBudget)
		defer timer.Stop()
		select {
		case <-writerStopped:
			return finishWriter()
		case <-ctx.Done():
			if drain > 0 {
				grace := time.NewTimer(opts.writeShutdownTimeout)
				defer grace.Stop()
				select {
				case <-writerStopped:
				case <-grace.C:
				}
			}
			return finishWriter()
		case <-timer.C:
			if err := finishWriter(); err != nil {
				return err
			}
			if drain > 0 {
				return errors.New("stdout writer timed out during EOF drain: undelivered output")
			}
			return nil
		}
	}

	maxIDWire := maxEncodedRequestIDBytes
	if opts.maxResponseFrame > reservedErrorEnvelopeBytes {
		if avail := opts.maxResponseFrame - reservedErrorEnvelopeBytes; avail < maxIDWire {
			maxIDWire = avail
		}
	} else if half := opts.maxResponseFrame / 2; half < maxIDWire {
		maxIDWire = half
	}

	// rejectFrame answers a frame whose id cannot be trusted or used.
	rejectFrame := func(code int, msg string) error {
		return sendTracked(errorResponse(json.RawMessage("null"), code, msg), false, "", 0, nil)
	}

	startToolCall := func(idRaw json.RawMessage, idKey string, params json.RawMessage) error {
		replyError := func(code int, msg string) error {
			return sendSync(errorResponse(idRaw, code, msg), idKey)
		}
		reqCtx, cancel := context.WithTimeout(sessionCtx, opts.toolTimeout)
		tok := tokenSeq.Add(1)
		clientCanceled := &atomic.Bool{}

		activeMu.Lock()
		if activeToolCalls >= maxInflightToolCalls {
			activeMu.Unlock()
			cancel()
			return replyError(-32000, "server busy: too many concurrent tool calls")
		}
		activeIDs[idKey] = activeIDEntry{token: tok, cancel: cancel, clientCanceled: clientCanceled}
		activeToolCalls++
		activeMu.Unlock()

		idCopy := append(json.RawMessage(nil), idRaw...)
		paramsCopy := append(json.RawMessage(nil), params...)

		wg.Add(1)
		go func() {
			defer wg.Done()
			transferred := false
			defer func() {
				cancel()
				activeMu.Lock()
				activeToolCalls--
				if !transferred {
					if cur, exists := activeIDs[idKey]; exists && cur.token == tok {
						delete(activeIDs, idKey)
					}
				}
				activeMu.Unlock()
			}()

			deliver := func(resp rpcResponse) {
				err := sendTracked(resp, true, idKey, tok, clientCanceled)
				transferred = err == nil
				if err != nil && !clientCanceled.Load() && sessionCtx.Err() == nil {
					setWriteErr(err)
					sessionCancel()
				}
			}
			// timedOut is false when the client canceled or the session is ending: neither
			// gets a reply.
			timedOut := func() bool {
				return !clientCanceled.Load() && sessionCtx.Err() == nil && errors.Is(reqCtx.Err(), context.DeadlineExceeded)
			}

			select {
			case sem <- struct{}{}:
				defer func() { <-sem }()
			case <-reqCtx.Done():
				if timedOut() {
					deliver(toolErrorResponse(idCopy, context.DeadlineExceeded))
				}
				return
			}

			resp := handleToolCall(reqCtx, client, idCopy, paramsCopy)
			if timedOut() {
				resp = toolErrorResponse(idCopy, context.DeadlineExceeded)
			} else if reqCtx.Err() != nil {
				return
			}
			deliver(resp)
		}()
		return nil
	}

	// dispatch handles one inbound frame. A returned error is fatal for the session.
	dispatch := func(ev readEvent) error {
		if ev.err != nil {
			return ev.err
		}
		if ev.tooLarge {
			return rejectFrame(-32600, fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes))
		}
		frame := trimJSONWhitespace(ev.line)
		if len(frame) == 0 {
			return nil
		}
		req, rerr := parseRequest(frame)
		if rerr != nil {
			return rejectFrame(rerr.Code, rerr.Message)
		}

		if req.id == nil { // Notifications never get a response.
			switch req.method {
			case "notifications/initialized":
				if hs == handshakeInitializing && (req.params == nil || validateParams(req.params, nil) == nil) {
					hs = handshakeReady
				}
			case "notifications/cancelled":
				if key, ok := parseCancelledParams(req.params); ok {
					activeMu.Lock()
					if entry, exists := activeIDs[key]; exists && entry.cancel != nil {
						entry.clientCanceled.Store(true)
						entry.cancel()
					}
					activeMu.Unlock()
				}
			}
			return nil
		}

		idKey, ok := canonicalRequestID(req.id)
		if !ok {
			return rejectFrame(-32600, "invalid request: id must be a valid string or integer")
		}
		if len(safe.EscapeJSON(req.id)) > maxIDWire {
			return rejectFrame(-32600, fmt.Sprintf("invalid request: id exceeds %d-byte wire limit", maxIDWire))
		}
		// Only this goroutine reserves ids, so a free id stays free until it is reserved below.
		activeMu.Lock()
		_, inUse := activeIDs[idKey]
		activeMu.Unlock()
		if inUse {
			return rejectFrame(-32600, "invalid request: duplicate in-flight request id")
		}
		reply := func(result any) error {
			return sendSync(rpcResponse{JSONRPC: "2.0", ID: req.id, Result: result}, idKey)
		}
		replyError := func(code int, msg string) error {
			return sendSync(errorResponse(req.id, code, msg), idKey)
		}

		switch req.method {
		case "initialize":
			if hs != handshakeUninitialized {
				return replyError(-32600, "invalid request: server already initialized")
			}
			result, err := initialize(version, req.params)
			if err != nil {
				return replyError(-32602, "invalid initialize params: "+err.Error())
			}
			hs = handshakeInitializing
			return reply(result)

		case "ping":
			if req.params != nil {
				if err := validateParams(req.params, nil); err != nil {
					return replyError(-32602, "invalid ping params: "+err.Error())
				}
			}
			return reply(map[string]any{})

		case "tools/list", "tools/call":
			switch hs {
			case handshakeUninitialized:
				return replyError(-32600, "invalid request: server not initialized")
			case handshakeInitializing:
				return replyError(-32600, "invalid request: server awaiting notifications/initialized")
			}
			if req.method == "tools/call" {
				if req.params == nil {
					return replyError(-32602, "invalid tools/call params: missing params")
				}
				return startToolCall(req.id, idKey, req.params)
			}
			if req.params != nil {
				if err := validateParams(req.params, map[string]bool{"cursor": true}); err != nil {
					return replyError(-32602, "invalid tools/list params: "+err.Error())
				}
			}
			return reply(map[string]any{"tools": listTools()})

		default:
			return replyError(-32601, "method not found: "+safe.Label(req.method))
		}
	}

	for {
		ev, ok, canceled := ingress.pop(sessionCtx)
		if canceled {
			return shutdown(0)
		}
		if !ok {
			return shutdown(opts.eofDrainTimeout)
		}
		if err := dispatch(ev); err != nil {
			if werr := shutdown(0); werr != nil {
				return werr
			}
			return err
		}
	}
}
