// SPDX-License-Identifier: MIT
// Copyright (C) 2026 The go-zendure2mqtt Authors.

package diag

import (
	"strings"
	"sync"
	"time"

	"github.com/SukramJ/go-bridgeui/diagreport"

	"github.com/SukramJ/go-zendure2mqtt/internal/source"
)

// Timings of the connection reports.
const (
	// dropHistory is the log before a drop a connection report starts
	// with: what the session did before it ended.
	dropHistory = 2 * time.Minute
	// failHistory is the log before the first failed attempt of a run
	// that a failure report starts with.
	failHistory = 30 * time.Second
)

// Attempts turns the backends' attempts into connection reports: one for
// a subject's first outcome (trigger "start"), one when a run of failures
// reaches FailAfter ("failure"), and one for the first attempt after an
// established session dropped ("drop", with the log before the drop). The
// attempts of a failing subject and the ordinary successes record nothing.
//
// A report is cut when the outcome is known; its log is the subject's
// captured history since the attempt started — so the backends log the
// subject's attribute (sn) or their own ("subject": cloud).
type Attempts struct {
	// Store receives the reports; nil records nothing.
	Store *diagreport.Store
	// FailAfter is how many failures in a row make a failure report;
	// below 1 means 1. The local backend marks a unit unreachable after
	// two missed polls, and one miss is no failure.
	FailAfter int
	// Identify, when set, names the installation's identifiers in every
	// report, beside those of the attempt.
	Identify func(*diagreport.Recorder)
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu       sync.Mutex
	subjects map[string]*attemptState
}

type attemptState struct {
	// reported is set once the subject has a report: the next one is not
	// a start report.
	reported bool
	// fails counts the failures in a row; failedAt is when the first of
	// them started.
	fails    int
	failedAt time.Time
	// failReported is set once the current run of failures has its report.
	failReported bool
	// dropped is set when an established session ended.
	dropped bool
}

var _ source.Diagnostics = (*Attempts)(nil)

func (a *Attempts) now() time.Time {
	if a.Now != nil {
		return a.Now()
	}
	return time.Now()
}

func (a *Attempts) state(subject string) *attemptState {
	if a.subjects == nil {
		a.subjects = map[string]*attemptState{}
	}
	st, ok := a.subjects[subject]
	if !ok {
		st = &attemptState{}
		a.subjects[subject] = st
	}
	return st
}

// Dropped implements [source.Diagnostics].
func (a *Attempts) Dropped(subject string) {
	a.mu.Lock()
	a.state(subject).dropped = true
	a.mu.Unlock()
}

// Attempt implements [source.Diagnostics].
func (a *Attempts) Attempt(at source.Attempt) func(error) {
	start := a.now()
	return func(err error) {
		begin, ok := a.settle(at.Subject, start, err)
		if !ok || a.Store == nil {
			return
		}
		begin.Subject, begin.Model = at.Subject, at.Model
		rec := a.Store.Begin(diagreport.KindConnection, begin)
		if a.Identify != nil {
			a.Identify(rec)
		}
		if ids := nonEmpty(at.Identifiers); len(ids) > 0 {
			rec.Identify("device", ids...)
		}
		st := rec.Step(at.Step, diagreport.Attr{Key: "duration", Value: a.now().Sub(start).Round(time.Millisecond).String()})
		st.End(err)
		rec.Finish(err)
	}
}

// settle records err's outcome for subject and says whether it gets a
// report, and how it begins.
func (a *Attempts) settle(subject string, start time.Time, err error) (diagreport.Begin, bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	st := a.state(subject)
	since := func(t time.Time, before time.Duration) time.Duration {
		return a.now().Sub(t) + before
	}
	trigger := func(t string) string {
		if !st.reported {
			return "start"
		}
		return t
	}
	if err == nil {
		dropped, first := st.dropped, !st.reported
		st.fails, st.failReported, st.dropped = 0, false, false
		switch {
		case dropped:
			st.reported = true
			return diagreport.Begin{Trigger: "drop", History: since(start, dropHistory), KeepLog: true}, true
		case first:
			st.reported = true
			return diagreport.Begin{Trigger: "start", History: since(start, time.Second)}, true
		}
		return diagreport.Begin{}, false
	}
	if st.fails == 0 {
		st.failedAt = start
	}
	st.fails++
	if st.failReported || st.fails < max(a.FailAfter, 1) {
		return diagreport.Begin{}, false
	}
	t, history := "failure", since(st.failedAt, failHistory)
	if st.dropped {
		t, history = "drop", since(st.failedAt, dropHistory)
	}
	t = trigger(t)
	st.failReported, st.reported, st.dropped = true, true, false
	return diagreport.Begin{Trigger: t, History: history, KeepLog: true}, true
}

// nonEmpty drops empty identifiers.
func nonEmpty(ids []string) []string {
	out := ids[:0:0]
	for _, id := range ids {
		if strings.TrimSpace(id) != "" {
			out = append(out, id)
		}
	}
	return out
}
