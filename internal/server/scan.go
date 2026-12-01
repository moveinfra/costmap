package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/moveinfra/costmap/internal/config"
	"github.com/moveinfra/costmap/internal/model"
	"github.com/moveinfra/costmap/internal/provider"
	"github.com/moveinfra/costmap/internal/secrets"
)

const (
	maxParallelScans = 3
	maxSubscribers   = 16
	subscriberBuffer = 512
)

var errScanRunning = errors.New("a scan is already running")

// scanRun is the one scan run that may be active.
type scanRun struct {
	cancel   context.CancelFunc
	scanning map[string]bool // account ids not finished yet
	finished chan struct{}   // closed when the run is over
}

type sseEvent struct {
	name string
	data []byte
}

// accountEvent is the data of an "account" event.
type accountEvent struct {
	AccountID string `json:"account_id"`
	Status    string `json:"status"` // done, failed, cancelled
	Message   string `json:"message"`
	Resources int    `json:"resources"`
	Gaps      int    `json:"gaps"`
}

// broadcastLocked sends an event to every subscriber. A subscriber that does not keep up is disconnected (its
// browser reconnects and reads the state again) rather than allowed to block a scan. scanMu must be held.
func (s *Server) broadcastLocked(name string, v any) {
	b, err := json.Marshal(v)
	if err != nil {
		return
	}
	ev := sseEvent{name: name, data: b}
	for ch := range s.subs {
		select {
		case ch <- ev:
		default:
			delete(s.subs, ch)
			close(ch)
		}
	}
}

func (s *Server) broadcast(name string, v any) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	s.broadcastLocked(name, v)
}

func (s *Server) subscribe() (chan sseEvent, bool) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if len(s.subs) >= maxSubscribers {
		return nil, false
	}
	ch := make(chan sseEvent, subscriberBuffer)
	if s.run == nil {
		ch <- sseEvent{name: "idle", data: []byte("{}")}
	}
	s.subs[ch] = struct{}{}
	return ch, true
}

func (s *Server) unsubscribe(ch chan sseEvent) {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if _, ok := s.subs[ch]; ok {
		delete(s.subs, ch)
		close(ch)
	}
}

// scanningIDs returns the accounts of the running scan that are not finished, or nil when no scan runs.
func (s *Server) scanningIDs() map[string]bool {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if s.run == nil {
		return nil
	}
	out := make(map[string]bool, len(s.run.scanning))
	for id := range s.run.scanning {
		out[id] = true
	}
	return out
}

// lastFailures returns, per account, the message of its last scan when that scan failed.
func (s *Server) lastFailures() map[string]string {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	out := make(map[string]string, len(s.lastFail))
	for id, msg := range s.lastFail {
		out[id] = msg
	}
	return out
}

func (s *Server) scanRunning() bool {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	return s.run != nil
}

// cancelScan cancels the running scan. It returns a channel that is closed when the run is over, or nil when
// nothing runs.
func (s *Server) cancelScan() <-chan struct{} {
	s.scanMu.Lock()
	defer s.scanMu.Unlock()
	if s.run == nil {
		return nil
	}
	s.run.cancel()
	return s.run.finished
}

// startScan begins a background run over the given accounts. Only one run may be active.
func (s *Server) startScan(accounts []config.Account, settings config.Settings) error {
	s.scanMu.Lock()
	if s.run != nil {
		s.scanMu.Unlock()
		return errScanRunning
	}
	ctx, cancel := context.WithCancel(context.Background())
	run := &scanRun{cancel: cancel, scanning: map[string]bool{}, finished: make(chan struct{})}
	for _, a := range accounts {
		run.scanning[a.ID] = true
	}
	s.run = run
	for _, a := range accounts {
		s.broadcastLocked("progress", provider.Event{AccountID: a.ID, Status: "queued"})
	}
	s.scanMu.Unlock()

	opt := provider.Options{Metrics: settings.Metrics, Regions: append([]string(nil), settings.Regions...), Billed: true}
	go func() {
		defer cancel()
		sem := make(chan struct{}, maxParallelScans)
		var wg sync.WaitGroup
		for _, a := range accounts {
			wg.Add(1)
			go func(a config.Account) {
				defer wg.Done()
				select {
				case sem <- struct{}{}:
					defer func() { <-sem }()
				case <-ctx.Done():
				}
				ev := s.scanAccount(ctx, a, opt)
				s.scanMu.Lock()
				delete(run.scanning, a.ID)
				// What GET /api/state says about the last scan of the account: a failure stays until a scan of
				// it ends well; a cancelled scan changes nothing.
				switch ev.Status {
				case "failed":
					if s.lastFail == nil {
						s.lastFail = map[string]string{}
					}
					s.lastFail[a.ID] = ev.Message
				case "done":
					delete(s.lastFail, a.ID)
				}
				s.broadcastLocked("account", ev)
				s.scanMu.Unlock()
			}(a)
		}
		wg.Wait()
		s.scanMu.Lock()
		s.run = nil
		s.broadcastLocked("idle", struct{}{})
		s.scanMu.Unlock()
		close(run.finished)
	}()
	return nil
}

// scanAccount scans one account and saves the result. It never panics and always reports an outcome.
func (s *Server) scanAccount(ctx context.Context, a config.Account, opt provider.Options) (ev accountEvent) {
	ev = accountEvent{AccountID: a.ID, Status: "failed"}
	defer func() {
		if p := recover(); p != nil {
			ev = accountEvent{AccountID: a.ID, Status: "failed", Message: "Internal error while scanning this account."}
		}
	}()
	if ctx.Err() != nil {
		return cancelledEvent(a.ID)
	}
	p := s.d.Providers[a.Provider]
	if p == nil {
		ev.Message = fmt.Sprintf("Provider %q is not available in this build.", a.Provider)
		return ev
	}
	// The second layer of the access check, for everything a scan says about a failure: the secret of the account
	// is removed from the messages of its steps, from the error of a failed scan and from the "not scanned" entries
	// before they go to the page or to the disk.
	secret := s.accountSecret(a)
	// No progress event may follow the account event. A provider that returns early on cancellation can leave
	// workers behind that still report their step; once Scan has returned (or panicked) they are dropped here.
	var (
		gate   sync.Mutex
		closed bool
	)
	emit := func(e provider.Event) {
		gate.Lock()
		defer gate.Unlock()
		if closed {
			return
		}
		e.AccountID = a.ID
		e.Message = redact(e.Message, secret)
		s.broadcast("progress", e)
	}
	closeGate := func() {
		gate.Lock()
		closed = true
		gate.Unlock()
	}
	defer closeGate()
	started := s.d.Now()
	scan, err := p.Scan(ctx, a, opt, emit)
	closeGate()
	if ctx.Err() != nil {
		return cancelledEvent(a.ID) // a partial result of a cancelled scan is not saved
	}
	if err != nil {
		ev.Message = redact("Scan failed: "+err.Error(), secret)
		return ev
	}
	if scan == nil {
		ev.Message = "Scan failed: the provider returned nothing."
		return ev
	}
	scan.AccountID = a.ID
	scan.AccountName = a.Name
	if scan.Provider == "" {
		scan.Provider = a.Provider
	}
	if scan.Started.IsZero() {
		scan.Started = started
	}
	if scan.Finished.IsZero() {
		scan.Finished = s.d.Now()
	}
	// Billed vs estimate (CostMap Pro): what the provider billed, where the account allows the read.
	s.readBilled(ctx, a, scan, secret)
	if ctx.Err() != nil {
		return cancelledEvent(a.ID)
	}
	RedactScan(scan, secret)
	if s.d.OnScan != nil {
		s.d.OnScan(scan)
	}
	if err := s.d.Store.SaveScan(scan); err != nil {
		ev.Message = redact("The scan could not be saved: "+err.Error(), secret)
		return ev
	}
	return accountEvent{AccountID: a.ID, Status: "done", Resources: len(scan.Resources), Gaps: len(scan.Gaps)}
}

// accountSecret returns the stored secret of an account, to remove it from error texts. It is empty for an account
// without one (AWS, demo) and when the secret cannot be read; the scan then reports that itself.
func (s *Server) accountSecret(a config.Account) string {
	if a.SecretRef == "" {
		return ""
	}
	get := secrets.Get
	if s.d.CheckSecrets != nil {
		get = s.d.CheckSecrets.Get
	}
	v, err := get(a.SecretRef)
	if err != nil {
		return ""
	}
	return v
}

// events is the event stream of scan progress (server-sent events). It is the only route without a write deadline.
func (s *Server) events(w http.ResponseWriter, r *http.Request) {
	rc := http.NewResponseController(w)
	if err := rc.SetWriteDeadline(time.Time{}); err != nil {
		fail(w, http.StatusInternalServerError, "failed", "Streaming is not supported.")
		return
	}
	ch, ok := s.subscribe()
	if !ok {
		fail(w, http.StatusServiceUnavailable, "failed", "Too many open event streams.")
		return
	}
	defer s.unsubscribe(ch)

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	if _, err := fmt.Fprint(w, "retry: 2000\n\n"); err != nil {
		return
	}
	if rc.Flush() != nil {
		return
	}
	keep := time.NewTicker(s.keepAlive)
	defer keep.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-s.done:
			return
		case <-keep.C:
			if _, err := fmt.Fprint(w, ": keep-alive\n\n"); err != nil {
				return
			}
		case ev, open := <-ch:
			if !open {
				return
			}
			// json.Marshal output has no line breaks, so one data line is always enough.
			if _, err := fmt.Fprintf(w, "event: %s\ndata: %s\n\n", ev.name, ev.data); err != nil {
				return
			}
		}
		if rc.Flush() != nil {
			return
		}
	}
}

// cancelledEvent is the outcome of an account whose scan was cancelled before it finished: nothing new was saved
// for it, and that is not a failure.
func cancelledEvent(accountID string) accountEvent {
	return accountEvent{AccountID: accountID, Status: "cancelled", Message: "Scan cancelled."}
}

// scanSummary is what the state shows about the newest stored scan of an account.
func scanSummary(scans []*model.Scan) map[string]*model.Scan {
	out := map[string]*model.Scan{}
	for _, sc := range scans {
		if sc != nil {
			out[sc.AccountID] = sc
		}
	}
	return out
}
