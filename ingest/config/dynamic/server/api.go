/*************************************************************************
 * Copyright 2026 Gravwell, Inc. All rights reserved.
 * Contact: <legal@gravwell.io>
 *
 * This software may be modified and distributed under the terms of the
 * BSD 2-clause license. See the LICENSE file for details.
 **************************************************************************/

package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"
	"sync"
	"time"
	"uuid"

	"github.com/gravwell/gravwell/v4/ingest/config/dynamic"
	"github.com/gravwell/gravwell/v4/ingest/config/dynamic/rpc"
	"github.com/gravwell/gravwell/v4/ingest/log"
)

// pushTimeout bounds a call down to an ingester.  A wedged ingester must not hold an HTTP
// handler open.
const pushTimeout = 10 * time.Second

// API is the server side of the dynamic config protocol.  It owns the store and the set
// of connected ingesters.
type API struct {
	store ProtocolStore
	// full is the same store when it implements everything, which is how ForgetIngester
	// reaches storage without NewAPI demanding sixteen methods from a caller that only
	// wants to serve ingesters.  Resolved once here rather than asserted on every call.
	full Store
	// groups answers what groups an ingester is in, see WithGroupMembership.  Nil means
	// nobody is in any group.
	groups func(uuid.UUID) ([]string, error)
	lgr    *log.Logger

	mtx       sync.RWMutex
	ingesters map[uuid.UUID]*rpc.Session
}

// Option adjusts an API at construction.  Anything that varies by deployment goes through
// one of these rather than growing NewAPI another parameter that most callers pass nil to.
type Option func(*API)

// WithGroupMembership teaches the API what groups an ingester belongs to, which is what
// lets a configuration be pinned to a group.  fn is asked about the authenticated
// ingester's UUID and nothing else.
//
// Without it no ingester is in any group, so a runner pinned to one reaches nobody rather
// than everybody.  That is the safe direction, and it is what the test server does: it has
// no membership data to answer from.
//
// Membership is never taken off the wire.  An ingester that could name its own groups in a
// poll body would be claiming every configuration pinned to any group it cared to name,
// which is why listRunners discards what the body said and asks this instead.
func WithGroupMembership(fn func(uuid.UUID) ([]string, error)) Option {
	return func(a *API) { a.groups = fn }
}

// NewAPI builds the server half.  It takes only ProtocolStore: serving ingesters needs
// four methods, and a caller that is not also serving a management interface should not
// have to implement the rest to get there.
func NewAPI(store ProtocolStore, lgr *log.Logger, opts ...Option) *API {
	if lgr == nil {
		lgr = log.NewDiscardLogger()
	}
	full, _ := store.(Store)
	a := &API{
		store:     store,
		full:      full,
		lgr:       lgr,
		ingesters: map[uuid.UUID]*rpc.Session{},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	return a
}

// groupsOf is the groups the server says an ingester belongs to.
func (a *API) groupsOf(id uuid.UUID) (groups []string, err error) {
	if a.groups == nil || id == uuid.Nil() {
		return nil, nil
	}
	if groups, err = a.groups(id); err != nil {
		return nil, fmt.Errorf("failed to read the groups of %v %w", id, err)
	}
	return
}

// Mux builds the method set we expose to ingesters.
func (a *API) Mux() (m *rpc.Mux, err error) {
	m = rpc.NewMux()
	if err = m.Register(dynamic.MethodRegisterKinds, a.registerKinds); err != nil {
		return
	}
	if err = m.Register(dynamic.MethodListRunners, a.listRunners); err != nil {
		return
	}
	err = m.Register(dynamic.MethodReportStatus, a.reportStatus)
	return
}

// OnSession tracks a connected ingester for the life of its session, so the UI has
// somewhere to push a config change.
//
// One UUID has one session.  A new one replaces whatever was tracked for its UUID and the
// old one is closed.  Usually the old one is already dead, a reconnect after a dropped
// connection, but nothing guarantees that: a cloned host carrying the same Ingester-UUID,
// or anyone holding the token, can authenticate as a UUID that is already connected.  Left
// open, the old session keeps polling untracked, so both receive a singleton pinned to
// that UUID, pushes skip one of them, and ForgetIngester believes it is not connected.
func (a *API) OnSession(s *rpc.Session) {
	id := s.ID()
	if _, ok := a.track(s); !ok {
		// a newer session for this UUID got here first, through its own calls or its
		// own OnSession: this one is the stale copy, and track already closed it
		return
	}
	a.lgr.Info("ingester connected",
		log.KV("id", id),
		log.KV("class", s.Class()),
		log.KV("remote", s.RemoteAddr()))

	<-s.Done()

	a.untrack(s)
	a.lgr.Info("ingester disconnected", log.KV("id", id), log.KVErr(s.Err()))
}

// track makes s the session tracked for its UUID unless a newer one already is.  Of two
// sessions for one UUID the newer wins, whichever of them reaches here first: OnSession
// runs alongside a session's first calls, so a reconnect's first call can arrive before
// its OnSession has replaced the previous session, and arrival order says nothing.
//
// The loser is closed.  first reports that s was not tracked before this call, and ok
// that s is the tracked session afterwards.
func (a *API) track(s *rpc.Session) (first, ok bool) {
	id := s.ID()
	a.mtx.Lock()
	cur, tracked := a.ingesters[id]
	switch {
	case cur == s:
		ok = true
	case !tracked || s.NewerThan(cur):
		a.ingesters[id] = s
		first, ok = true, true
	}
	a.mtx.Unlock()

	switch {
	case !ok:
		a.lgr.Warn("closing a session a newer one for the same ingester replaced",
			log.KV("id", id),
			log.KV("remote", s.RemoteAddr()),
			log.KV("newer-remote", cur.RemoteAddr()))
		s.Close()
	case tracked && cur != s:
		a.lgr.Warn("ingester connected again while its previous session was open, closing the previous one",
			log.KV("id", id),
			log.KV("remote", s.RemoteAddr()),
			log.KV("previous-remote", cur.RemoteAddr()))
		cur.Close()
	}
	return
}

// untrack drops s from the tracked set unless a newer session has already replaced it.
func (a *API) untrack(s *rpc.Session) {
	a.mtx.Lock()
	if cur, ok := a.ingesters[s.ID()]; ok && cur == s {
		delete(a.ingesters, s.ID())
	}
	a.mtx.Unlock()
}

// ErrIngesterConnected is returned when an operation requires an ingester that is not
// currently talking to this server.
var ErrIngesterConnected = errors.New("ingester is connected")

// ForgetIngester drops what an ingester this server is not currently talking to has
// reported: its registrations and its statuses, and depending on the store its record
// (see Store.ForgetIngester).
//
// A connected one is refused.  Both delivery paths take an ingester's kinds from its
// registrations, so forgetting a live ingester would stop its polls and pushes alike
// until it happened to register again, with nothing anywhere reporting why.
//
// The guard lives here rather than in each caller so that a webserver and the test server
// cannot disagree about it.  A store knows nothing about sessions and cannot enforce this.
//
// For the case the feature exists for, a decommissioned box, the refusal costs nothing:
// such a box is not connected.
func (a *API) ForgetIngester(id uuid.UUID) error {
	if a.full == nil {
		return errors.New("this store serves the protocol only, it cannot forget an ingester")
	}
	// the lock is held across the check and the forget, so an ingester cannot connect
	// and register in between and have that registration deleted while it is live, and a
	// write already under way finishes first, see hold
	a.mtx.Lock()
	defer a.mtx.Unlock()
	if _, ok := a.ingesters[id]; ok {
		return fmt.Errorf("%w %v, stop or disconnect it first", ErrIngesterConnected, id)
	}
	if err := a.full.ForgetIngester(id); err != nil {
		return err
	}
	a.lgr.Info("forgot ingester", log.KV("ingester", id))
	return nil
}

// Connected lists the ingesters we can currently push to.
func (a *API) Connected() (r []*rpc.Session) {
	a.mtx.RLock()
	defer a.mtx.RUnlock()
	for _, s := range a.ingesters {
		r = append(r, s)
	}
	return
}

// registerKinds stores everything an ingester says it can run, keyed by that ingester.
//
// The identity comes from the session rather than from the body.  The handshake is what
// proves who the peer is, so a body that claims a different UUID is ignored rather than
// believed, otherwise any authenticated ingester could overwrite another's registrations.
func (a *API) registerKinds(ctx context.Context, params json.RawMessage) (any, error) {
	id, ok := sessionID(ctx)
	if !ok {
		return nil, fmt.Errorf("no session identity")
	}
	var req dynamic.RegisterKindsRequest
	if err := json.Unmarshal(params, &req); err != nil {
		return nil, fmt.Errorf("bad registration %w", err)
	}
	// the class comes from the session too, for the same reason the UUID does.  An
	// empty session class is an answer, not an invitation to read the body instead: an
	// ingester that authenticated with no class would otherwise be listed under any
	// class it cared to name while never being able to receive that class's runners.
	var class string
	if sess, ok := rpc.SessionFrom(ctx); ok {
		class = sess.Class()
	}
	release, err := a.hold(ctx)
	if err != nil {
		return nil, err
	}
	err = a.store.ReplaceKinds(id, class, req.Kinds)
	release()
	if err != nil {
		return nil, err
	}
	a.lgr.Info("registered kinds",
		log.KV("ingester", id),
		log.KV("class", class),
		log.KV("count", len(req.Kinds)))
	return map[string]any{`ok`: true}, nil
}

// listRunners hands an ingester the configurations it should be running: the ones whose
// kind it can actually run and whose assignment names it, its class, or nobody.
func (a *API) listRunners(ctx context.Context, params json.RawMessage) (any, error) {
	var q dynamic.RunnerQuery
	if len(params) > 0 {
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, fmt.Errorf("bad query %w", err)
		}
	}
	// the identity is the session's, not whatever the body asked for.  A configuration
	// pinned to specific UUIDs or classes would be trivially reachable otherwise, an
	// ingester would just claim to be someone it is not.  No session identity, or the
	// nil one, gets nothing: every other handler refuses it, and this one hands out the
	// configurations.
	id, ok := sessionID(ctx)
	if !ok {
		return nil, fmt.Errorf("no session identity")
	} else if err := a.claim(ctx); err != nil {
		return nil, err
	}
	sess, _ := rpc.SessionFrom(ctx)
	q.ID = id
	q.Class = sess.Class()
	// the kinds are the ones this ingester registered, see RunnerQuery: the body can
	// only narrow them.  Taking the body's word would hand configurations to an ingester
	// that never registered, or that was forgotten, which is the rule the catalog and
	// the push path already follow.
	kinds, err := a.store.IngesterKinds(q.ID)
	if err != nil {
		return nil, err
	}
	registered := make(map[string]bool, len(kinds))
	for _, k := range kinds {
		registered[k.Kind] = true
	}
	q.Kinds = slices.DeleteFunc(q.Kinds, func(k string) bool { return !registered[k] })
	// SingletonKinds is kept from the body, it can only ever narrow what this ingester
	// is handed, and the kinds its registrations declare singletons are added to it
	q.SingletonKinds = append(q.SingletonKinds, singletonKinds(kinds)...)
	// groups are the same story and are overwritten rather than defaulted, so a body that
	// named some does not keep them, see WithGroupMembership
	groups, err := a.groupsOf(q.ID)
	if err != nil {
		return nil, err
	}
	q.Groups = groups
	all, err := a.store.Runners()
	if err != nil {
		return nil, err
	}
	var set dynamic.RunnerSet
	for _, rd := range all {
		if q.Matches(rd) {
			set.Runners = append(set.Runners, rd)
		}
	}
	a.lgr.Info("listed runners",
		log.KV("ingester", q.ID),
		log.KV("class", q.Class),
		log.KV("kinds", len(q.Kinds)),
		log.KV("matched", len(set.Runners)))
	return set, nil
}

// reportStatus records what an ingester makes of the configurations it was handed.
//
// The identity comes from the session rather than the body, for the same reason
// registerKinds takes it from there: otherwise any authenticated ingester could plant a
// failure against another one's name, or clear a real one.
//
// The report is the complete set for that ingester, so it replaces rather than merges,
// which is what lets a runner that has come good clear itself.
func (a *API) reportStatus(ctx context.Context, params json.RawMessage) (any, error) {
	id, ok := sessionID(ctx)
	if !ok {
		return nil, fmt.Errorf("no session identity")
	}
	var req dynamic.ReportStatusRequest
	if len(params) > 0 {
		if err := json.Unmarshal(params, &req); err != nil {
			return nil, fmt.Errorf("bad status report %w", err)
		}
	}
	release, err := a.hold(ctx)
	if err != nil {
		return nil, err
	}
	err = a.store.ReplaceStatuses(id, req.Statuses)
	release()
	if err != nil {
		return nil, err
	}
	var bad int
	for _, rs := range req.Statuses {
		if !rs.OK() {
			bad++
		}
	}
	a.lgr.Info("recorded runner status",
		log.KV("ingester", id),
		log.KV("reported", len(req.Statuses)),
		log.KV("failing", bad))
	return map[string]any{`ok`: true}, nil
}

// Push sends a configuration down to the connected ingesters it is actually meant for,
// and reports which ones took it.
//
// The assignment is applied here, not just at poll time.  A push is how a change reaches
// an ingester promptly, so if it ignored the assignment a configuration pinned to one
// ingester would still land on every other one the moment it was saved, and the pinning
// would only work until the next save.  The rule is the same RunnerQuery.Matches the poll
// uses, so the two paths cannot disagree.
//
// With no ingester connected, or none that the configuration is meant for, it is simply
// stored and picked up on the next poll.  That is a normal state, not a failure.
func (a *API) Push(rd dynamic.RunnerDefinition) (delivered int, errs []string) {
	sessions := a.Connected()
	if len(sessions) == 0 {
		return
	}
	targets := make([]*rpc.Session, 0, len(sessions))
	var others []*rpc.Session
	for _, s := range sessions {
		switch a.targeted(s, rd) {
		case pushApply:
			targets = append(targets, s)
		case pushRefresh:
			others = append(others, s)
		}
	}
	// A push can only add or change, so an ingester that can run the kind but is no
	// longer meant to have this configuration, the old owner of a re-pinned singleton
	// for instance, would keep running it until its next poll.  Asking those to poll now
	// is what takes it off them promptly.  Nothing waits on it and nothing is reported:
	// it is a hint, the poll is still what decides.
	for _, s := range others {
		go func(s *rpc.Session) {
			ctx, cf := context.WithTimeout(context.Background(), pushTimeout)
			defer cf()
			if err := s.Call(ctx, dynamic.MethodRefresh, nil, nil); err != nil {
				a.lgr.Debug("ingester did not take a refresh", log.KV("id", s.ID()), log.KVErr(err))
			}
		}(s)
	}
	if len(targets) == 0 {
		return
	}

	// Each ingester gets its own deadline and its own goroutine.  Sharing one timeout
	// across the loop meant the budget was spent rather than applied: with enough
	// ingesters the ones at the back were reported as having refused a configuration they
	// were never actually asked about, and one slow ingester was enough to do it.  Running
	// them together also keeps the handler that is waiting on this from being held open
	// for the sum of every ingester's timeout.
	type outcome struct {
		id  uuid.UUID
		err error
	}
	results := make(chan outcome, len(targets))
	var wg sync.WaitGroup
	for _, s := range targets {
		wg.Add(1)
		go func(s *rpc.Session) {
			defer wg.Done()
			ctx, cf := context.WithTimeout(context.Background(), pushTimeout)
			defer cf()
			results <- outcome{id: s.ID(), err: s.Call(ctx, dynamic.MethodApplyConfig, rd, nil)}
		}(s)
	}
	wg.Wait()
	close(results)

	for res := range results {
		if res.err != nil {
			a.lgr.Error("failed to push config",
				log.KV("id", res.id),
				log.KV("kind", rd.Kind),
				log.KV("name", rd.Name), log.KVErr(res.err))
			errs = append(errs, fmt.Sprintf("%v: %v", res.id, res.err))
			continue
		}
		delivered++
	}
	// the map iteration behind Connected has no order, so give the operator a stable one
	sort.Strings(errs)
	return
}

// pushAction is what Push does about one connected ingester.
type pushAction int

const (
	pushSkip    pushAction = iota // cannot run the kind, or we cannot tell
	pushApply                     // meant for it, send the configuration
	pushRefresh                   // can run the kind but is not meant to have this one
)

// targeted decides what a configuration means to one connected ingester, using the kinds
// that ingester registered and the identity its session authenticated with.
func (a *API) targeted(s *rpc.Session, rd dynamic.RunnerDefinition) pushAction {
	kinds, err := a.store.IngesterKinds(s.ID())
	if err != nil {
		a.lgr.Error("failed to read an ingester's kinds", log.KV("id", s.ID()), log.KVErr(err))
		return pushSkip // we cannot show it is meant for them, so do not send it
	}
	groups, err := a.groupsOf(s.ID())
	if err != nil {
		a.lgr.Error("failed to read an ingester's groups", log.KV("id", s.ID()), log.KVErr(err))
		// we cannot show it is meant for them, so do not send it, but a refresh is
		// harmless and lets the poll decide
		groups = nil
	}
	q := dynamic.RunnerQuery{ID: s.ID(), Class: s.Class(), Groups: groups, SingletonKinds: singletonKinds(kinds)}
	for _, k := range kinds {
		q.Kinds = append(q.Kinds, k.Kind)
	}
	if err == nil && q.Matches(rd) {
		return pushApply
	} else if slices.Contains(q.Kinds, rd.Kind) {
		return pushRefresh
	}
	return pushSkip
}

// claim makes sure the calling session is the one tracked for its UUID before a handler
// touches the store on its behalf.
//
// A session replaced by a newer one for the same UUID is refused, see track.  One not
// tracked yet is tracked here: OnSession runs alongside a session's first calls rather
// than before them, and an untracked session registering kinds is what ForgetIngester
// would otherwise race, finding nobody connected and deleting the registration that
// session had just written.  Tracking under the lock ForgetIngester holds closes that for
// a session that has not been tracked yet; hold closes it for a write still running when
// the session ends.
func (a *API) claim(ctx context.Context) error {
	s, ok := rpc.SessionFrom(ctx)
	if !ok {
		return nil
	}
	first, ok := a.track(s)
	if !ok {
		return errSuperseded
	} else if first {
		// OnSession drops it when it ends, but an API used without OnSession would
		// otherwise list it as connected forever
		go func() {
			<-s.Done()
			a.untrack(s)
		}()
	}
	return nil
}

// hold is claim for a handler about to write to the store on the session's behalf.  It
// returns holding the read side of the lock that ForgetIngester and track take for
// writing, and the caller writes and then calls release.
//
// claim alone only says the session was current when it was checked.  A write that is
// still running when the session drops, or when a newer session for the same UUID
// replaces it, would otherwise land afterwards: a forgotten ingester would come back
// registered, and a superseded session would overwrite its replacement.  Held across the
// write, neither can happen in between, and once either has happened the check here
// refuses.  Nothing called while holding it may take a.mtx again.
func (a *API) hold(ctx context.Context) (release func(), err error) {
	if err = a.claim(ctx); err != nil {
		return nil, err
	}
	s, ok := rpc.SessionFrom(ctx)
	if !ok {
		return func() {}, nil
	}
	a.mtx.RLock()
	if a.ingesters[s.ID()] != s {
		// dropped or replaced between the claim and here
		a.mtx.RUnlock()
		return nil, errSuperseded
	}
	return a.mtx.RUnlock, nil
}

// errSuperseded refuses a call from a session a newer one for the same UUID replaced.
var errSuperseded = errors.New("this session was replaced by a newer one for the same ingester")

// singletonKinds names the kinds an ingester's own registrations declare singletons,
// which RunnerQuery.Matches adds to whatever the query already said.
func singletonKinds(kinds []dynamic.RunnerDefinition) (r []string) {
	for _, k := range kinds {
		if k.Singleton {
			r = append(r, k.Kind)
		}
	}
	return
}

// sessionID pulls the calling ingester's UUID out of the handler context.  The identity
// comes from the authenticated session rather than from the request body, so an ingester
// cannot register kinds or claim configurations on behalf of another.
func sessionID(ctx context.Context) (id uuid.UUID, ok bool) {
	var s *rpc.Session
	if s, ok = rpc.SessionFrom(ctx); !ok {
		return
	}
	id = s.ID()
	ok = id != uuid.Nil()
	return
}
