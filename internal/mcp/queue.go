package mcp

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"io"
	"sync"
	"time"
)

type readEvent struct {
	line     []byte
	tooLarge bool
	err      error
}

// byteQueueBudget strictly enforces an aggregate queued outbound byte cap with NO empty-queue bypass.
type byteQueueBudget struct {
	mu      sync.Mutex
	max     int
	used    int
	changed chan struct{}
}

func newByteQueueBudget(max int) *byteQueueBudget {
	return &byteQueueBudget{
		max:     max,
		changed: make(chan struct{}),
	}
}

func (b *byteQueueBudget) acquire(ctx context.Context, writerStopped <-chan struct{}, stallC <-chan time.Time, n int) error {
	if n <= 0 {
		return nil
	}
	if b.max <= 0 || n > b.max {
		return errors.New("serialized frame exceeds outbound queue byte budget")
	}
	for {
		b.mu.Lock()
		if b.used+n <= b.max {
			b.used += n
			b.mu.Unlock()
			return nil
		}
		ch := b.changed
		b.mu.Unlock()

		select {
		case <-ch:
		case <-writerStopped:
			return io.ErrClosedPipe
		case <-ctx.Done():
			return ctx.Err()
		case <-stallC:
			return errWriteStalled
		}
	}
}

func (b *byteQueueBudget) release(n int) {
	if n <= 0 || b.max <= 0 {
		return
	}
	b.mu.Lock()
	b.used -= n
	if b.used < 0 {
		b.used = 0
	}
	close(b.changed)
	b.changed = make(chan struct{})
	b.mu.Unlock()
}

// ingressQueue implements a strict byte-accounted stdin read-ahead queue (1 MiB default,
// NO empty-queue bypass). Valid frames larger than the read-ahead budget (up to 2 MiB)
// wait for the queue to drain and transfer over a synchronous unbuffered handoff channel
// so read-ahead bytes never exceed maxBytes while valid frames <= 2 MiB never deadlock.
type ingressQueue struct {
	mu          sync.Mutex
	maxBytes    int
	queue       []readEvent
	queuedBytes int
	readerDone  bool
	ready       chan struct{}
	spaceAvail  chan struct{}
	emptySig    chan struct{}
	directCh    chan readEvent
}

func newIngressQueue(maxBytes int) *ingressQueue {
	if maxBytes <= 0 {
		maxBytes = maxIngressQueueBytes
	}
	return &ingressQueue{
		maxBytes:   maxBytes,
		ready:      make(chan struct{}, 1),
		spaceAvail: make(chan struct{}, 1),
		emptySig:   make(chan struct{}, 1),
		directCh:   make(chan readEvent),
	}
}

func signalNonBlocking(ch chan struct{}) {
	select {
	case ch <- struct{}{}:
	default:
	}
}

func (q *ingressQueue) push(ctx context.Context, ev readEvent) bool {
	evBytes := len(ev.line) + ingressEventOverhead
	if evBytes > q.maxBytes {
		// Never bypass the 1 MiB read-ahead buffer: wait until queue is empty, then
		// perform a zero-buffer synchronous handoff directly to the dispatcher.
		for {
			q.mu.Lock()
			empty := len(q.queue) == 0
			q.mu.Unlock()
			if empty {
				break
			}
			select {
			case <-q.emptySig:
			case <-ctx.Done():
				return false
			}
		}
		select {
		case q.directCh <- ev:
			return true
		case <-ctx.Done():
			return false
		}
	}

	for {
		q.mu.Lock()
		if len(q.queue) < maxIngressEvents && q.queuedBytes+evBytes <= q.maxBytes {
			q.queue = append(q.queue, ev)
			q.queuedBytes += evBytes
			q.mu.Unlock()
			signalNonBlocking(q.ready)
			return true
		}
		q.mu.Unlock()

		select {
		case <-q.spaceAvail:
		case <-ctx.Done():
			return false
		}
	}
}

func (q *ingressQueue) closeWriter() {
	q.mu.Lock()
	q.readerDone = true
	q.mu.Unlock()
	signalNonBlocking(q.ready)
}

// pop returns (event, hasEvent, canceled).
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
			nowEmpty := len(q.queue) == 0
			q.mu.Unlock()
			signalNonBlocking(q.spaceAvail)
			if nowEmpty {
				signalNonBlocking(q.emptySig)
			}
			return ev, true, false
		}
		done := q.readerDone
		q.mu.Unlock()
		if done {
			return readEvent{}, false, false
		}

		select {
		case ev := <-q.directCh:
			return ev, true, false
		case <-q.ready:
		case <-ctx.Done():
			return readEvent{}, false, true
		}
	}
}

func readFrames(ctx context.Context, r io.Reader, q *ingressQueue) {
	defer q.closeWriter()
	br := bufio.NewReaderSize(r, 64*1024)
	var buf bytes.Buffer

	for {
		buf.Reset()
		tooLarge := false
		for {
			chunk, err := br.ReadSlice('\n')
			if errors.Is(err, bufio.ErrBufferFull) {
				if !tooLarge {
					if buf.Len()+len(chunk) > maxFrameBytes {
						tooLarge = true
						buf.Reset()
					} else {
						buf.Write(chunk)
					}
				}
				continue
			}

			// Exclude trailing LF/CRLF from frame length accounting.
			content := chunk
			if len(content) > 0 && content[len(content)-1] == '\n' {
				content = content[:len(content)-1]
				if len(content) > 0 && content[len(content)-1] == '\r' {
					content = content[:len(content)-1]
				}
			}
			if !tooLarge {
				if buf.Len()+len(content) > maxFrameBytes {
					tooLarge = true
					buf.Reset()
				} else {
					buf.Write(content)
				}
			}
			if err != nil {
				if errors.Is(err, io.EOF) {
					if tooLarge {
						q.push(ctx, readEvent{tooLarge: true})
					} else if buf.Len() > 0 {
						line := append([]byte(nil), buf.Bytes()...)
						q.push(ctx, readEvent{line: line})
					}
					return
				}
				q.push(ctx, readEvent{err: err})
				return
			}
			ev := readEvent{tooLarge: tooLarge}
			if !tooLarge {
				ev.line = append([]byte(nil), buf.Bytes()...)
			}
			if !q.push(ctx, ev) {
				return
			}
			break
		}
	}
}
