package mcp

import (
	"bufio"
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

	"github.com/AbrahamCete/oepm-cli/internal/oepm"
	"github.com/AbrahamCete/oepm-cli/internal/safe"
)

const (
	defaultProtocolVersion      = "2025-06-18"
	maxFrameBytes               = 2 << 20 // 2 MiB symmetric inbound frame cap excluding trailing LF
	maxResponseFrameBytes       = 2 << 20 // 2 MiB symmetric outbound frame cap
	maxWriterQueueBytes         = 8 << 20 // 8 MiB aggregate queued outbound byte cap
	maxReadAheadBytes           = 1 << 20 // 1 MiB aggregate byte-accounted ingress queue budget
	maxReadAheadEvents          = 256
	ingressEventOverhead        = 64
	maxIngressFrameBytes        = maxReadAheadBytes - ingressEventOverhead
	maxRequestIDBytes           = 1024 // Maximum raw JSON-RPC wire id token bytes
	maxConcurrentToolCalls      = 4
	maxInflightToolCalls        = 16
	defaultToolTimeout          = oepm.DefaultTimeout
	eofDrainTimeout             = defaultToolTimeout + 5*time.Second // piped one-shot calls keep their response
	defaultWriteProgressTimeout = 5 * time.Second
	writeChunkBytes             = 32 << 10 // unit of forward progress for the write watchdog
	defaultWriteShutdownTimeout = 150 * time.Millisecond
	writerQueueCapacity         = maxInflightToolCalls + 16
	maxJSONValidationDepth      = 64
	maxMCPObjectKeys            = 256
	maxMCPTotalMembers          = 4096
	maxMCPTotalTokens           = 16384
	maxMCPKeyBytes              = 1024
	maxMCPAggregateKeyBytes     = 64 << 10
	maxMCPNumberBytes           = 128
	maxErrorMessageBytes        = 512
)

const (
	handshakeUninitialized = iota
	handshakeInitializing
	handshakeReady
)

var (
	supportedProtocolVersions = map[string]bool{
		"2024-11-05": true,
		"2025-03-26": true,
		"2025-06-18": true,
	}
	errFrameTooLarge     = errors.New("encoded frame exceeds maxResponseBytes")
	errIngressQueueLimit = errors.New("frame exceeds ingress queue byte budget")
)

// ServeStdio runs a strictly read-only MCP JSON-RPC 2.0 server over stdin/stdout.
func ServeStdio(ctx context.Context, client *oepm.Client, version string, stdin io.Reader, stdout io.Writer) error {
	return serveStdio(ctx, client, version, stdin, stdout, defaultServeOptions())
}

type boundedEscapeBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *boundedEscapeBuffer) Write(p []byte) (int, error) {
	origLen := len(p)
	for len(p) > 0 {
		r, size := utf8.DecodeRune(p)
		if safe.NeedsWireEscape(r) {
			esc := safe.JSONEscapeRune(r)
			if b.buf.Len()+len(esc) > b.limit {
				return 0, errFrameTooLarge
			}
			b.buf.WriteString(esc)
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

func boundErrorMessage(msg string) string {
	return safe.BoundRedacted(msg, maxErrorMessageBytes)
}

type readEvent struct {
	line     []byte
	tooLarge bool
	reason   string
	err      error
}

type outboundFrame struct {
	payload  []byte
	canceled *atomic.Bool
	onDone   func()
}

type activeRequestEntry struct {
	token          uint64
	cancel         context.CancelFunc
	clientCanceled *atomic.Bool
}

type serveOptions struct {
	toolTimeout          time.Duration
	eofDrainTimeout      time.Duration
	writeProgressTimeout time.Duration
	writeShutdownTimeout time.Duration
	maxResponseBytes     int
	maxQueueBytes        int
}

func defaultServeOptions() serveOptions {
	return serveOptions{
		toolTimeout:          defaultToolTimeout,
		eofDrainTimeout:      eofDrainTimeout,
		writeProgressTimeout: defaultWriteProgressTimeout,
		writeShutdownTimeout: defaultWriteShutdownTimeout,
		maxResponseBytes:     maxResponseFrameBytes,
		maxQueueBytes:        maxWriterQueueBytes,
	}
}

// ingressQueue is a single byte-accounted FIFO queue with no empty-queue bypass:
// every event, including a single event when the queue is empty, must fit the budget.
type ingressQueue struct {
	mu          sync.Mutex
	queue       []readEvent
	queuedBytes int
	readerDone  bool
	ready       chan struct{}
	spaceAvail  chan struct{}
}

func newIngressQueue() *ingressQueue {
	return &ingressQueue{
		ready:      make(chan struct{}, 1),
		spaceAvail: make(chan struct{}, 1),
	}
}

func signalChan(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (q *ingressQueue) push(ctx context.Context, ev readEvent) (bool, error) {
	evBytes := len(ev.line) + ingressEventOverhead
	if evBytes > maxReadAheadBytes {
		return false, errIngressQueueLimit
	}
	for {
		q.mu.Lock()
		if len(q.queue) < maxReadAheadEvents && q.queuedBytes+evBytes <= maxReadAheadBytes {
			q.queue = append(q.queue, ev)
			q.queuedBytes += evBytes
			q.mu.Unlock()
			signalChan(q.ready)
			return true, nil
		}
		q.mu.Unlock()
		select {
		case <-q.spaceAvail:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
}

func (q *ingressQueue) closeWriter() {
	q.mu.Lock()
	q.readerDone = true
	q.mu.Unlock()
	signalChan(q.ready)
}

func (q *ingressQueue) pop(ctx context.Context) (readEvent, bool, bool) {
	for {
		q.mu.Lock()
		if len(q.queue) > 0 {
			ev := q.queue[0]
			q.queue[0] = readEvent{}
			q.queue = q.queue[1:]
			evBytes := len(ev.line) + ingressEventOverhead
			q.queuedBytes -= evBytes
			if q.queuedBytes < 0 {
				q.queuedBytes = 0
			}
			if len(q.queue) > 0 {
				signalChan(q.ready)
			}
			q.mu.Unlock()
			signalChan(q.spaceAvail)
			return ev, true, false
		}
		if q.readerDone {
			q.mu.Unlock()
			return readEvent{}, false, false
		}
		q.mu.Unlock()
		select {
		case <-q.ready:
		case <-ctx.Done():
			return readEvent{}, false, true
		}
	}
}

func serveStdio(ctx context.Context, client *oepm.Client, version string, stdin io.Reader, stdout io.Writer, opts serveOptions) error {
	if client == nil {
		client = oepm.NewClient()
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
	if opts.writeProgressTimeout <= 0 {
		opts.writeProgressTimeout = defaultWriteProgressTimeout
	}
	if opts.writeShutdownTimeout <= 0 {
		opts.writeShutdownTimeout = defaultWriteShutdownTimeout
	}
	if opts.maxResponseBytes <= 0 {
		opts.maxResponseBytes = maxResponseFrameBytes
	}
	if opts.maxQueueBytes <= 0 {
		opts.maxQueueBytes = maxWriterQueueBytes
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

	outCh := make(chan outboundFrame, writerQueueCapacity)
	writerStop := make(chan struct{})
	writerStopped := make(chan struct{})
	var writerStopOnce sync.Once
	stopWriter := func() {
		writerStopOnce.Do(func() { close(writerStop) })
	}

	var queueMu sync.Mutex
	queuedBytes := 0
	queueWake := make(chan struct{}, 1)
	notifyQueueWake := func() {
		select {
		case queueWake <- struct{}{}:
		default:
		}
	}

	stdinEOF := make(chan struct{})
	eofDrainExpired := make(chan struct{})
	go func() {
		select {
		case <-stdinEOF:
			timer := time.NewTimer(opts.eofDrainTimeout)
			defer timer.Stop()
			select {
			case <-timer.C:
				close(eofDrainExpired)
			case <-sessionCtx.Done():
			}
		case <-sessionCtx.Done():
		}
	}()

	writeStart := make(chan struct{})
	writeEnd := make(chan struct{})
	go func() {
		for {
			select {
			case <-writeStart:
				timer := time.NewTimer(opts.writeProgressTimeout)
				select {
				case <-writeEnd:
					timer.Stop()
				case <-sessionCtx.Done():
					timer.Stop()
					return
				case <-timer.C:
					setWriteErr(errors.New("stdout write blocked: no forward progress before deadline"))
					sessionCancel()
					return
				}
			case <-writerStopped:
				return
			case <-sessionCtx.Done():
				return
			}
		}
	}()

	processFrame := func(frame outboundFrame) {
		skip := frame.canceled != nil && frame.canceled.Load()
		rest := frame.payload
		if skip {
			rest = nil
		}
		// The watchdog is re-armed per chunk, so it measures progress and not frame size.
		for len(rest) > 0 && getWriteErr() == nil {
			chunk := rest[:min(len(rest), writeChunkBytes)]
			rest = rest[len(chunk):]
			started := false
			select {
			case writeStart <- struct{}{}:
				started = true
			case <-sessionCtx.Done():
			}
			if err := writeFull(stdout, chunk); err != nil {
				setWriteErr(err)
				sessionCancel()
			}
			if started {
				select {
				case writeEnd <- struct{}{}:
				case <-sessionCtx.Done():
				}
			}
		}
		if frame.onDone != nil {
			frame.onDone()
		}
		queueMu.Lock()
		queuedBytes -= len(frame.payload)
		if queuedBytes < 0 {
			queuedBytes = 0
		}
		queueMu.Unlock()
		notifyQueueWake()
	}

	go func() {
		defer close(writerStopped)
		for {
			select {
			case frame := <-outCh:
				processFrame(frame)
			case <-writerStop:
				for {
					select {
					case frame := <-outCh:
						processFrame(frame)
					default:
						return
					}
				}
			}
		}
	}()

	encodeBounded := func(resp rpcResponse) ([]byte, error) {
		// +1 allows the trailing newline so the frame payload excluding LF is <= maxResponseBytes.
		bb := &boundedEscapeBuffer{limit: opts.maxResponseBytes + 1}
		enc := json.NewEncoder(bb)
		enc.SetEscapeHTML(false)
		if err := enc.Encode(resp); err != nil {
			return nil, err
		}
		return bb.buf.Bytes(), nil
	}

	encodeFrame := func(resp rpcResponse) ([]byte, error) {
		if resp.Error != nil {
			resp.Error = &rpcError{
				Code:    resp.Error.Code,
				Message: boundErrorMessage(resp.Error.Message),
			}
		}
		payload, err := encodeBounded(resp)
		if err == nil {
			return payload, nil
		}
		if !errors.Is(err, errFrameTooLarge) {
			return nil, err
		}
		if resp.Error != nil {
			fallbackErr := rpcResponse{
				JSONRPC: "2.0",
				ID:      resp.ID,
				Error: &rpcError{
					Code:    resp.Error.Code,
					Message: "error diagnostic exceeded output size limit",
				},
			}
			return encodeBounded(fallbackErr)
		}
		fallbackTool := toolJSONResponse(resp.ID, map[string]any{
			"error": map[string]any{
				"code":    "response_too_large",
				"message": fmt.Sprintf("response exceeded %d-byte output limit; retry with a narrower filter or smaller range", opts.maxResponseBytes),
			},
		}, true, opts.maxResponseBytes)
		return encodeBounded(fallbackTool)
	}

	sendWithLifecycle := func(resp rpcResponse, canceled *atomic.Bool, onDone func()) error {
		if err := getWriteErr(); err != nil {
			return err
		}
		payload, err := encodeFrame(resp)
		if err != nil {
			return err
		}
		if len(payload) > opts.maxQueueBytes {
			return errFrameTooLarge
		}
		for {
			queueMu.Lock()
			if queuedBytes+len(payload) <= opts.maxQueueBytes {
				queuedBytes += len(payload)
				queueMu.Unlock()
				break
			}
			queueMu.Unlock()
			select {
			case <-queueWake:
			case <-writerStopped:
				if err := getWriteErr(); err != nil {
					return err
				}
				return io.ErrClosedPipe
			case <-eofDrainExpired:
				err := errors.New("stdout write backpressure timed out during EOF shutdown")
				setWriteErr(err)
				sessionCancel()
				return err
			case <-sessionCtx.Done():
				if werr := getWriteErr(); werr != nil {
					return werr
				}
				return sessionCtx.Err()
			}
		}
		frame := outboundFrame{
			payload:  payload,
			canceled: canceled,
			onDone:   onDone,
		}
		rollback := func() {
			queueMu.Lock()
			queuedBytes -= len(payload)
			if queuedBytes < 0 {
				queuedBytes = 0
			}
			queueMu.Unlock()
			notifyQueueWake()
		}
		select {
		case outCh <- frame:
			return nil
		case <-writerStopped:
			rollback()
			if err := getWriteErr(); err != nil {
				return err
			}
			return io.ErrClosedPipe
		case <-eofDrainExpired:
			rollback()
			err := errors.New("stdout write backpressure timed out during EOF shutdown")
			setWriteErr(err)
			sessionCancel()
			return err
		case <-sessionCtx.Done():
			rollback()
			if werr := getWriteErr(); werr != nil {
				return werr
			}
			return sessionCtx.Err()
		}
	}

	sendUnreserved := func(resp rpcResponse) error {
		return sendWithLifecycle(resp, nil, nil)
	}

	iq := newIngressQueue()
	go readFramesIntoQueue(sessionCtx, stdin, iq, stdinEOF)

	var inflightMu sync.Mutex
	activeIDs := map[string]activeRequestEntry{}
	inflightTools := 0
	var tokenSeq atomic.Uint64
	sem := make(chan struct{}, maxConcurrentToolCalls)
	var wg sync.WaitGroup
	handshakePhase := handshakeUninitialized

	waitWithTimeout := func(done <-chan struct{}, timeout time.Duration) {
		timer := time.NewTimer(timeout)
		defer timer.Stop()
		select {
		case <-done:
		case <-timer.C:
		}
	}
	waitWorkers := func(deadline time.Time, boundedDrain bool) bool {
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		if !boundedDrain {
			sessionCancel()
			waitWithTimeout(done, 500*time.Millisecond)
			return false
		}
		remaining := time.Until(deadline)
		if remaining <= 0 {
			sessionCancel()
			waitWithTimeout(done, 500*time.Millisecond)
			return true
		}
		timer := time.NewTimer(remaining)
		defer timer.Stop()
		select {
		case <-done:
			return false
		case <-ctx.Done():
			sessionCancel()
			waitWithTimeout(done, 500*time.Millisecond)
			return false
		case <-timer.C:
			sessionCancel()
			waitWithTimeout(done, 500*time.Millisecond)
			return true
		}
	}

	shutdown := func(drain time.Duration) error {
		boundedDrain := drain > 0
		var deadline time.Time
		if boundedDrain {
			deadline = time.Now().Add(drain)
		}
		workersTimedOut := waitWorkers(deadline, boundedDrain)
		// Never close outCh: late worker completion must never panic on send.
		stopWriter()

		if boundedDrain && ctx.Err() == nil {
			flushWait := time.Until(deadline)
			if flushWait < opts.writeShutdownTimeout {
				flushWait = opts.writeShutdownTimeout
			}
			timer := time.NewTimer(flushWait)
			defer timer.Stop()
			select {
			case <-writerStopped:
				if werr := getWriteErr(); werr != nil {
					return werr
				}
				if workersTimedOut {
					return errors.New("in-flight tool workers timed out during EOF shutdown")
				}
				return nil
			case <-ctx.Done():
			case <-timer.C:
				sessionCancel()
				if werr := getWriteErr(); werr != nil {
					return werr
				}
				return errors.New("stdout flush timed out during EOF shutdown")
			}
		}

		timer := time.NewTimer(opts.writeShutdownTimeout)
		defer timer.Stop()
		select {
		case <-writerStopped:
			if werr := getWriteErr(); werr != nil {
				return werr
			}
			if workersTimedOut {
				return errors.New("in-flight tool workers timed out during shutdown")
			}
			return nil
		case <-timer.C:
			if werr := getWriteErr(); werr != nil {
				return werr
			}
			return errors.New("stdout flush aborted on shutdown with pending output")
		}
	}

	for {
		ev, ok, canceled := iq.pop(sessionCtx)
		if canceled {
			return shutdown(0)
		}
		if !ok {
			return shutdown(opts.eofDrainTimeout)
		}
		if ev.err != nil {
			if werr := shutdown(0); werr != nil {
				return werr
			}
			return ev.err
		}
		if ev.tooLarge {
			reason := ev.reason
			if reason == "" {
				reason = fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)
			}
			if err := sendUnreserved(rpcResponse{
				JSONRPC: "2.0",
				ID:      json.RawMessage("null"),
				Error:   &rpcError{Code: -32600, Message: reason},
			}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		trimmed := trimJSONWhitespace(ev.line)
		if len(trimmed) == 0 {
			continue
		}
		if !utf8.Valid(trimmed) {
			if err := sendUnreserved(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32700, Message: "parse error: invalid UTF-8"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		env, parseCode, parseErr := validateAndExtractMCPFrame(sessionCtx, trimmed)
		if parseErr != nil {
			if sessionCtx.Err() != nil {
				return shutdown(0)
			}
			if err := sendUnreserved(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: parseCode, Message: parseErr.Error()}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		var jrpc string
		if !env.hasJSONRPC || json.Unmarshal(env.jsonrpc, &jrpc) != nil || jrpc != "2.0" {
			if err := sendUnreserved(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: `invalid request: jsonrpc must be "2.0"`}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		var method string
		if !env.hasMethod || json.Unmarshal(env.method, &method) != nil || trimmedEmpty(method) {
			if err := sendUnreserved(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: method must be a non-empty string"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		if !env.hasID {
			switch method {
			case "notifications/initialized":
				if handshakePhase == handshakeInitializing {
					validNotif := true
					if env.hasParams {
						if err := validateEmptyObjectParams(env.params); err != nil {
							validNotif = false
						}
					}
					if validNotif {
						handshakePhase = handshakeReady
					}
				}
			case "notifications/cancelled":
				if env.hasParams {
					if key, ok := parseCancelledNotificationParams(env.params); ok {
						inflightMu.Lock()
						if entry, exists := activeIDs[key]; exists {
							entry.clientCanceled.Store(true)
							if entry.cancel != nil {
								entry.cancel()
							}
						}
						inflightMu.Unlock()
					}
				}
			}
			continue
		}

		idRaw := env.id
		if len(trimJSONWhitespace(idRaw)) > maxRequestIDBytes {
			if err := sendUnreserved(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: fmt.Sprintf("invalid request: id exceeds %d-byte wire limit", maxRequestIDBytes)}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		idKey, validID := canonicalRequestID(idRaw)
		if !validID {
			if err := sendUnreserved(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: id must be a string or integer"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}

		tok := tokenSeq.Add(1)
		clientCanceled := &atomic.Bool{}
		inflightMu.Lock()
		if _, dup := activeIDs[idKey]; dup {
			inflightMu.Unlock()
			if err := sendUnreserved(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcError{Code: -32600, Message: "invalid request: duplicate in-flight request id"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
			continue
		}
		activeIDs[idKey] = activeRequestEntry{token: tok, clientCanceled: clientCanceled}
		inflightMu.Unlock()

		var releaseOnce sync.Once
		var reqCancel context.CancelFunc
		releaseID := func() {
			releaseOnce.Do(func() {
				if reqCancel != nil {
					reqCancel()
				}
				inflightMu.Lock()
				if cur, exists := activeIDs[idKey]; exists && cur.token == tok {
					delete(activeIDs, idKey)
				}
				inflightMu.Unlock()
			})
		}
		sendReserved := func(resp rpcResponse) error {
			if err := sendWithLifecycle(resp, clientCanceled, releaseID); err != nil {
				releaseID()
				return err
			}
			return nil
		}

		switch method {
		case "initialize":
			if handshakePhase != handshakeUninitialized {
				if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server already initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			resp, okInit := handleInitialize(idRaw, version, env.params, env.hasParams)
			if okInit {
				handshakePhase = handshakeInitializing
			}
			if err := sendReserved(resp); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
		case "notifications/initialized":
			if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: notifications/initialized must not include an id"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
		case "ping":
			if env.hasParams {
				if err := validateEmptyObjectParams(env.params); err != nil {
					if serr := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid ping params: " + err.Error()}}); serr != nil {
						if werr := shutdown(0); werr != nil {
							return werr
						}
						return serr
					}
					continue
				}
			}
			if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
		case "tools/list":
			if handshakePhase == handshakeUninitialized {
				if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if handshakePhase != handshakeReady {
				if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server awaiting notifications/initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if env.hasParams {
				if err := validateToolsListParams(env.params); err != nil {
					if serr := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/list params: " + err.Error()}}); serr != nil {
						if werr := shutdown(0); werr != nil {
							return werr
						}
						return serr
					}
					continue
				}
			}
			if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Result: map[string]any{"tools": listTools()}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
		case "tools/call":
			if handshakePhase == handshakeUninitialized {
				if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server not initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if handshakePhase != handshakeReady {
				if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32600, Message: "invalid request: server awaiting notifications/initialized"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			if !env.hasParams {
				if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32602, Message: "invalid tools/call params: missing params"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}

			inflightMu.Lock()
			if inflightTools >= maxInflightToolCalls {
				inflightMu.Unlock()
				if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32000, Message: "server busy: too many concurrent tool calls"}}); err != nil {
					if werr := shutdown(0); werr != nil {
						return werr
					}
					return err
				}
				continue
			}
			inflightTools++
			reqCtx, cancel := context.WithTimeout(sessionCtx, opts.toolTimeout)
			reqCancel = cancel
			if cur, exists := activeIDs[idKey]; exists && cur.token == tok {
				cur.cancel = cancel
				activeIDs[idKey] = cur
			}
			inflightMu.Unlock()

			idCopy := append(json.RawMessage(nil), idRaw...)
			paramsCopy := append(json.RawMessage(nil), env.params...)

			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					inflightMu.Lock()
					inflightTools--
					inflightMu.Unlock()
				}()
				handedOff := false
				defer func() {
					if !handedOff {
						releaseID()
					}
				}()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-reqCtx.Done():
					if !clientCanceled.Load() && sessionCtx.Err() == nil && errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
						if err := sendWithLifecycle(toolJSONResponse(idCopy, map[string]any{
							"error": map[string]any{
								"code":    "timeout",
								"message": "tool call timed out waiting for execution slot",
							},
						}, true, opts.maxResponseBytes), clientCanceled, releaseID); err == nil {
							handedOff = true
						}
					}
					return
				}
				resp := handleToolCall(reqCtx, client, idCopy, paramsCopy, opts.maxResponseBytes)
				if clientCanceled.Load() || sessionCtx.Err() != nil {
					return
				}
				if errors.Is(reqCtx.Err(), context.DeadlineExceeded) {
					if err := sendWithLifecycle(toolJSONResponse(idCopy, map[string]any{
						"error": map[string]any{
							"code":    "timeout",
							"message": "tool call timed out",
						},
					}, true, opts.maxResponseBytes), clientCanceled, releaseID); err == nil {
						handedOff = true
					}
					return
				}
				if reqCtx.Err() != nil {
					return
				}
				if err := sendWithLifecycle(resp, clientCanceled, releaseID); err == nil {
					handedOff = true
				}
			}()
		default:
			if err := sendReserved(rpcResponse{JSONRPC: "2.0", ID: idRaw, Error: &rpcError{Code: -32601, Message: "method not found"}}); err != nil {
				if werr := shutdown(0); werr != nil {
					return werr
				}
				return err
			}
		}
	}
}

func trimmedEmpty(s string) bool {
	return len(bytes.TrimSpace([]byte(s))) == 0
}

func writeFull(w io.Writer, p []byte) error {
	for len(p) > 0 {
		n, err := w.Write(p)
		if err != nil {
			return err
		}
		if n <= 0 {
			return io.ErrShortWrite
		}
		p = p[n:]
	}
	return nil
}

func readFramesIntoQueue(ctx context.Context, r io.Reader, iq *ingressQueue, stdinEOF chan<- struct{}) {
	defer iq.closeWriter()
	var eofOnce sync.Once
	signalEOF := func() {
		eofOnce.Do(func() {
			if stdinEOF != nil {
				close(stdinEOF)
			}
		})
	}
	br := bufio.NewReaderSize(r, 64*1024)
	var buf bytes.Buffer

	pushEvent := func(ev readEvent) bool {
		ok, err := iq.push(ctx, ev)
		if err != nil {
			if errors.Is(err, errIngressQueueLimit) {
				ok, _ = iq.push(ctx, readEvent{tooLarge: true, reason: fmt.Sprintf("invalid request: frame exceeds %d-byte ingress queue budget", maxReadAheadBytes)})
			}
		}
		return ok
	}

	for {
		if ctx.Err() != nil {
			return
		}
		buf.Reset()
		tooLarge := false
		reason := ""
		for {
			chunk, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				if !tooLarge {
					if buf.Len()+len(chunk) > maxFrameBytes+2 {
						tooLarge = true
						reason = fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
				if ctx.Err() != nil {
					return
				}
				continue
			}
			if err != nil {
				if !tooLarge {
					if buf.Len()+len(chunk) > maxFrameBytes {
						tooLarge = true
						reason = fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
				if errors.Is(err, io.EOF) {
					signalEOF()
					if tooLarge {
						pushEvent(readEvent{tooLarge: true, reason: reason})
					} else if buf.Len() > 0 {
						line := append([]byte(nil), buf.Bytes()...)
						if len(line) > maxIngressFrameBytes {
							pushEvent(readEvent{tooLarge: true, reason: fmt.Sprintf("invalid request: frame exceeds %d-byte ingress queue budget", maxReadAheadBytes)})
						} else {
							pushEvent(readEvent{line: line})
						}
					}
					return
				}
				pushEvent(readEvent{err: err})
				return
			}
			if !tooLarge {
				content := chunk
				if len(content) > 0 && content[len(content)-1] == '\n' {
					content = content[:len(content)-1]
				}
				if buf.Len()+len(content) > maxFrameBytes+1 {
					tooLarge = true
					reason = fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)
					buf.Reset()
				} else {
					buf.Write(content)
					b := buf.Bytes()
					if len(b) > 0 && b[len(b)-1] == '\r' {
						buf.Truncate(len(b) - 1)
					}
					if buf.Len() > maxFrameBytes {
						tooLarge = true
						reason = fmt.Sprintf("invalid request: frame exceeds %d-byte limit", maxFrameBytes)
						buf.Reset()
					}
				}
			}
			if tooLarge {
				pushEvent(readEvent{tooLarge: true, reason: reason})
			} else if buf.Len() > maxIngressFrameBytes {
				pushEvent(readEvent{tooLarge: true, reason: fmt.Sprintf("invalid request: frame exceeds %d-byte ingress queue budget", maxReadAheadBytes)})
			} else {
				ev := readEvent{line: append([]byte(nil), buf.Bytes()...)}
				if !pushEvent(ev) {
					return
				}
			}
			break
		}
	}
}
