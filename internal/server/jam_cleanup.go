package server

import (
	"context"
	"log"
	"os"
	"strings"
	"time"

	"github.com/misakano7545/capy2api-panel/internal/proxypool"
	"github.com/misakano7545/capy2api-panel/internal/store"
)

const (
	// maxJamCleanups caps concurrent best-effort upstream jam deletions so an
	// eviction burst cannot spawn unbounded goroutines.
	maxJamCleanups      = 4
	jamCleanupTimeout   = 15 * time.Second
	jamInterruptTimeout = 8 * time.Second
)

func jamCleanupEnabled() bool {
	v := strings.TrimSpace(os.Getenv("CAPY2API_DELETE_EVICTED_JAMS"))
	return v != "0" && !strings.EqualFold(v, "false")
}

// scheduleJamCleanup admits one bounded worker per owner/org group, not
// one worker per jam. Saturation remains best-effort as before.
func (s *Server) scheduleJamCleanup(batch []evictedSession) {
	if !jamCleanupEnabled() || s == nil || s.client == nil || s.auth == nil || s.pool == nil {
		return
	}

	type owner struct{ uid, org string }
	accounts := make(map[string]store.Account)
	groups := make(map[owner][]string)
	for _, ev := range batch {
		acc, cached := accounts[ev.uid]
		if !cached {
			acc, _ = s.pool.Account(ev.uid)
			accounts[ev.uid] = acc
		}
		org := ev.orgID
		if org == "" {
			org = acc.DefaultOrg()
		}
		if org == "" || acc.SessionID == "" || acc.ClientJWT == "" {
			continue
		}
		k := owner{ev.uid, org}
		groups[k] = append(groups[k], ev.jamID)
	}

	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	if s.cleanupCtx.Err() != nil {
		return
	}
	for k, ids := range groups {
		select {
		case s.jamCleanupSem <- struct{}{}:
			s.cleanupWG.Add(1)
			go func(acc store.Account, org string, ids []string) {
				defer s.cleanupWG.Done()
				defer func() { <-s.jamCleanupSem }()
				s.cleanupEvictedJams(acc, org, ids)
			}(accounts[k.uid], k.org, ids)
		default:
			log.Printf("sessions: jam cleanup saturated; skipping %d jams", len(ids))
		}
	}
}

func (s *Server) cleanupEvictedJams(acc store.Account, org string, ids []string) {
	uid := acc.UID
	baseCtx := proxypool.WithUID(s.cleanupCtx, uid)
	jwtCtx, jwtCancel := context.WithTimeout(baseCtx, jamCleanupTimeout)
	jwt, err := s.auth.SessionJWT(jwtCtx, uid, acc.SessionID, acc.ClientJWT)
	jwtCancel()
	if err != nil {
		log.Printf("sessions: jam cleanup jwt uid=%s: %v", uid, err)
		return
	}
	intCtx, intCancel := context.WithTimeout(baseCtx, jamInterruptTimeout)
	for _, id := range ids {
		if intCtx.Err() != nil {
			break
		}
		if err := s.client.Interrupt(intCtx, jwt, org, id); err != nil {
			log.Printf("sessions: jam cleanup interrupt org=%s jam=%s: %v", org, id, err)
		}
	}
	intCancel()
	if s.cleanupCtx.Err() != nil {
		return
	}
	delCtx, delCancel := context.WithTimeout(baseCtx, jamCleanupTimeout)
	defer delCancel()
	if _, err := s.client.DeleteJams(delCtx, jwt, org, ids); err != nil {
		log.Printf("sessions: jam cleanup delete org=%s count=%d: %v", org, len(ids), err)
	}
}

// Shutdown stops new cleanup work, cancels in-flight I/O, and waits within
// the caller's deadline. Admission and WaitGroup.Add share the same gate.
func (s *Server) Shutdown(ctx context.Context) error {
	s.cleanupMu.Lock()
	if s.cleanupCtx.Err() == nil {
		s.cancelCleanup()
		go func() { s.cleanupWG.Wait(); close(s.cleanupDone) }()
	}
	s.cleanupMu.Unlock()
	select {
	case <-s.cleanupDone:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}
