package audit

import (
	"context"
	"log"
	"sync"
	"time"
)

// Event records a single proxy decision for audit.
type Event struct {
	ID        string
	OwnerID   string
	AgentID   string

	// Request
	PluginName      string
	EndpointPattern string
	HTTPMethod      string
	UpstreamURL     string

	// Rules outcome
	Outcome       string // "allowed", "blocked", "capped"
	MatchedRuleID string
	BlockReason   string

	// Response (populated only for allowed requests)
	ResponseStatus        int
	ProviderTransactionID string

	// Payment metadata
	PaymentAmount   *int64
	PaymentCurrency string

	// Performance
	ProxyLatencyMs    int
	UpstreamLatencyMs int

	// Context
	SourceIP string
	TraceID  string

	CreatedAt time.Time
}

// Writer accepts audit events and batches them for async persistence.
type Writer struct {
	queue   chan Event
	flush   func(ctx context.Context, events []Event) error
	wg      sync.WaitGroup
	done    chan struct{}

	batchSize int
	flushInterval time.Duration
}

// NewWriter creates an audit writer with the given persistence function.
// queueCap controls the ring-buffer size; batchSize and flushInterval control batching.
func NewWriter(
	flush func(ctx context.Context, events []Event) error,
	queueCap, batchSize int,
	flushInterval time.Duration,
) *Writer {
	w := &Writer{
		queue:         make(chan Event, queueCap),
		flush:         flush,
		done:          make(chan struct{}),
		batchSize:     batchSize,
		flushInterval: flushInterval,
	}
	w.wg.Add(1)
	go w.run()
	return w
}

// Write enqueues an audit event. Non-blocking — drops if queue is full (logged).
func (w *Writer) Write(e Event) {
	select {
	case w.queue <- e:
	default:
		log.Printf("[audit] queue full, dropping event for agent=%s endpoint=%s", e.AgentID, e.EndpointPattern)
	}
}

// Stop drains the queue and shuts down the background goroutine.
func (w *Writer) Stop() {
	close(w.done)
	w.wg.Wait()
}

func (w *Writer) run() {
	defer w.wg.Done()

	batch := make([]Event, 0, w.batchSize)
	ticker := time.NewTicker(w.flushInterval)
	defer ticker.Stop()

	for {
		select {
		case e := <-w.queue:
			batch = append(batch, e)
			if len(batch) >= w.batchSize {
				w.flushBatch(batch)
				batch = batch[:0]
			}

		case <-ticker.C:
			if len(batch) > 0 {
				w.flushBatch(batch)
				batch = batch[:0]
			}

		case <-w.done:
			// Drain remaining events before exiting.
			for {
				select {
				case e := <-w.queue:
					batch = append(batch, e)
				default:
					if len(batch) > 0 {
						w.flushBatch(batch)
					}
					return
				}
			}
		}
	}
}

func (w *Writer) flushBatch(batch []Event) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	if err := w.flush(ctx, batch); err != nil {
		log.Printf("[audit] flush error (batch=%d): %v", len(batch), err)
	}
}
