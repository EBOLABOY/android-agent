package mcp

import (
	"time"

	"android-agent/internal/imgutil"
)

// recordLastTap remembers the most recent tap location per display. The marker
// is drawn by phone_screenshot (mark_last_tap=true by default) so a vision
// model can self-correct coordinate drift.
func (s *Server) recordLastTap(displayID, x, y int) {
	s.tapMu.Lock()
	s.lastTap[displayID] = lastTapInfo{x: x, y: y, at: time.Now()}
	s.tapMu.Unlock()
}

func (s *Server) lastTapMarker(displayID int) *imgutil.TapMarker {
	s.tapMu.RLock()
	info, ok := s.lastTap[displayID]
	s.tapMu.RUnlock()
	if !ok {
		return nil
	}
	return &imgutil.TapMarker{X: info.x, Y: info.y, Visible: true}
}

func (s *Server) clearLastTap(displayID int) {
	s.tapMu.Lock()
	delete(s.lastTap, displayID)
	s.tapMu.Unlock()
}
