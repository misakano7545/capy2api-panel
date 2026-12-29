package server

import (
	"context"
	"fmt"
	"sync"
	"time"
)

const (
	defaultSessionTTL    = 30 * time.Minute
	defaultSessionMax    = 2000
	sessionSweepInterval = 5 * time.Minute
	maxAutoSlots         = 32
)

// chatSession binds a chat key to a Capy jam for stickiness.
type chatSession struct {
	jamID       string
	orgID       string
	uid         string
	lastEventID string // SSE/event cursor already consumed for this jam

	// Conversation lineage metadata. Written before put() and afterwards only
	// through markTurn under sessionStore.mu, so resolveAuto can inspect it
	// safely without racing an in-flight request.
	baseKey      string // auto anchor this slot belongs to ("" for explicit keys)
	model        string // model id bound to this jam
	instrSig     string // directive hash; a changed tool catalog requires a fresh jam
	systemSig    string // system/developer prompt hash (change policy below)
	userCount    int    // number of user messages in the last completed turn
	lastReqSig   string // digest of the last request messages
	lastReplySig string // digest of what the gateway returned as assistant message
	historySig   string // digest of the full history through the last assistant turn
	completed    bool   // true after at least one successful turn

	// needsCursorResync marks a jam whose last stream stopped at a committed
	// transcript before the stream itself ended. The next warm turn refreshes
	// its SSE cursor from the thread's latest event before posting, so trailing
	// events from the previous turn cannot replay as the new answer.
	needsCursorResync bool

	// Latest context accounting observed asynchronously from Capy's app API.
	contextUsed   int
	contextBudget int

	// Proactive rotation: set asynchronously when observed context crosses the
	// configured threshold; the next turn consumes it and starts a fresh jam.
	needsRotate  bool
	rotateReason string
}

func (s *chatSession) continues(fp autoFingerprint) bool {
	// A delta-only client has no assistant history to compare.
	if !fp.HasAssistant {
		return true
	}
	return s.completed && s.lastReplySig != "" && fp.LastAssistantSig == s.lastReplySig && fp.UserCount >= s.userCount
}

// autoFingerprint describes the shape of the incoming request for automatic
// conversation matching.
type autoFingerprint struct {
	RequestSig       string
	UserCount        int
	HasAssistant     bool
	LastAssistantSig string
	HistorySig       string
	Model            string
	SystemSig        string
	InstrSig         string
}

// sessionStore binds a chat key to a chatSession with TTL + LRU bounds and
// per-key serialization so two concurrent requests for one conversation cannot
// both post into the same jam.
//
// Automatic conversations can share one base anchor (notably two chats whose
// first user message is identical). Those live in separate slots under
// autoIndex and are matched by lineage: the assistant message the client sends
// back identifies which earlier jam produced it.
type sessionStore struct {
	slotSeq uint64
	ttl     time.Duration
	max     int

	mu        sync.Mutex
	m         map[string]*sessEntry
	autoIndex map[string][]string
	locks     map[string]*keyLock
	hits      uint64
	misses    uint64
	evictions uint64

	persistPath string
	dirty       bool
	saves       uint64
	lastSaveErr string

	inUse   map[evictedSession]*jamUse
	onEvict func([]evictedSession)
}

type evictedSession struct {
	jamID string
	orgID string
	uid   string
}

// SetOnEvict registers a callback invoked outside ss.mu whenever an entry with
// a non-empty jamID is evicted by capacity LRU or expired by TTL.
func (ss *sessionStore) SetOnEvict(fn func([]evictedSession)) {
	ss.mu.Lock()
	ss.onEvict = fn
	ss.mu.Unlock()
}

type jamUse struct {
	refs    int
	retired bool
}

// holdLocked pins this upstream identity, not the replaceable session key.
func (ss *sessionStore) holdLocked(id evictedSession) func() {
	u := ss.inUse[id]
	if u == nil {
		u = &jamUse{}
		ss.inUse[id] = u
	}
	u.refs++
	return func() {
		ss.mu.Lock()
		u.refs--
		if u.refs != 0 {
			ss.mu.Unlock()
			return
		}
		delete(ss.inUse, id)
		if u.retired {
			ss.unlockAndNotify([]evictedSession{id})
		} else {
			ss.mu.Unlock()
		}
	}
}

// unlockAndNotify finishes an eviction batch while membership and reference
// counts are stable, then invokes the external callback off-lock.
func (ss *sessionStore) unlockAndNotify(batch []evictedSession) {
	notify := ss.onEvict
	if len(batch) == 0 || notify == nil {
		ss.mu.Unlock()
		return
	}
	pending := make(map[evictedSession]bool, len(batch))
	for _, id := range batch {
		pending[id] = true
	}
	// Restored snapshots can bind a single upstream jam under multiple keys.
	for _, e := range ss.m {
		if s := e.sess; s != nil {
			delete(pending, evictedSession{s.jamID, s.orgID, s.uid})
		}
	}
	ready := batch[:0]
	for _, id := range batch {
		if !pending[id] {
			continue
		}
		delete(pending, id)
		if u := ss.inUse[id]; u != nil {
			u.retired = true
		} else {
			ready = append(ready, id)
		}
	}
	ss.mu.Unlock()
	if len(ready) > 0 {
		notify(ready)
	}
}

type sessEntry struct {
	sess      *chatSession
	expiresAt time.Time
	lastUsed  time.Time
	// lastTurn is when the last turn actually completed. lastUsed refreshes on
	// every lookup, so idle-gap metrics must use this instead.
	lastTurn time.Time
}

type keyLock struct {
	token chan struct{}
	refs  int
}

func newSessionStore(ttl time.Duration, max int) *sessionStore {
	if ttl <= 0 {
		ttl = defaultSessionTTL
	}
	if max <= 0 {
		max = defaultSessionMax
	}
	return &sessionStore{
		ttl:       ttl,
		max:       max,
		m:         map[string]*sessEntry{},
		autoIndex: map[string][]string{},
		locks:     map[string]*keyLock{},
		inUse:     map[evictedSession]*jamUse{},
	}
}

// dropLocked removes one entry and its auto-index reference. Caller holds mu.
// Returns the evicted jam metadata when the dropped entry carried a jamID.
func (ss *sessionStore) dropLocked(key string) []evictedSession {
	e, ok := ss.m[key]
	if !ok {
		return nil
	}
	delete(ss.m, key)
	var ev []evictedSession
	if e.sess != nil {
		if e.sess.jamID != "" {
			id := evictedSession{e.sess.jamID, e.sess.orgID, e.sess.uid}
			ev = []evictedSession{id}
		}
		if e.sess.baseKey != "" {
			slots := ss.autoIndex[e.sess.baseKey]
			for i, k := range slots {
				if k == key {
					slots = append(slots[:i], slots[i+1:]...)
					break
				}
			}
			if len(slots) == 0 {
				delete(ss.autoIndex, e.sess.baseKey)
			} else {
				ss.autoIndex[e.sess.baseKey] = slots
			}
		}
	}
	ss.dirty = true
	return ev
}

func (ss *sessionStore) get(key string) *chatSession {
	s, _ := ss.lookup(key, false)
	return s
}

func (ss *sessionStore) lookup(key string, hold bool) (*chatSession, func()) {
	if key == "" {
		return nil, nil
	}
	var ev []evictedSession
	ss.mu.Lock()
	defer func() { ss.unlockAndNotify(ev) }()
	e, ok := ss.m[key]
	if !ok {
		ss.misses++
		return nil, nil
	}
	now := time.Now()
	if now.After(e.expiresAt) {
		ev = ss.dropLocked(key)
		ss.misses++
		return nil, nil
	}
	e.lastUsed = now
	// Sliding TTL: an active conversation keeps its warm jam alive as long as
	// turns keep arriving, instead of expiring 30 minutes after creation.
	e.expiresAt = now.Add(ss.ttl)
	ss.hits++
	copy := *e.sess
	if hold && copy.jamID != "" {
		return &copy, ss.holdLocked(evictedSession{copy.jamID, copy.orgID, copy.uid})
	}
	return &copy, nil
}

func (ss *sessionStore) put(key string, s *chatSession) {
	if key == "" || s == nil {
		return
	}
	var ev []evictedSession
	ss.mu.Lock()
	defer func() { ss.unlockAndNotify(ev) }()
	now := time.Now()
	if _, exists := ss.m[key]; !exists && ss.max > 0 && len(ss.m) >= ss.max {
		ev = ss.evictOldestLocked()
	}
	ss.m[key] = &sessEntry{sess: s, expiresAt: now.Add(ss.ttl), lastUsed: now}
	ss.dirty = true
	if s.baseKey == "" {
		return
	}
	slots := ss.autoIndex[s.baseKey]
	found := false
	for _, k := range slots {
		if k == key {
			found = true
			break
		}
	}
	if !found {
		slots = append(slots, key)
		if len(slots) > maxAutoSlots {
			slots = slots[len(slots)-maxAutoSlots:]
		}
		ss.autoIndex[s.baseKey] = slots
	}
}

// resolveAuto returns the storage key for an automatic (content-anchored)
// conversation. It prefers the slot whose complete history matches the
// assistant message the client sent back; a lone candidate stays warm across
// client-side compaction/pruning, while multiple ambiguous candidates start a
// fresh slot so two chats never share one jam. A request without assistant
// history always opens a new chat: identical first turns are indistinguishable
// from two clients starting separate chats, and merging them leaked context.
func (ss *sessionStore) resolveAuto(base string, fp autoFingerprint) string {
	if base == "" {
		return ""
	}
	var evicted []evictedSession
	ss.mu.Lock()
	defer func() { ss.unlockAndNotify(evicted) }()
	now := time.Now()

	slots := append([]string(nil), ss.autoIndex[base]...)
	live := make([]string, 0, len(slots))
	for _, k := range slots {
		e := ss.m[k]
		if e == nil || now.After(e.expiresAt) {
			if e != nil {
				evicted = append(evicted, ss.dropLocked(k)...)
			}
			continue
		}
		live = append(live, k)
	}
	if len(live) == 0 {
		delete(ss.autoIndex, base)
	} else {
		ss.autoIndex[base] = live
	}

	bestKey := ""
	var bestUsed time.Time
	type autoCandidate struct {
		key   string
		used  time.Time
		exact bool
	}
	candidates := make([]autoCandidate, 0, 2)
	for _, k := range ss.autoIndex[base] {
		e := ss.m[k]
		if !autoEntryMatches(e, fp) {
			continue
		}
		candidates = append(candidates, autoCandidate{
			key:   k,
			used:  e.lastUsed,
			exact: e.sess.historySig != "" && fp.HistorySig != "" && e.sess.historySig == fp.HistorySig,
		})
	}
	// Prefer the slot whose complete history matches; that disambiguates two
	// threads sharing an opening prompt and even an identical last reply.
	for _, c := range candidates {
		if c.exact && (bestKey == "" || c.used.After(bestUsed)) {
			bestKey, bestUsed = c.key, c.used
		}
	}
	if bestKey == "" && len(candidates) == 1 {
		// A lone candidate usually means the client compacted or pruned older
		// history while staying in the same conversation. Keep that jam warm.
		// With two or more candidates and no exact history match, guessing would
		// risk attaching this request to the wrong conversation, so start fresh.
		bestKey = candidates[0].key
	}
	if bestKey != "" {
		return bestKey
	}

	// Concurrent requests can share the same clock tick before either is bound.
	ss.slotSeq++
	return fmt.Sprintf("%s~%x-%x", base, now.UnixNano(), ss.slotSeq)
}

func autoEntryMatches(e *sessEntry, fp autoFingerprint) bool {
	s := e.sess
	if s == nil || s.jamID == "" || !fp.HasAssistant {
		return false
	}
	// A continuing conversation (including a tool-result turn) sends back the
	// assistant message the gateway produced. The last reply digest narrows
	// candidates; resolveAuto then prefers an exact full-history match and
	// refuses to guess when several slots remain ambiguous.
	if s.lastReplySig == "" || fp.LastAssistantSig != s.lastReplySig || fp.UserCount < s.userCount {
		return false
	}
	return fp.Model == "" || s.model == "" || fp.Model == s.model
}

// markTurn records the completed turn's lineage so the next request can be
// matched to this slot. historySig is the digest of the request messages plus
// the assistant reply just emitted. It also renews the sliding TTL.
func (ss *sessionStore) markTurn(key string, fp autoFingerprint, replySig, historySig, instrSig, systemSig string) {
	if key == "" {
		return
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	e, ok := ss.m[key]
	if !ok || e.sess == nil {
		return
	}
	e.sess.userCount = fp.UserCount
	e.sess.lastReqSig = fp.RequestSig
	e.sess.lastReplySig = replySig
	e.sess.historySig = historySig
	e.sess.instrSig = instrSig
	e.sess.systemSig = systemSig
	e.sess.completed = true
	now := time.Now()
	e.lastUsed = now
	e.lastTurn = now
	e.expiresAt = now.Add(ss.ttl)
	ss.dirty = true
}

// markCursorResync flags a session whose SSE cursor may have trailing events
// from the turn that just finished.
func (ss *sessionStore) markCursorResync(key string) {
	if key == "" {
		return
	}
	ss.mu.Lock()
	if e, ok := ss.m[key]; ok && e.sess != nil && !e.sess.needsCursorResync {
		e.sess.needsCursorResync = true
		ss.dirty = true
	}
	ss.mu.Unlock()
}

// clearCursorResync clears the resync flag after the cursor was anchored to
// the thread's latest event.
func (ss *sessionStore) clearCursorResync(key string) {
	if key == "" {
		return
	}
	ss.mu.Lock()
	if e, ok := ss.m[key]; ok && e.sess != nil && e.sess.needsCursorResync {
		e.sess.needsCursorResync = false
		ss.dirty = true
	}
	ss.mu.Unlock()
}

// updateCursor records the consumed event cursor and marks the table dirty so
// the persisted copy stays in sync with warm jams.
func (ss *sessionStore) updateCursor(key, cursor string) {
	if key == "" || cursor == "" {
		return
	}
	ss.mu.Lock()
	if e, ok := ss.m[key]; ok && e.sess != nil && e.sess.lastEventID != cursor {
		e.sess.lastEventID = cursor
		ss.dirty = true
	}
	ss.mu.Unlock()
}

// Apply delayed metrics only to the jam they describe, under one lock.
func (ss *sessionStore) observeJam(key, jam string, used, budget int, rotate bool) bool {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	e := ss.m[key]
	if e == nil || e.sess == nil || e.sess.jamID != jam {
		return false
	}
	e.sess.contextUsed = used
	e.sess.contextBudget = budget
	if rotate {
		e.sess.needsRotate = true
		e.sess.rotateReason = "context_threshold"
	}
	ss.dirty = true
	return true
}

// idleGap returns how long since the session's last completed turn (ms).
func (ss *sessionStore) idleGap(key string) int64 {
	if key == "" {
		return 0
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	e, ok := ss.m[key]
	if !ok {
		return 0
	}
	ref := e.lastTurn
	if ref.IsZero() {
		ref = e.lastUsed
	}
	if ref.IsZero() {
		return 0
	}
	d := time.Since(ref)
	if d < 0 {
		return 0
	}
	return d.Milliseconds()
}

// markRotate flags a session to start a fresh jam on the next turn.
func (ss *sessionStore) markRotate(key, reason string) {
	if key == "" {
		return
	}
	ss.mu.Lock()
	if e, ok := ss.m[key]; ok && e.sess != nil {
		e.sess.needsRotate = true
		e.sess.rotateReason = reason
		ss.dirty = true
	}
	ss.mu.Unlock()
}

// consumeRotate returns and clears a pending rotation reason.
func (ss *sessionStore) consumeRotate(key string) string {
	if key == "" {
		return ""
	}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	e, ok := ss.m[key]
	if !ok || e.sess == nil || !e.sess.needsRotate {
		return ""
	}
	reason := e.sess.rotateReason
	if reason == "" {
		reason = "context_threshold"
	}
	e.sess.needsRotate = false
	e.sess.rotateReason = ""
	ss.dirty = true
	return reason
}

// rebind replaces the bound jam after a rebuild so the session slot follows
// the new thread without racing concurrent reads.
func (ss *sessionStore) rebind(key string, s *chatSession) {
	if key == "" || s == nil {
		return
	}
	ss.mu.Lock()
	e, ok := ss.m[key]
	if !ok {
		ss.mu.Unlock()
		ss.put(key, s)
		return
	}
	e.sess = s
	now := time.Now()
	e.lastUsed = now
	e.expiresAt = now.Add(ss.ttl)
	ss.dirty = true
	ss.mu.Unlock()
}

func (ss *sessionStore) evictOldestLocked() []evictedSession {
	var oldestKey string
	var oldest time.Time
	for k, e := range ss.m {
		if oldestKey == "" || e.lastUsed.Before(oldest) {
			oldestKey, oldest = k, e.lastUsed
		}
	}
	if oldestKey != "" {
		ev := ss.dropLocked(oldestKey)
		ss.evictions++
		return ev
	}
	return nil
}

func (ss *sessionStore) sweep(now time.Time) int {
	var evicted []evictedSession
	ss.mu.Lock()
	defer func() { ss.unlockAndNotify(evicted) }()
	removed := 0
	for k, e := range ss.m {
		if now.After(e.expiresAt) {
			evicted = append(evicted, ss.dropLocked(k)...)
			removed++
		}
	}
	return removed
}

// RunSweeper periodically drops expired sessions until ctx is cancelled.
func (ss *sessionStore) RunSweeper(ctx context.Context) {
	ticker := time.NewTicker(sessionSweepInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			ss.sweep(now)
		}
	}
}

// lockKey serializes requests sharing a chat key. It returns a release func;
// waiting respects ctx.
func (ss *sessionStore) lockKey(ctx context.Context, key string) (func(), error) {
	if key == "" {
		return func() {}, nil
	}
	ss.mu.Lock()
	l, ok := ss.locks[key]
	if !ok {
		l = &keyLock{token: make(chan struct{}, 1)}
		l.token <- struct{}{}
		ss.locks[key] = l
	}
	l.refs++
	ss.mu.Unlock()

	select {
	case <-l.token:
		return func() { ss.unlockKey(key, l) }, nil
	case <-ctx.Done():
		ss.mu.Lock()
		l.refs--
		if l.refs == 0 {
			delete(ss.locks, key)
		}
		ss.mu.Unlock()
		return nil, ctx.Err()
	}
}

func (ss *sessionStore) unlockKey(key string, l *keyLock) {
	l.token <- struct{}{}
	ss.mu.Lock()
	l.refs--
	if l.refs == 0 {
		delete(ss.locks, key)
	}
	ss.mu.Unlock()
}

// SessionStats is the sticky-session view for status/metrics.
type SessionStats struct {
	Entries     int     `json:"entries"`
	Max         int     `json:"max"`
	Hits        uint64  `json:"hits"`
	Misses      uint64  `json:"misses"`
	HitRate     float64 `json:"hit_rate"`
	Evictions   uint64  `json:"evictions"`
	ActiveLocks int     `json:"active_locks"`
	Persisted   bool    `json:"persisted"`
	SaveCount   uint64  `json:"save_count,omitempty"`
	LastSaveErr string  `json:"last_save_error,omitempty"`
}

func (ss *sessionStore) Stats() SessionStats {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	out := SessionStats{
		Entries:     len(ss.m),
		Max:         ss.max,
		Hits:        ss.hits,
		Misses:      ss.misses,
		Evictions:   ss.evictions,
		ActiveLocks: len(ss.locks),
		Persisted:   ss.persistPath != "",
		SaveCount:   ss.saves,
		LastSaveErr: ss.lastSaveErr,
	}
	if total := ss.hits + ss.misses; total > 0 {
		out.HitRate = float64(ss.hits) / float64(total)
	}
	return out
}
